package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

var errPassRunning = errors.New("Hay una pasada en marcha, prueba en un momento")

// shop is what the bot does in Wallapop, for one account.
type shop interface {
	inbox.Reader
	SendMessage(ctx context.Context, conv wallapop.Conversation, text string) error
	Purchases(ctx context.Context, buyerID, itemID string) ([]wallapop.Purchase, error)
	Offer(ctx context.Context, id string) (wallapop.Offer, error)
	AcceptOffer(ctx context.Context, conv wallapop.Conversation, id string) error
	DeclineOffer(ctx context.Context, conv wallapop.Conversation, id string) error
	CounterOffer(ctx context.Context, conv wallapop.Conversation, id string, price wallapop.Price) error
	MyItems(ctx context.Context) ([]wallapop.Item, error)
	Reactivate(ctx context.Context, itemID string) error
	Reserve(ctx context.Context, itemID string, reserved bool) error
	DeleteItem(ctx context.Context, itemID string) error
	ActivateItem(ctx context.Context, itemID string) error
	Vacation(ctx context.Context) (wallapop.Vacation, error)
	SetVacation(ctx context.Context, until time.Time) error
	ItemActions(ctx context.Context, itemID string) (wallapop.Actions, error)
}

type botState struct {
	cfg      config.Config
	accounts *account.Set
	log      *slog.Logger
	bot      *telegram.Bot
	book     *inbox.Book
	lanes    *commands.Lanes
	nextRun  func(account string) time.Time
	// wake has the watchers try now: Telegram refuses the notices until the owner presses Start.
	wake func()
	// passSoon brings an account's pass forward.
	passSoon func(*account.Account)
	// open replaces the real client in the tests.
	open func(ctx context.Context, a *account.Account) (shop, error)
	// pause goes between deletions, and before trying Telegram again.
	pause time.Duration

	// unasked are the texts to nobody that Telegram did not let the bot ask about. Only the tidy lane
	// uses it.
	unasked []unasked
	// cards is held while a card is drawn, so two changes at once do not undo each other.
	cards sync.Mutex
	// start sets off what an account does by itself, until its removal.
	start func(*account.Account)
	// renew tries the session of an account that is not there yet.
	renew func(ctx context.Context, store *session.Store) error
	// trial is an account waiting for the owner to say yes, for as long as trialFor.
	trial    *trial
	trialFor time.Duration
	// deals has a lock for each account, held from reading an offer until its card shows it, or an answer
	// would be drawn over with what was read before it. They are taken before cards.
	deals map[*account.Account]*sync.Mutex

	mu sync.Mutex
	// items is what each account listed last, so moving around the panel does not ask again.
	items      map[*account.Account][]wallapop.Item
	selections map[*account.Account]*selection
	// deleting is the last deletion confirmed in each account.
	deleting map[*account.Account]running
}

func newBotState(cfg config.Config, accounts *account.Set, listener *commands.Listener, book *inbox.Book, nextRun func(string) time.Time) *botState {
	b := &botState{
		cfg:        cfg,
		accounts:   accounts,
		log:        listener.Log,
		bot:        listener.Bot,
		book:       book,
		lanes:      &listener.Lanes,
		nextRun:    nextRun,
		wake:       func() {},
		passSoon:   func(*account.Account) {},
		pause:      2 * time.Second,
		items:      map[*account.Account][]wallapop.Item{},
		selections: map[*account.Account]*selection{},
		deleting:   map[*account.Account]running{},
		deals:      map[*account.Account]*sync.Mutex{},
		start:      func(*account.Account) {},
		renew:      renewTrial(cfg, listener.Log),
		trialFor:   10 * time.Minute,
	}
	listener.Allowed = func(chat string) bool { return chat == cfg.TelegramChat }
	listener.Commands = b.commands()
	listener.OnText = b.onText
	listener.OnUnknown = func(ctx context.Context, req commands.Request) {
		b.hint(ctx, req.MessageID, "No conozco ese comando.")
	}
	listener.OnButton = b.onButton
	return b
}

