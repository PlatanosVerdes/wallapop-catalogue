package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// prefix goes before every command and button. The bot is this service's own, so none is needed.
const prefix = ""

var errPassRunning = errors.New("Hay una pasada en marcha, prueba en un momento")

// shop is what the bot does in Wallapop, for one account.
type shop interface {
	inbox.Reader
	SendMessage(ctx context.Context, conv wallapop.Conversation, text string) error
	Offer(ctx context.Context, id string) (wallapop.Offer, error)
	AcceptOffer(ctx context.Context, offer wallapop.Offer) error
	RejectOffer(ctx context.Context, id string) error
	MyItems(ctx context.Context) ([]wallapop.Item, error)
	Reactivate(ctx context.Context, itemID string) error
	Reserve(ctx context.Context, itemID string, reserved bool) error
	DeleteItem(ctx context.Context, itemID string) error
}

type botState struct {
	cfg      config.Config
	accounts []*account.Account
	log      *slog.Logger
	bot      *telegram.Bot
	book     *inbox.Book
	lanes    *commands.Lanes
	nextRun  func(account string) time.Time
	// wake has the watchers try now: Telegram refuses the notices until the owner presses Start.
	wake func()
	// open replaces the real client in the tests.
	open        func(ctx context.Context, account int) (shop, error)
	deletePause time.Duration

	mu sync.Mutex
	// items is what each account listed last, so moving around the panel does not ask again.
	items      map[int][]wallapop.Item
	selections map[int]*selection
}

func newBotState(cfg config.Config, accounts []*account.Account, listener *commands.Listener, book *inbox.Book, nextRun func(string) time.Time) *botState {
	b := &botState{
		cfg:         cfg,
		accounts:    accounts,
		log:         listener.Log,
		bot:         listener.Bot,
		book:        book,
		lanes:       &listener.Lanes,
		nextRun:     nextRun,
		wake:        func() {},
		deletePause: 2 * time.Second,
		items:       map[int][]wallapop.Item{},
		selections:  map[int]*selection{},
	}
	listener.Allowed = func(chat string) bool { return chat == cfg.TelegramChat }
	listener.Commands = b.commands()
	listener.OnText = b.onText
	listener.OnButton = b.onButton
	return b
}

func (b *botState) commands() []commands.Command {
	open := func(view func() panel) func(context.Context, commands.Request) (commands.Reply, error) {
		return func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			_, err := b.fresh(ctx, req.ChatID(), req.MessageID, view())
			return commands.Reply{}, err
		}
	}
	return []commands.Command{
		{Name: prefix + "start", Hidden: true, Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			b.wake()
			return open(b.homePanel)(ctx, req)
		}},
		{Name: prefix + "menu", Help: "Mis anuncios y mensajes", Run: open(b.homePanel)},
		{Name: prefix + "mensajes", Help: "Las últimas conversaciones", Run: b.openTalks},
		{Name: prefix + "estado", Help: "Sesiones y última pasada", Run: open(func() panel { return b.statePanel(time.Now()) })},
		{
			Name: prefix + "reactivar",
			Help: "Reactivar lo caducado ahora",
			Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
				if !passing.TryLock() {
					return commands.Reply{}, errPassRunning
				}
				message, err := b.fresh(ctx, req.ChatID(), req.MessageID, passPanel)
				if err != nil {
					passing.Unlock()
					return commands.Reply{}, err
				}
				go b.pass(ctx, req.ChatID(), message)
				return commands.Reply{}, nil
			},
		},
	}
}

// pass runs with the passing lock held and releases it. It can take half an hour, because of the
// pauses between listings.
func (b *botState) pass(ctx context.Context, chat string, message int64) {
	defer passing.Unlock()
	var blocks []string
	for _, a := range b.accounts {
		blocks = append(blocks, outcomeOf(a, onePass(ctx, b.cfg, b.accounts, a, b.log, false)))
	}
	b.mu.Lock()
	clear(b.items)
	b.mu.Unlock()
	p := panel{text: "♻️ <b>Reactivar</b>\n\n" + strings.Join(blocks, "\n\n"), keys: keyboard(menuRow())}
	if err := b.show(ctx, chat, message, p); err != nil {
		b.log.Error("could not send the pass", "err", err)
	}
}

// The label is read after the pass, which may have just learned it.
func outcomeOf(a *account.Account, res reactivate.Result) string {
	return titled(a.Label(), outcome(res))
}

func outcome(res reactivate.Result) string {
	switch {
	case res.Error != "":
		return "⚠️ " + telegram.Escape(res.Error)
	case res.Expired == 0:
		return count(res.Catalogue, "anuncio", "anuncios") + ", ninguno caducado"
	}
	line := fmt.Sprintf("%d de %s", len(res.Reactivated), count(res.Expired, "caducado reactivado", "caducados reactivados"))
	if len(res.Failures) > 0 {
		line += fmt.Sprintf(", ⚠️ %s", count(len(res.Failures), "fallido", "fallidos"))
	}
	return line
}

func sessionLine(sess *session.Session, now time.Time) string {
	if sess == nil || sess.CookieValue == "" {
		return "⚠️ no hay ninguna, hay que importarla"
	}
	if sess.Expires.IsZero() {
		return "importada, sin renovar todavía"
	}
	left := sess.Expires.Sub(now)
	if left <= 0 {
		return "⚠️ caducada, hay que importarla otra vez"
	}
	days := int(left.Hours() / 24)
	if days < 1 {
		return "⚠️ caduca hoy"
	}
	return "se renueva sola, le quedan " + count(days, "día", "días")
}

func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch t.Format("2006-01-02") {
	case now.Format("2006-01-02"):
		return "hoy " + t.Format("15:04")
	case now.AddDate(0, 0, 1).Format("2006-01-02"):
		return "mañana " + t.Format("15:04")
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return "ayer " + t.Format("15:04")
	}
	return t.Format("2/1 15:04")
}

func titled(name, body string) string {
	if name == "" {
		return body
	}
	return "<b>" + telegram.Escape(name) + "</b>\n" + body
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// pushUpdates takes the bot's updates from switchboard instead of polling Telegram.
func pushUpdates(ctx context.Context, mux *http.ServeMux, listener *commands.Listener, log *slog.Logger) {
	mux.HandleFunc("POST /telegram/update", func(w http.ResponseWriter, r *http.Request) {
		var update telegram.Update
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			http.Error(w, "not an update", http.StatusBadRequest)
			return
		}
		listener.Handle(ctx, update)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /telegram/commands", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(listener.Menu()); err != nil {
			log.Error("could not send the commands", "err", err)
		}
	})
	log.Info("bot updates come from switchboard")
}
