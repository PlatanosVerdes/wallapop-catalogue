package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// world is Telegram, Wallapop and the Pushgateway for a whole service.
type world struct {
	mu      sync.Mutex
	updates []telegram.Update
	sent    []string
	keys    string
	pushed  map[string]string // by job
	inboxes int
	dead    bool
	// answering holds who the session belongs to, which a reply asks first, until it is closed.
	answering chan struct{}
	held      int
	// noBot starts it without the bot, and deaf makes Telegram fail to be read.
	noBot, deaf bool
	logged      strings.Builder
}

func (w *world) Write(line []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.logged.Write(line)
}

func (w *world) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch path := r.URL.Path; {
	case w.deaf && strings.HasSuffix(path, "/getUpdates"):
		rw.WriteHeader(http.StatusBadGateway)
	case strings.HasSuffix(path, "/getUpdates"):
		updates := w.updates
		w.updates = nil
		w.mu.Unlock()
		if len(updates) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		w.mu.Lock()
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "result": updates})
	case strings.HasPrefix(path, "/bot"):
		if text := r.Form.Get("text"); text != "" {
			w.sent = append(w.sent, text)
			w.keys = r.Form.Get("reply_markup")
		}
		fmt.Fprint(rw, `{"ok":true,"result":{"message_id":77}}`)
	case strings.HasPrefix(path, "/metrics/job/"):
		raw, _ := io.ReadAll(r.Body)
		w.pushed[strings.TrimPrefix(path, "/metrics/job/")] = string(raw)
	case path == "/api/auth/session":
		if w.dead {
			fmt.Fprint(rw, `{}`)
			return
		}
		if _, user, ok := strings.Cut(r.Header.Get("Cookie"), "=user-"); ok {
			fmt.Fprintf(rw, `{"token":%q}`, tokenOf(strings.Split(user, ".")[0]))
			return
		}
		fmt.Fprintf(rw, `{"token":"minted","expires":%q}`, time.Now().Add(720*time.Hour).Format(time.RFC3339))
	case w.dead:
		rw.WriteHeader(http.StatusUnauthorized)
	case path == wallapop.PathMe:
		if hold := w.answering; hold != nil {
			w.held++
			w.mu.Unlock()
			<-hold
			w.mu.Lock()
		}
		fmt.Fprint(rw, `{"id":"me","micro_name":"N O."}`)
	case path == wallapop.PathInbox:
		w.inboxes++
		fmt.Fprint(rw, `{"user_hash":"me","conversations":[]}`)
	default:
		fmt.Fprint(rw, `{"data":[]}`)
	}
}

func (w *world) hear(id int64, text string, replyTo int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := &telegram.Message{MessageID: id, Date: time.Now().Unix(), Text: text, Chat: telegram.Chat{ID: 42}}
	if replyTo != 0 {
		msg.ReplyTo = &telegram.Message{MessageID: replyTo}
	}
	w.updates = append(w.updates, telegram.Update{UpdateID: id, Message: msg})
}

func (w *world) tap(id int64, data string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.push(id, data)
}

func (w *world) push(id int64, data string) {
	w.updates = append(w.updates, telegram.Update{UpdateID: id, CallbackQuery: &telegram.CallbackQuery{
		ID: "q", Data: data, Message: &telegram.Message{MessageID: 77, Chat: telegram.Chat{ID: 42}},
	}})
}

func tokenOf(user string) string {
	claims := fmt.Sprintf(`{"sub":%q,"device_id":"device","exp":%d}`, user, time.Now().Add(time.Hour).Unix())
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s"
}

func (w *world) until(t *testing.T, what string, reached func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		w.mu.Lock()
		ok := reached()
		w.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

func (w *world) told(part string) int { return strings.Count(strings.Join(w.sent, "\n"), part) }

// service starts one on a data folder prepared by the test.
func service(t *testing.T, w *world, prepare func(*inbox.Book)) (health func() string, stop func(), done chan error) {
	t.Helper()
	w.pushed = map[string]string{}
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	accounts, err := account.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.List()[0].Store.Save(session.New("a.b.c.d.e")); err != nil {
		t.Fatal(err)
	}
	book, err := inbox.OpenBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	prepare(book)

	free, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()

	cfg := config.Config{
		DataDir: dir, BaseURL: srv.URL, WebURL: srv.URL, Scheme: "none", Pushgateway: srv.URL, Port: port,
		TelegramToken: "token", TelegramChat: "42", TelegramURL: srv.URL + "/bot",
		Inbox: true, InboxEvery: time.Hour, Interval: time.Hour, RetryEvery: time.Hour,
	}
	if w.noBot {
		cfg.TelegramToken, cfg.TelegramChat = "", ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done = make(chan error, 1)
	go func() { done <- serve(ctx, cfg, accounts, slog.New(slog.NewTextHandler(w, nil))) }()
	health = func() string {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return string(raw)
	}
	return health, cancel, done
}

// eventually allows for the instant between an answer and noting it.
func eventually(t *testing.T, read func() string, parts ...string) {
	t.Helper()
	got := ""
	for range 500 {
		got = read()
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(got, part) }) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	wants(t, got, parts...)
}

func finished(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it never stopped")
	}
}

