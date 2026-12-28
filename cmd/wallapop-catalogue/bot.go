package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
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

var errPassRunning = errors.New("ya hay una pasada en marcha")

type botState struct {
	cfg      config.Config
	accounts []*account.Account
	log      *slog.Logger
	bot      *telegram.Bot
	nextRun  func(account string) time.Time
}

func (b *botState) commands(listener *commands.Listener) []commands.Command {
	b.bot = listener.Bot
	return []commands.Command{
		{
			Name: prefix + "estado",
			Help: "Catálogo de Wallapop y sesión",
			Run: func(context.Context, commands.Request) (commands.Reply, error) {
				now := time.Now()
				blocks := []string{"<b>Catálogo de Wallapop</b>"}
				for _, a := range b.accounts {
					last, ok := reactivate.LoadResult(a.Dir)
					blocks = append(blocks, titled(a.Name, status(last, ok, b.nextRun(a.Name), a.Store.Current(), now)))
				}
				return commands.Say(strings.Join(blocks, "\n\n")), nil
			},
		},
		{
			Name: prefix + "anuncios",
			Help: "Mis anuncios y su estado",
			Run:  b.listings,
		},
		{
			Name: prefix + "reactivar",
			Help: "Reactivar lo caducado ahora",
			Run:  b.passNow,
		},
	}
}

// passNow answers at once: with the pauses between listings a pass can take half an hour.
func (b *botState) passNow(ctx context.Context, req commands.Request) (commands.Reply, error) {
	if !passing.TryLock() {
		return commands.Reply{}, errPassRunning
	}
	go func() {
		defer passing.Unlock()
		for _, a := range b.accounts {
			res := onePass(ctx, b.cfg, b.accounts, a, b.log, false)
			if err := b.bot.To(req.ChatID()).Text(ctx, telegram.Escape(res.Summary()), nil); err != nil {
				b.log.Error("could not send the pass", "err", err)
			}
		}
	}()
	return commands.Say("Empiezo la pasada, te aviso al acabar."), nil
}

// listings shares the lock with the passes: two renewals at once would each roll the cookie.
func (b *botState) listings(ctx context.Context, _ commands.Request) (commands.Reply, error) {
	if !passing.TryLock() {
		return commands.Reply{}, errPassRunning
	}
	defer passing.Unlock()

	var blocks []string
	for _, a := range b.accounts {
		client, err := openClient(ctx, b.cfg, a, b.log)
		var items []wallapop.Item
		if err == nil {
			items, err = client.MyItems(ctx)
		}
		if err != nil {
			blocks = append(blocks, titled(a.Name, "⚠️ "+telegram.Escape(err.Error())))
			continue
		}
		blocks = append(blocks, titled(a.Name, listingLines(items)))
	}
	return commands.Say(strings.Join(blocks, "\n\n")), nil
}

// Telegram cuts a message at 4096 characters.
const listingsShown = 25

func listingLines(items []wallapop.Item) string {
	if len(items) == 0 {
		return "Sin anuncios"
	}
	var lines []string
	for i, item := range items {
		if i == listingsShown {
			lines = append(lines, fmt.Sprintf("y %d más", len(items)-listingsShown))
			break
		}
		line := fmt.Sprintf(`<a href="https://es.wallapop.com/item/%s">%s</a>, %.0f €`,
			telegram.Escape(item.Slug), telegram.Escape(item.Title), item.Price.Amount)
		switch {
		case item.NeedsReactivation():
			line += " (caducado)"
		case item.IsReserved():
			line += " (reservado)"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func titled(name, body string) string {
	if name == "" {
		return body
	}
	return "<b>" + telegram.Escape(name) + "</b>\n" + body
}

func status(last reactivate.Result, ok bool, next time.Time, sess *session.Session, now time.Time) string {
	var b strings.Builder
	switch {
	case !ok:
		b.WriteString("Última pasada: ninguna todavía\n")
	case last.Error != "":
		fmt.Fprintf(&b, "Última pasada: %s - ⚠️ %s\n", when(last.StartedAt, now), telegram.Escape(last.Error))
	default:
		fmt.Fprintf(&b, "Última pasada: %s - %s\n", when(last.StartedAt, now), outcome(last))
	}
	if !next.IsZero() && next.After(now) {
		fmt.Fprintf(&b, "Próxima: %s\n", when(next, now))
	}
	b.WriteString("Sesión: " + sessionLine(sess, now))
	return b.String()
}

func outcome(res reactivate.Result) string {
	if res.Expired == 0 {
		return fmt.Sprintf("%d anuncios, ninguno caducado", res.Catalogue)
	}
	line := fmt.Sprintf("%d de %d caducados reactivados", len(res.Reactivated), res.Expired)
	if len(res.Failures) > 0 {
		line += fmt.Sprintf(", ⚠️ %d fallidos", len(res.Failures))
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
	return fmt.Sprintf("renovable %d días más", days)
}

func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	day := t.Format("2006-01-02")
	switch day {
	case now.Format("2006-01-02"):
		return "hoy " + t.Format("15:04")
	case now.AddDate(0, 0, 1).Format("2006-01-02"):
		return "mañana " + t.Format("15:04")
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return "ayer " + t.Format("15:04")
	}
	return t.Format("2/1 15:04")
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
