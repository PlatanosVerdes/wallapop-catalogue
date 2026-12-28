package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// fakeShop is one account in a Wallapop that never leaves the test.
type fakeShop struct {
	mu      sync.Mutex
	talks   []wallapop.Conversation
	offers  map[string]wallapop.Offer
	items   []wallapop.Item
	fail    map[string]error // by listing, or by method
	did     []string
	sending chan struct{}
}

func (s *fakeShop) act(method, what string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.did = append(s.did, method+" "+what)
	return errors.Join(s.fail[method], s.fail[what])
}

func (s *fakeShop) done() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.did)
}

func (s *fakeShop) Inbox(context.Context, string, int) ([]wallapop.Conversation, string, error) {
	return s.talks, "", s.fail["inbox"]
}

func (s *fakeShop) SendMessage(_ context.Context, c wallapop.Conversation, text string) error {
	if s.sending != nil {
		<-s.sending
	}
	return s.act("send", c.ID+": "+text)
}

func (s *fakeShop) Offer(_ context.Context, id string) (wallapop.Offer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.offers[id], s.fail["offer"]
}

func (s *fakeShop) settle(id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.offers[id]
	o.Status = status
	s.offers[id] = o
}

func (s *fakeShop) AcceptOffer(_ context.Context, o wallapop.Offer) error {
	err := s.act("accept", o.ID)
	if err == nil {
		s.settle(o.ID, "accepted")
	}
	return err
}

func (s *fakeShop) RejectOffer(_ context.Context, id string) error {
	err := s.act("reject", id)
	if err == nil {
		s.settle(id, "rejected")
	}
	return err
}

func (s *fakeShop) MyItems(context.Context) ([]wallapop.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.items), s.fail["items"]
}

func (s *fakeShop) Reactivate(_ context.Context, id string) error { return s.act("reactivate", id) }

func (s *fakeShop) Reserve(_ context.Context, id string, reserved bool) error {
	if err := s.act("reserve", fmt.Sprint(id, " ", reserved)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].Reserved = &wallapop.Flag{Flag: reserved}
		}
	}
	return nil
}

func (s *fakeShop) DeleteItem(_ context.Context, id string) error {
	if err := s.act("delete", id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = slices.DeleteFunc(s.items, func(i wallapop.Item) bool { return i.ID == id })
	return nil
}

type shown struct {
	id      int64
	text    string
	keys    telegram.Keyboard
	replyTo string
	asks    bool
}

func (m shown) button(t *testing.T, label string) string {
	t.Helper()
	for _, row := range m.keys.Rows {
		for _, button := range row {
			if strings.Contains(button.Text, label) {
				return button.Data
			}
		}
	}
	t.Fatalf("no button %q in %+v\n%s", label, m.keys, m.text)
	return ""
}

func (m shown) has(label string) bool {
	return slices.ContainsFunc(m.keys.Rows, func(row []telegram.Button) bool {
		return slices.ContainsFunc(row, func(b telegram.Button) bool { return strings.Contains(b.Text, label) })
	})
}

// phone is a fake Telegram that keeps the chat as the owner sees it.
type phone struct {
	mu      sync.Mutex
	chat    []shown
	toasts  []string
	status  int
	refuses string
}

func (p *phone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = r.ParseForm()
	method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	text := r.Form.Get("text")
	if p.status != 0 || (p.refuses != "" && strings.Contains(text, p.refuses)) {
		w.WriteHeader(max(p.status, http.StatusBadRequest))
		return
	}
	var markup struct {
		telegram.Keyboard
		Force bool `json:"force_reply"`
	}
	_ = json.Unmarshal([]byte(r.Form.Get("reply_markup")), &markup)
	m := shown{text: text, keys: markup.Keyboard, asks: markup.Force, replyTo: r.Form.Get("reply_parameters")}
	switch method {
	case "sendMessage":
		m.id = int64(1000 + len(p.chat))
		p.chat = append(p.chat, m)
	case "editMessageText":
		m.id, _ = strconv.ParseInt(r.Form.Get("message_id"), 10, 64)
		if at := int(m.id) - 1000; at >= 0 && at < len(p.chat) {
			p.chat[at] = m
		}
	case "answerCallbackQuery":
		p.toasts = append(p.toasts, text)
	}
	fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, m.id)
}

func (p *phone) last(t *testing.T) shown {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.chat) == 0 {
		t.Fatal("the chat is empty")
	}
	return p.chat[len(p.chat)-1]
}