func TestServeStartsWorksAndStops(t *testing.T) {
	w := &world{}
	health, stop, done := service(t, w, func(b *inbox.Book) {
		if _, err := b.Take(inbox.Reply{Message: 1, Chat: talkOf("c"), Text: "hi", State: inbox.Sending}); err != nil {
			t.Fatal(err)
		}
	})
	w.until(t, "the reply cut short is explained", func() bool { return w.told("No sé si le ha llegado") == 1 })
	w.until(t, "the inbox is read", func() bool { return w.inboxes > 0 })
	w.until(t, "the pass is pushed", func() bool { return strings.Contains(w.pushed["wallapop-catalogue"], "wallapop_last_run_status 0") })
	w.hear(2, "/menu", 0)
	w.until(t, "the menu is sent", func() bool { return w.told("sin revisar todavía")+w.told("anuncios") > 0 })
	eventually(t, health, `"status": "ok"`, `"last_read"`)
	stop()
	finished(t, done)
}

func TestABotThatDoesNotWorkIsNotSilent(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		w := &world{noBot: true}
		health, stop, done := service(t, w, func(*inbox.Book) {})
		eventually(t, health, `"status": "warn"`, `"bot_missing": true`)
		w.until(t, "it is logged", func() bool { return strings.Contains(w.logged.String(), "level=ERROR msg=\"no Telegram token or chat") })
		stop()
		finished(t, done)
	})
	t.Run("unreadable", func(t *testing.T) {
		w := &world{deaf: true}
		health, stop, done := service(t, w, func(*inbox.Book) {})
		eventually(t, health, `"bot_failing_since"`)
		stop()
		finished(t, done)
	})
}

func TestARejectedSessionRaisesTheAlertAtOnce(t *testing.T) {
	w := &world{}
	health, stop, done := service(t, w, func(*inbox.Book) {})
	w.until(t, "the first pass ends well", func() bool { return strings.Contains(w.pushed["wallapop-catalogue"], "wallapop_last_run_status 0") })
	w.until(t, "the inbox is read", func() bool { return w.inboxes == 1 })

	w.mu.Lock()
	w.dead = true
	w.mu.Unlock()
	// Nothing else would read the inbox in an hour, so this also shows that /start wakes the watchers.
	w.hear(3, "/start", 0)
	w.until(t, "the alert metric is pushed", func() bool { return strings.Contains(w.pushed["wallapop-catalogue"], "wallapop_last_run_status 2") })
	w.until(t, "the owner is told", func() bool { return w.told("Hasta entonces no aviso ni renuevo") == 1 })
	eventually(t, health, `"status": "down"`, `"rejected": true`)
	stop()
	finished(t, done)
}

func TestStoppingWaitsForWhatIsHalfDone(t *testing.T) {
	w := &world{}
	_, stop, done := service(t, w, func(b *inbox.Book) {
		chat := talkOf("c")
		chat.SelfID, chat.Channel, chat.WithID = "somebody else", "ch", "ana"
		if err := b.Tie(inbox.Link{Message: 50, Chat: chat}); err != nil {
			t.Fatal(err)
		}
	})
	w.until(t, "the first pass ends", func() bool { return w.pushed["wallapop-catalogue"] != "" && w.inboxes == 1 })
	hold := make(chan struct{})
	w.mu.Lock()
	w.answering = hold
	w.mu.Unlock()
	w.hear(4, "hello", 50)
	w.until(t, "the reply is on its way", func() bool { return w.held > 0 })
	stop()
	select {
	case <-done:
		t.Error("it stopped with a reply halfway")
	case <-time.After(100 * time.Millisecond):
	}
	close(hold)
	finished(t, done)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.told("es de otro usuario de Wallapop") != 1 {
		t.Errorf("it stopped without saying how the reply went: %q", w.sent)
	}
}

