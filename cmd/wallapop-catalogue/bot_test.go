package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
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

type chat struct {
	mu    sync.Mutex
	calls []string
	text  string
	keys  string
	gone  bool
}

func (c *chat) last() (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text, c.keys
}

// newBot fakes Telegram and Wallapop: account 0 works, account 1 has a dead session.
func newBot(t *testing.T) (*botState, *commands.Listener, *chat) {
	t.Helper()
	c := &chat{}
	expired := `,"expired":{"flag":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/bot"):
			_ = r.ParseForm()
			method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
			c.calls = append(c.calls, method+" "+r.Form.Get("message_id"))
			if method == "editMessageText" && c.gone {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"description":"Bad Request: message to edit not found"}`)
				return
			}
			if strings.HasSuffix(method, "essage") || method == "editMessageText" {
				if text := r.Form.Get("text"); text != "" {
					c.text, c.keys = text, r.Form.Get("reply_markup")
				}
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":77}}`)
		case r.URL.Path == "/api/auth/session" && strings.Contains(r.Header.Get("Cookie"), "dead"):
			fmt.Fprint(w, `{"user":{},"expires":"1970-01-01T00:00:00.000Z"}`)
		case r.URL.Path == "/api/auth/session":
			fmt.Fprintf(w, `{"token":"minted","expires":%q}`, time.Now().Add(720*time.Hour).Format(time.RFC3339))
		case r.URL.Path == "/api/v3/users/me":
			fmt.Fprint(w, `{"micro_name":"N O."}`)
		case r.URL.Path == "/api/v3/user/items":
			c.calls = append(c.calls, "items")
			fmt.Fprintf(w, `{"data":[
				{"id":"tent1","title":"Tent <big>","slug":"tent-1","price":{"amount":1100},"reserved":{"flag":true}},
				{"id":"boots2","title":"Boots","slug":"boots-2","price":{"amount":110}%s}]}`, expired)
		case r.URL.Path == wallapop.PathVacationView:
			fmt.Fprint(w, `{"enabled":false}`)
		case strings.HasSuffix(r.URL.Path, "/actions-allowed"):
			fmt.Fprint(w, `[{"type":"delete","allowed":true}]`)
		case r.URL.Path == "/api/v3/items/boots2/reactivate":
			expired = ""
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected call to %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	accounts, err := account.Open(dir, []string{"north", "south"})
	if err != nil {
		t.Fatal(err)
	}
	for i, cookie := range []string{"alive.b.c.d.e", "dead.b.c.d.e"} {
		if err := accounts.List()[i].Store.Save(session.New(cookie)); err != nil {
			t.Fatal(err)
		}
	}
	bot := telegram.New("token", "42")
	bot.APIURL = srv.URL + "/bot"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	book, err := inbox.OpenBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dir, BaseURL: srv.URL, WebURL: srv.URL, Scheme: "none", TelegramChat: "42"}
	l := &commands.Listener{Bot: bot, Log: log}
	b := newBotState(cfg, accounts, l, book)
	b.pause, b.readFirst = 0, 0
	return b, l, c
}

// at is an account by its place, for the tests.
func (b *botState) at(n int) *account.Account { return b.accounts.List()[n] }

// only is the first account of the bot, alone.
func only(t *testing.T, b *botState) *account.Set {
	t.Helper()
	alone, err := account.Open(b.cfg.DataDir, []string{"north"})
	if err != nil {
		t.Fatal(err)
	}
	return alone
}

// handle waits for everything the update sets off.
func handle(l *commands.Listener, update telegram.Update) {
	l.Handle(context.Background(), update)
	l.Lanes.Wait()
}

func press(l *commands.Listener, data string) {
	handle(l, telegram.Update{CallbackQuery: &telegram.CallbackQuery{
		ID: "q", Data: data, Message: &telegram.Message{MessageID: 77, Chat: telegram.Chat{ID: 42}},
	}})
}

func wants(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("lacks %q:\n%s", part, got)
		}
	}
}

func TestTheMenuReplacesTheOldOne(t *testing.T) {
	_, l, c := newBot(t)
	menu := telegram.Update{Message: &telegram.Message{MessageID: 5, Text: "/menu", Chat: telegram.Chat{ID: 42}}}
	handle(l, menu)
	handle(l, menu)

	text, keys := c.last()
	wants(t, text, "<b>N O.</b> sin revisar todavía\n<b>south</b> sin revisar todavía")
	wants(t, keys, "a:"+refOf("north"), "a:"+refOf("south"), viewSettings)
	want := "deleteMessage 5,sendMessage ,deleteMessage 5,deleteMessage 77,sendMessage "
	if got := strings.Join(c.calls, ","); got != want {
		t.Errorf("calls were %s, want %s", got, want)
	}
}