func (p *phone) message(id int64) shown {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.chat[id-1000]
}

func (p *phone) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.chat)
}

func (p *phone) toast() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.toasts) == 0 {
		return ""
	}
	return p.toasts[len(p.toasts)-1]
}

type desk struct {
	*botState
	l     *commands.Listener
	phone *phone
	shops []*fakeShop
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	return openDesk(t, t.TempDir(), &phone{})
}

// openDesk on a folder already used is a restart.
func openDesk(t *testing.T, dir string, p *phone) *desk {
	t.Helper()
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	accounts, err := account.Open(dir, []string{"north", "south"})
	if err != nil {
		t.Fatal(err)
	}
	book, err := inbox.OpenBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	bot := telegram.New("token", "42")
	bot.APIURL = srv.URL + "/bot"
	d := &desk{phone: p, shops: []*fakeShop{{fail: map[string]error{}}, {fail: map[string]error{}}}}
	d.l = &commands.Listener{Bot: bot, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.botState = newBotState(config.Config{DataDir: dir, TelegramChat: "42"}, accounts, d.l, book, func(string) time.Time { return time.Time{} })
	d.deletePause = 0
	d.open = func(_ context.Context, n int) (shop, error) { return d.shops[n], d.shops[n].fail["open"] }
	return d
}

func (d *desk) write(id, replyTo int64, text string, sent time.Time) {
	msg := &telegram.Message{MessageID: id, Text: text, Date: sent.Unix(), Chat: telegram.Chat{ID: 42}}
	if replyTo != 0 {
		msg.ReplyTo = &telegram.Message{MessageID: replyTo}
	}
	d.l.Handle(context.Background(), telegram.Update{Message: msg})
}

func (d *desk) reply(id, replyTo int64, text string) {
	d.write(id, replyTo, text, time.Now())
	d.lanes.Wait()
}

func (d *desk) press(message int64, data string) {
	d.l.Handle(context.Background(), telegram.Update{CallbackQuery: &telegram.CallbackQuery{
		ID: "q", Data: data, Message: &telegram.Message{MessageID: message, Chat: telegram.Chat{ID: 42}},
	}})
}

// tap presses a button the message really has.
func (d *desk) tap(t *testing.T, message int64, label string) shown {
	t.Helper()
	d.press(message, d.phone.message(message).button(t, label))
	d.lanes.Wait()
	return d.phone.message(message)
}

func talkOf(id string) wallapop.Conversation {
	return wallapop.Conversation{ID: id, With: "Ana <3", Item: "Desk & lamp", ItemSlug: "desk-1", Price: wallapop.Price{Amount: 160, Currency: "EUR"}, Mine: true}
}

func texts(list ...string) []wallapop.ChatMessage {
	var out []wallapop.ChatMessage
	for i, text := range list {
		out = append(out, wallapop.ChatMessage{ID: fmt.Sprint(i), Kind: "text", Text: text})
	}
	return out
}

func (d *desk) notice(t *testing.T, n int, notice inbox.Notice) shown {
	t.Helper()
	if told, err := d.tell(context.Background(), n, notice); err != nil || told == 0 {
		t.Fatalf("told %d: %v", told, err)
	}
	return d.phone.last(t)
}

func TestANoticeSaysWhoWhatAndWhere(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("Is <b>it</b> free?", "", "Hello & bye")})
	wants(t, m.text, "Ana &lt;3", "Desk &amp; lamp", "160 €", "Cuenta: south", "Is &lt;b&gt;it&lt;/b&gt; free?\n"+onlyInApp+"\nHello &amp; bye")
	if strings.Contains(m.text, "Compras tú") {
		t.Error("a sale reads as a purchase")
	}
	raw, _ := json.Marshal(m.keys)
	wants(t, string(raw), "https://es.wallapop.com/item/desk-1", "Responder")

	buying := talkOf("c")
	buying.Mine = false
	wants(t, d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: buying, Messages: texts("hi")}).text, "Compras tú")
	wants(t, d.notice(t, 0, inbox.Notice{Kind: inbox.Sale, Chat: talkOf("c"), Messages: texts("<sold>")}).text, "Venta", "&lt;sold&gt;", "Cuenta: north")
}