func TestTheInboxGaugesArePushed(t *testing.T) {
	w := &world{pushed: map[string]string{}}
	srv := httptest.NewServer(w)
	defer srv.Close()
	d := newDesk(t)
	cfg := config.Config{Pushgateway: srv.URL, InboxEvery: time.Hour, RetryEvery: time.Hour}
	watching := newWatchers(cfg, d.botState)
	watching.pushEvery = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for _, a := range d.accounts.List() {
		watching.start(ctx, a)
	}
	wg.Go(func() { watching.push(ctx, d.log) })
	w.until(t, "the gauges are pushed", func() bool {
		return strings.Contains(w.pushed["wallapop-inbox"], `wallapop_inbox_failures{account="north"} 0`)
	})
	cancel()
	wg.Wait()
	d.lanes.Wait()
}

func TestAnAccountComesAndGoesWhileServing(t *testing.T) {
	w := &world{}
	health, stop, done := service(t, w, func(*inbox.Book) {})
	w.until(t, "the inbox is read", func() bool { return w.inboxes == 1 })
	w.tap(2, settingsView(newAccount))
	w.until(t, "the session is asked for", func() bool { return w.told("Pega aquí la cookie") == 1 })
	w.hear(3, "user-9.b.c.d.e", 77)
	w.until(t, "it is checked", func() bool { return w.told("¿Añadir <b>") == 1 })
	w.mu.Lock()
	_, rest, _ := strings.Cut(w.keys, settingsView(newAccount, pressYes, ""))
	w.mu.Unlock()
	id, _, _ := strings.Cut(rest, `"`)
	// The first taps come before the question can be answered.
	yes := settingsView(newAccount, pressYes, strings.TrimSpace(id))
	w.until(t, "its inbox is read", func() bool {
		if w.inboxes < 2 && len(w.updates) == 0 {
			w.push(4, yes)
		}
		return w.inboxes == 2
	})
	w.until(t, "its pass is pushed", func() bool {
		return strings.Count(w.pushed["wallapop-catalogue"], "wallapop_last_run_status{") == 2
	})
	eventually(t, func() string { return fmt.Sprint(strings.Count(health(), `"last_read"`)) }, "2")

	w.tap(5, settingsView(refOf(""), accountRemove, pressYes))
	w.until(t, "the first is removed", func() bool { return w.told("quitada") == 1 })
	w.until(t, "its metrics are gone", func() bool {
		return !strings.Contains(w.pushed["wallapop-catalogue"], `account="Principal"`) &&
			strings.Count(w.pushed["wallapop-catalogue"], "wallapop_last_run_status") > 0
	})
	eventually(t, func() string { return fmt.Sprint(strings.Count(health(), `"last_read"`)) }, "1")
	stop()
	finished(t, done)
	if strings.Contains(w.logged.String(), "user-9") {
		t.Error("the session is in the log")
	}
}

func TestARemovalWhileAPassRuns(t *testing.T) {
	setUp := func(t *testing.T, w *world) (*account.Set, *commands.Lanes) {
		w.pushed = map[string]string{}
		srv := httptest.NewServer(w)
		t.Cleanup(srv.Close)
		cfg := config.Config{DataDir: t.TempDir(), BaseURL: srv.URL, WebURL: srv.URL, Scheme: "none", Interval: time.Hour, RetryEvery: time.Hour}
		accounts, err := account.Open(cfg.DataDir, []string{"north", "south"})
		if err != nil {
			t.Fatal(err)
		}
		south := accounts.List()[1]
		if err := south.Store.Save(session.New("a.b.c.d.e")); err != nil {
			t.Fatal(err)
		}
		lanes := &commands.Lanes{}
		newPassLoops(cfg, accounts, lanes, slog.New(slog.NewTextHandler(w, nil))).start(t.Context(), south)
		return accounts, lanes
	}
	remove := func(t *testing.T, accounts *account.Set) chan error {
		ended := make(chan error, 1)
		go func() {
			_, err := accounts.Remove(t.Context(), accounts.List()[1])
			ended <- err
		}()
		return ended
	}

	t.Run("halfway", func(t *testing.T) {
		w := &world{answering: make(chan struct{})}
		accounts, lanes := setUp(t, w)
		w.until(t, "the pass is halfway", func() bool { return w.held > 0 })
		ended := remove(t, accounts)
		finished(t, ended)
		close(w.answering)
		lanes.Wait()
		if len(accounts.List()) != 1 || !accounts.Removed("south") {
			t.Error("it was not removed")
		}
	})
	t.Run("waiting for its turn", func(t *testing.T) {
		if err := passing.Lock(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer passing.Unlock()
		w := &world{}
		accounts, lanes := setUp(t, w)
		finished(t, remove(t, accounts))
		lanes.Wait()
		if raw := w.logged.String(); strings.Contains(raw, "level=ERROR") {
			t.Error(raw)
		}
	})
}