func TestBrowsingTheListings(t *testing.T) {
	_, l, c := newBot(t)
	press(l, "a:"+refOf("north"))
	text, keys := c.last()
	wants(t, text, "N O.", "1 anuncio activo, 1 caducado")
	wants(t, keys, "🔖 Tent", "⏰ Boots, 110 €", "i:"+refOf("north")+":boots2")

	press(l, "i:"+refOf("north")+":tent1")
	text, keys = c.last()
	wants(t, text, "Tent &lt;big&gt;", "1100 €, reservado")
	wants(t, keys, "https://es.wallapop.com/item/tent-1", "a:"+refOf("north"))
	if strings.Contains(keys, "r:") {
		t.Error("a live listing offers to be reactivated")
	}

	press(l, "a:"+refOf("north"))
	if got := strings.Count(strings.Join(c.calls, ","), "items"); got != 1 {
		t.Errorf("the listings were asked for %d times, want 1", got)
	}

	press(l, "r:"+refOf("north")+":boots2")
	if _, keys = c.last(); strings.Contains(keys, "⏰") {
		t.Errorf("the reactivated listing still shows as expired: %s", keys)
	}
}

func TestADeadSessionAndUnknownTargets(t *testing.T) {
	_, l, c := newBot(t)
	press(l, "a:"+refOf("south"))
	text, keys := c.last()
	wants(t, text, "south", "⚠️", "La sesión no vale")
	wants(t, keys, "u:"+refOf("south"))

	for _, data := range []string{"a:0", "a:1", "a:9", "a:-1", "a:x", "a:"} {
		press(l, data)
		text, _ = c.last()
		wants(t, text, "<b>south</b> sin revisar todavía")
	}
	press(l, "i:"+refOf("north")+":nope")
	text, _ = c.last()
	wants(t, text, "N O.", "1 anuncio activo, 1 caducado")
}

func TestThePassReportsInThePanel(t *testing.T) {
	_, l, c := newBot(t)
	passing.Lock(t.Context())
	press(l, "pass")
	if text, _ := c.last(); text != "" {
		t.Errorf("a second pass drew %q", text)
	}
	passing.Unlock()

	press(l, "pass")
	text, _ := c.last()
	wants(t, text, "1 de 1 renovado", "volver a entrar")

	handle(l, telegram.Update{Message: &telegram.Message{MessageID: 5, Text: "/reactivar", Chat: telegram.Chat{ID: 42}}})
	text, _ = c.last()
	wants(t, text, "nada caducado", "volver a entrar")
}

func TestAPanelTelegramLostIsSentAgain(t *testing.T) {
	_, l, c := newBot(t)
	c.gone = true
	press(l, "state")
	text, _ := c.last()
	wants(t, text, "<b>Cuentas</b>\n<b>N O.</b> sesión para")
	if got := c.calls[len(c.calls)-2]; got != "sendMessage " {
		t.Errorf("the panel was not sent again: %v", c.calls)
	}
}

func TestTheCountsOfAnAccount(t *testing.T) {
	t.Parallel()
	for want, now := range map[string]tally{
		"0 anuncios activos, 1 caducado":              {all: 1, expired: 1},
		"3 anuncios activos, 2 caducados, 1 inactivo": {all: 6, inactive: 1, expired: 2},
		"sin anuncios":                    {},
		"0 anuncios activos, 2 inactivos": {all: 2, inactive: 2},
	} {
		if got := now.String(); got != want {
			t.Errorf("it reads %q, want %q", got, want)
		}
	}
}

func TestTheLastPassInAnAccount(t *testing.T) {
	b, _, _ := newBot(t)
	now := time.Date(2026, 10, 18, 10, 0, 0, 0, time.Local)
	sess := session.New("a.b.c.d.e")
	sess.Expires = now.Add(27*24*time.Hour + time.Hour)
	if err := b.at(0).Store.Save(sess); err != nil {
		t.Fatal(err)
	}
	wants(t, b.settingsPanel(b.at(0), now).text, "Sin pasadas todavía")
	if err := reactivate.SaveResult(b.at(0).Dir, reactivate.Result{StartedAt: now.Add(-11 * time.Hour), Catalogue: 6}); err != nil {
		t.Fatal(err)
	}
	wants(t, b.settingsPanel(b.at(0), now).text, "Sesión para 27 días\nÚltima pasada ayer 23:00, nada caducado")
}

func TestTheSessionInAFewWords(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for want, left := range map[string]time.Duration{
		"⚠️ la sesión ha caducado":      -time.Hour,
		"⚠️ la sesión caduca hoy":       5 * time.Hour,
		"⚠️ la sesión caduca en 1 día":  25 * time.Hour,
		"⚠️ la sesión caduca en 3 días": 73 * time.Hour,
		"sesión para 4 días":            97 * time.Hour,
	} {
		sess := session.New("a.b.c.d.e")
		sess.Expires = now.Add(left)
		if got := sessionLine(sess, now); got != want {
			t.Errorf("with %s left it reads %q, want %q", left, got, want)
		}
	}
	wants(t, sessionLine(nil, now), "⚠️ sin sesión")
}