func TestLongMessagesFitTelegram(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	chat := talkOf("c")
	chat.With, chat.Item = strings.Repeat("😀", 500), strings.Repeat("&", 500)
	long := inbox.Notice{Kind: inbox.Message, Chat: chat, Messages: texts(strings.Repeat("😀", 5000), "second", strings.Repeat("x", 2990), "y")}
	total := 0
	for len(long.Messages) > 0 {
		told, err := d.tell(context.Background(), 0, long)
		if err != nil {
			t.Fatal(err)
		}
		if size := telegram.Size(strings.ReplaceAll(d.phone.last(t).text, "&amp;", "&")); size > telegram.TextLimit {
			t.Errorf("a notice of %d", size)
		}
		long.Messages = long.Messages[told:]
		total++
	}
	if total != 2 {
		t.Errorf("sent in %d notices, want 2", total)
	}
}

func TestANoticeTelegramRefusesIsStillTold(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.phone.refuses = "poison"
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("poison")})
	wants(t, m.text, "no puedo enseñar")
	d.reply(5, m.id, "hello")
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: hello"}) {
		t.Errorf("did %v", got)
	}

	d.phone.status = http.StatusForbidden
	if told, err := d.tell(context.Background(), 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("a")}); told != 0 || err == nil {
		t.Errorf("a bot nobody started told %d: %v", told, err)
	}
}

func TestAReplyGoesToItsConversationFromItsAccount(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	north := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c1"), Messages: texts("hi")})
	south := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c2"), Messages: texts("hi")})

	d.reply(1, south.id, "from the south")
	wants(t, d.phone.last(t).text, "✅ Enviado a <b>Ana &lt;3</b> desde <b>south</b>")
	wants(t, d.phone.last(t).replyTo, `"message_id":1`)

	d.tap(t, north.id, "Responder")
	ask := d.phone.last(t)
	if !ask.asks {
		t.Fatal("the keyboard was not opened")
	}
	d.reply(2, ask.id, "from the north")

	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c1: from the north"}) {
		t.Errorf("north did %v", got)
	}
	if got := d.shops[1].done(); !slices.Equal(got, []string{"send c2: from the south"}) {
		t.Errorf("south did %v", got)
	}
}

func TestRepliesToOnePersonKeepTheirOrder(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	other := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("d"), Messages: texts("hi")})
	d.shops[0].sending = make(chan struct{})
	var want []string
	for i := range 10 {
		d.write(int64(i+1), m.id, fmt.Sprint(i), time.Now())
		want = append(want, fmt.Sprint("send c: ", i))
	}
	// Someone else's answer does not wait for the slow one.
	d.write(50, other.id, "quick", time.Now())
	for deadline := time.Now().Add(5 * time.Second); len(d.shops[1].done()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a slow conversation holds up the others")
		}
	}
	close(d.shops[0].sending)
	d.lanes.Wait()
	if got := d.shops[0].done(); !slices.Equal(got, want) {
		t.Errorf("sent %v", got)
	}
}

func TestTheSameUpdateTwiceSendsOnce(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.write(1, m.id, "once", time.Now())
	d.write(1, m.id, "once", time.Now())
	d.lanes.Wait()
	if got := d.shops[0].done(); len(got) != 1 {
		t.Errorf("sent %v", got)
	}
	d = openDesk(t, dir, p)
	d.reply(1, m.id, "once")
	if got := d.shops[0].done(); len(got) != 0 {
		t.Errorf("sent again after a restart: %v", got)
	}
}

func TestTextForNobodyIsNotSent(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	for name, tc := range map[string]struct {
		replyTo int64
		text    string
		want    string
	}{
		"loose text":       {0, "hello", "No he enviado nada a nadie"},
		"unknown message":  {5555, "hello", "No sé para quién es"},
		"a photo to a man": {m.id, "", "Solo puedo enviar texto"},
	} {
		d.reply(100+tc.replyTo, tc.replyTo, tc.text)
		if got := d.phone.last(t).text; !strings.Contains(got, tc.want) {
			t.Errorf("%s: answered %q", name, got)
		}
	}
	before := d.phone.count()
	d.l.Handle(context.Background(), telegram.Update{Message: &telegram.Message{
		MessageID: 9, Text: "hello", Chat: telegram.Chat{ID: 666}, ReplyTo: &telegram.Message{MessageID: m.id},
	}})
	d.lanes.Wait()
	if d.phone.count() != before || len(d.shops[0].done()) != 0 {
		t.Errorf("a stranger was heard, or something was sent: %v", d.shops[0].done())
	}
}

