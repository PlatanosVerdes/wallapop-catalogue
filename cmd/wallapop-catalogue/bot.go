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
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// The services bot is shared, so every command carries the service's prefix.
const prefix = "wallapop_"

var errPassRunning = errors.New("Hay una pasada en marcha, prueba en un momento")

type botState struct {
	cfg      config.Config
	accounts []*account.Account
	log      *slog.Logger
	bot      *telegram.Bot
	nextRun  func(account string) time.Time

	mu sync.Mutex
	// items is what each account listed last, so moving around the panel does not ask again.
	items map[int][]wallapop.Item
}

func (b *botState) commands(listener *commands.Listener) []commands.Command {
	b.bot = listener.Bot
	open := func(view func() panel) func(context.Context, commands.Request) (commands.Reply, error) {
		return func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			_, err := b.fresh(ctx, req.ChatID(), req.MessageID, view())
			return commands.Reply{}, err
		}
	}
	return []commands.Command{
		{Name: prefix + "menu", Help: "Mis anuncios de Wallapop", Run: open(b.homePanel)},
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
	b.items = nil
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
		// Answered at once: switchboard waits only 15 s and some commands take longer.
		go listener.Dispatch(ctx, update)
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