func (b *botState) commands() []commands.Command {
	open := func(view func(context.Context) panel) func(context.Context, commands.Request) (commands.Reply, error) {
		return func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			_, err := b.fresh(ctx, req.ChatID(), req.MessageID, view(ctx))
			return commands.Reply{}, err
		}
	}
	return []commands.Command{
		{Name: "start", Hidden: true, Words: true, Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			b.wake()
			return open(b.homePanel)(ctx, req)
		}},
		{Name: "menu", Help: "Mis anuncios y mensajes", Run: open(b.homePanel)},
		{Name: "mensajes", Help: "Las últimas conversaciones", Run: b.openTalks},
		{Name: "estado", Help: "Sesiones y última pasada", Run: open(func(context.Context) panel { return b.statePanel(time.Now()) })},
		{
			Name: "reactivar",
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
				b.lanes.Do(lanePass, func() { b.pass(ctx, req.ChatID(), message) })
				return commands.Reply{}, nil
			},
		},
	}
}

const lanePass = "pass"

// pass runs with the passing lock held and releases it. It can take half an hour, because of the
// pauses between listings.
func (b *botState) pass(ctx context.Context, chat string, message int64) {
	defer passing.Unlock()
	var blocks []string
	for _, a := range b.accounts.List() {
		done, ok := a.Use()
		if !ok {
			continue
		}
		within, cancel := a.Within(ctx)
		res := onePass(within, b.cfg, b.accounts, a, b.log, byHand)
		removing := within.Err() != nil && ctx.Err() == nil
		cancel()
		done()
		if removing {
			continue
		}
		// The name is read after the pass, which may have just learned it.
		blocks = append(blocks, titled(b.label(a), outcome(res)))
	}
	b.mu.Lock()
	clear(b.items)
	b.mu.Unlock()
	p := panel{text: "♻️ <b>Reactivar</b>\n\n" + strings.Join(blocks, "\n\n"), keys: keyboard(menuRow())}
	if err := b.show(context.WithoutCancel(ctx), chat, message, p); err != nil {
		b.log.Error("could not send the pass", "err", err)
	}
}

const (
	listLost     = "he perdido la lista de los que dejas caducar"
	settingsLost = "no puedo leer los ajustes de la cuenta"
)

func outcome(res reactivate.Result) string {
	switch {
	case res.NeedsHuman:
		return signInAgain
	case res.Error != "":
		return "⚠️ " + telegram.Escape(res.Error)
	case res.Held && len(res.Reactivated) == 0:
		return "⚠️ Nada renovado: " + listLost
	case res.SettingsLost && len(res.Reactivated) == 0:
		return "⚠️ Nada renovado: " + settingsLost
	case res.Expired == 0:
		if res.LetGo > 0 {
			return count(res.Catalogue, "anuncio", "anuncios") + letGoLine(res)
		}
		return count(res.Catalogue, "anuncio", "anuncios") + ", ninguno caducado"
	}
	line := fmt.Sprintf("%d de %s", len(res.Reactivated), count(res.Expired, "caducado reactivado", "caducados reactivados"))
	if len(res.Failures) > 0 {
		line += fmt.Sprintf(", ⚠️ %s", count(len(res.Failures), "fallido", "fallidos"))
	}
	if res.Held {
		line += ", ⚠️ he parado: " + listLost
	}
	if res.SettingsLost {
		line += ", ⚠️ he parado: " + settingsLost
	}
	return line + letGoLine(res)
}

func letGoLine(res reactivate.Result) string {
	if res.LetGo == 0 {
		return ""
	}
	return ", 💤 " + count(res.LetGo, "caducado sin renovar", "caducados sin renovar")
}

func sessionLine(sess *session.Session, now time.Time) string {
	if sess == nil || sess.CookieValue == "" {
		return "⚠️ no hay ninguna"
	}
	if sess.Expires.IsZero() {
		return "sin renovar todavía"
	}
	left := sess.Expires.Sub(now)
	if left <= 0 {
		return "⚠️ caducada"
	}
	days := int(left.Hours() / 24)
	if days < 1 {
		return "⚠️ caduca hoy"
	}
	return "quedan " + count(days, "día", "días")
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
