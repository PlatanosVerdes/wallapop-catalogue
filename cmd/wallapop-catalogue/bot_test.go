package main

import (
	"context"
	"encoding/json"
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
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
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
		if err := accounts[i].Store.Save(session.New(cookie)); err != nil {
			t.Fatal(err)
		}
	}
	bot := telegram.New("token", "42")
	bot.APIURL = srv.URL + "/bot"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := &botState{
		cfg:      config.Config{DataDir: dir, BaseURL: srv.URL, WebURL: srv.URL, Scheme: "none"},
		accounts: accounts,
		log:      log,
		nextRun:  func(string) time.Time { return time.Time{} },
	}
	l := &commands.Listener{Bot: bot, Log: log, Allowed: func(chat string) bool { return chat == "42" }}
	l.Commands = b.commands(l)
	l.OnButton = b.onButton
	return b, l, c
}

func press(l *commands.Listener, data string) {
	l.Dispatch(context.Background(), telegram.Update{CallbackQuery: &telegram.CallbackQuery{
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
	menu := telegram.Update{Message: &telegram.Message{MessageID: 5, Text: "/wallapop_menu", Chat: telegram.Chat{ID: 42}}}
	l.Dispatch(context.Background(), menu)
	l.Dispatch(context.Background(), menu)

	text, keys := c.last()
	wants(t, text, "Mis anuncios", "<b>north</b>", "<b>south</b>")
	wants(t, keys, "wallapop_a:0", "wallapop_a:1", "wallapop_pass", "wallapop_state")
	want := "deleteMessage 5,sendMessage ,deleteMessage 5,deleteMessage 77,sendMessage "
	if got := strings.Join(c.calls, ","); got != want {
		t.Errorf("calls were %s, want %s", got, want)
	}
}

func TestBrowsingTheListings(t *testing.T) {
	_, l, c := newBot(t)
	press(l, "wallapop_a:0")
	text, keys := c.last()
	wants(t, text, "N O.", "2 anuncios")
	wants(t, keys, "🔖 Tent", "⏰ Boots, 110 €", "wallapop_i:0:boots2")

	press(l, "wallapop_i:0:tent1")
	text, keys = c.last()
	wants(t, text, "Tent &lt;big&gt;", "1100 €", "Reservado")
	wants(t, keys, "https://es.wallapop.com/item/tent-1", "wallapop_a:0")
	if strings.Contains(keys, "wallapop_r:") {
		t.Error("a live listing offers to be reactivated")
	}

	press(l, "wallapop_a:0")
	if got := strings.Count(strings.Join(c.calls, ","), "items"); got != 1 {
		t.Errorf("the listings were asked for %d times, want 1", got)
	}

	press(l, "wallapop_r:0:boots2")
	if _, keys = c.last(); strings.Contains(keys, "⏰") {
		t.Errorf("the reactivated listing still shows as expired: %s", keys)
	}
}

func TestADeadSessionAndUnknownTargets(t *testing.T) {
	_, l, c := newBot(t)
	press(l, "wallapop_a:1")
	text, keys := c.last()
	wants(t, text, "south", "⚠️", "session rejected")
	wants(t, keys, "wallapop_u:1")

	for _, data := range []string{"wallapop_a:9", "wallapop_a:-1", "wallapop_a:x"} {
		press(l, data)
		text, _ = c.last()
		wants(t, text, "Mis anuncios")
	}
	press(l, "wallapop_i:0:nope")
	text, _ = c.last()
	wants(t, text, "N O.", "2 anuncios")
}

func TestThePassReportsInThePanel(t *testing.T) {
	_, l, c := newBot(t)
	passing.Lock()
	press(l, "wallapop_pass")
	if text, _ := c.last(); text != "" {
		t.Errorf("a second pass drew %q", text)
	}
	passing.Unlock()

	press(l, "wallapop_pass")
	// The pass holds the lock until its report is out.
	passing.Lock()
	defer passing.Unlock()
	text, _ := c.last()
	wants(t, text, "1 de 1 caducado reactivado", "session rejected")
}

func TestAPanelTelegramLostIsSentAgain(t *testing.T) {
	_, l, c := newBot(t)
	c.gone = true
	press(l, "wallapop_state")
	text, _ := c.last()
	wants(t, text, "Sesiones", "Última pasada: ninguna todavía")
	if got := c.calls[len(c.calls)-2]; got != "sendMessage " {
		t.Errorf("the panel was not sent again: %v", c.calls)
	}
}

func TestTotals(t *testing.T) {
	for want, res := range map[string]reactivate.Result{
		"8 anuncios, 3 reservados": {Catalogue: 8, Reserved: 3},
		"1 anuncio, 1 caducado":    {Catalogue: 1, Expired: 1},
		"2 anuncios":               {Catalogue: 2, Expired: 1, Reactivated: []string{"a"}},
		"Sin anuncios":             {},
		"⚠️ La sesión no vale, hay que volver a entrar": {Error: "x", NeedsHuman: true},
	} {
		if got := totals(res); got != want {
			t.Errorf("totals reads %q, want %q", got, want)
		}
	}
}

func TestStatePanel(t *testing.T) {
	b, _, _ := newBot(t)
	now := time.Date(2026, 10, 18, 10, 0, 0, 0, time.Local)
	sess := session.New("a.b.c.d.e")
	sess.Expires = now.Add(27*24*time.Hour + time.Hour)
	if err := b.accounts[0].Store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if err := reactivate.SaveResult(b.accounts[0].Dir, reactivate.Result{StartedAt: now.Add(-11 * time.Hour), Catalogue: 6}); err != nil {
		t.Fatal(err)
	}
	b.nextRun = func(string) time.Time { return now.Add(13 * time.Hour) }
	p := b.statePanel(now)
	wants(t, p.text, "ayer 23:00, 6 anuncios, ninguno caducado", "Próxima: hoy 23:00", "le quedan 27 días")
	if raw, _ := json.Marshal(p.keys); !strings.Contains(string(raw), "wallapop_home") {
		t.Errorf("no way back: %s", raw)
	}
}