func TestAReplyThatFails(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.shops[0].fail["send"] = errors.New("refused <x>")
	d.reply(1, m.id, "hello")
	failed := d.phone.last(t)
	wants(t, failed.text, "No se ha enviado", "refused &lt;x&gt;")

	delete(d.shops[0].fail, "send")
	again := failed.button(t, "Enviar ahora")
	d.press(failed.id, again)
	d.press(failed.id, again)
	d.lanes.Wait()
	wants(t, d.phone.message(failed.id).text, "✅ Enviado")
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: hello", "send c: hello"}) {
		t.Errorf("sent %v, want one failure and one success", got)
	}

	d.shops[0].fail["send"] = fmt.Errorf("%w: cut", wallapop.ErrOutcomeUnknown)
	d.reply(2, m.id, "maybe")
	unsure := d.phone.last(t)
	wants(t, unsure.text, "puede haberse enviado o no")
	if unsure.has("Enviar ahora") {
		t.Error("a message that may have been sent offers to be sent again")
	}

	d.shops[0].fail["open"] = wallapop.ErrUnauthorized
	d.reply(3, m.id, "closed")
	wants(t, d.phone.last(t).text, "No se ha enviado", "importarla otra vez")
}

func TestALateReplyAsksFirst(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.write(1, m.id, "five minutes", time.Now().Add(-5*time.Minute))
	d.lanes.Wait()
	if got := d.shops[0].done(); len(got) != 1 {
		t.Fatalf("a reply sent during a restart was not delivered: %v", got)
	}
	d.write(2, m.id, "hours", time.Now().Add(-3*time.Hour))
	d.lanes.Wait()
	late := d.phone.last(t)
	wants(t, late.text, "ha llegado tarde")
	if got := d.shops[0].done(); len(got) != 1 {
		t.Fatalf("a late reply was sent blindly: %v", got)
	}
	d.tap(t, late.id, "Enviar ahora")
	if got := d.shops[0].done(); len(got) != 2 || got[1] != "send c: hours" {
		t.Errorf("sent %v", got)
	}
}

func TestRepliesCutShortByAStop(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	for id, state := range map[int64]inbox.ReplyState{1: inbox.Queued, 2: inbox.Sending} {
		if _, err := d.book.Take(inbox.Reply{Message: id, Account: "north", Chat: talkOf("c"), Text: fmt.Sprint("text ", id), State: state}); err != nil {
			t.Fatal(err)
		}
	}
	d = openDesk(t, dir, p)
	d.settleUnfinished(context.Background(), d.book.Unfinished())
	if p.count() != 2 || len(d.shops[0].done()) != 0 {
		t.Fatalf("told %d, did %v", p.count(), d.shops[0].done())
	}
	for id := int64(1000); id < 1002; id++ {
		m := p.message(id)
		switch {
		case strings.Contains(m.replyTo, `"message_id":1,`):
			wants(t, m.text, "no lo ha recibido")
			d.tap(t, id, "Enviar ahora")
		case m.has("Enviar ahora"):
			t.Errorf("offers to repeat what may have been sent: %s", m.text)
		}
	}
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: text 1"}) {
		t.Errorf("sent %v", got)
	}
	if left := d.book.Unfinished(); len(left) != 0 {
		t.Errorf("still unfinished: %+v", left)
	}
}

func TestTheMessagesPanel(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	chat := talkOf(strings.Repeat("long-id-", 20))
	now := time.Now()
	chat.Messages = []wallapop.ChatMessage{
		{ID: "2", Kind: "text", Text: "newest", At: now},
		{ID: "1", Kind: "text", Text: "older", At: now.Add(-time.Hour), Mine: true},
	}
	d.shops[1].talks = []wallapop.Conversation{chat}
	d.l.Handle(context.Background(), telegram.Update{Message: &telegram.Message{MessageID: 1, Text: "/mensajes", Chat: telegram.Chat{ID: 42}}})
	d.lanes.Wait()
	id := d.phone.last(t).id
	list := d.tap(t, id, "south")
	if !list.has("💬 Ana <3, Desk & lamp") {
		t.Errorf("the list shows %+v", list.keys)
	}
	talk := d.tap(t, id, "Ana")
	wants(t, talk.text, "Tú", "older", "newest")
	if strings.Index(talk.text, "older") > strings.Index(talk.text, "newest") {
		t.Error("the newest message is not the last")
	}
	d.tap(t, id, "Responder")
	d.reply(3, d.phone.last(t).id, "hello")
	if got := d.shops[1].done(); len(got) != 1 || !strings.HasSuffix(got[0], ": hello") {
		t.Errorf("sent %v", got)
	}
}
