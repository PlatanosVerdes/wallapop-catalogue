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
	mu    sync.Mutex
	talks []wallapop.Conversation
	// offers are by the id of the chat's link, which purchases do not share.
	offers    map[string]wallapop.Offer
	purchases []wallapop.Purchase
	// lands has an answer to an offer take effect even when it fails, and deaf none when it works.
	lands, deaf bool
	// onAnswer runs when an answer to an offer arrives.
	onAnswer func()
	items    []wallapop.Item
	fail     map[string]error // by listing, or by method
	did      []string
	sending  chan struct{}
	// said is what was written in each conversation, oldest first.
	said map[string][]wallapop.ChatMessage
	// deleting holds the deletions until it is closed, and onDelete runs in each.
	deleting chan struct{}
	onDelete func()
	actions  wallapop.Actions
	// asked are the listings whose actions were read.
	asked     []string
	overLimit bool
	vacation  wallapop.Vacation
	// listing is somebody else's, by its slug, and terms what may be offered for it.
	listing map[string]wallapop.Listing
	terms   map[string]wallapop.Terms
	// undated is a site that turns the holidays on without saying until when.
	undated bool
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

func (s *fakeShop) Inbox(context.Context, string, int) (wallapop.Inbox, error) {
	return wallapop.Inbox{Conversations: s.talks}, s.fail["inbox"]
}

func (s *fakeShop) SendMessage(_ context.Context, c wallapop.Conversation, text string) error {
	if s.sending != nil {
		<-s.sending
	}
	if err := s.act("send", c.ID+": "+text); err != nil {
		return err
	}
	s.say(c.ID, wallapop.ChatMessage{Mine: true, Kind: "text", Text: text, At: time.Now()})
	return nil
}

// say answers what there was before.
func (s *fakeShop) say(chat string, messages ...wallapop.ChatMessage) []wallapop.ChatMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.said == nil {
		s.said = map[string][]wallapop.ChatMessage{}
	}
	before := slices.Clone(s.said[chat])
	s.said[chat] = append(s.said[chat], messages...)
	return before
}

func (s *fakeShop) Purchases(context.Context, string, string) ([]wallapop.Purchase, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.purchases), s.fail["purchases"]
}

func (s *fakeShop) Offer(_ context.Context, id string) (wallapop.Offer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fail["offer"]; err != nil {
		return wallapop.Offer{}, err
	}
	offer, ok := s.offers[id]
	if !ok {
		return wallapop.Offer{}, wallapop.ErrNotFound
	}
	return offer, nil
}

func (s *fakeShop) changeOffer(id string, change func(*wallapop.Offer)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.offers[id]
	change(&o)
	s.offers[id] = o
}

func (s *fakeShop) answer(method, id, status string, price wallapop.Price) error {
	if s.onAnswer != nil {
		s.onAnswer()
	}
	what := id
	if price.Amount > 0 {
		what += " " + euros(price)
	}
	err := s.act(method, what)
	if (err == nil && !s.deaf) || s.lands {
		s.changeOffer(id, func(o *wallapop.Offer) {
			o.Accept, o.Decline, o.Counter, o.Status = false, false, false, status
			if price.Amount > 0 {
				o.Price = price
			}
		})
	}
	return err
}

func (s *fakeShop) AcceptOffer(_ context.Context, _ wallapop.Conversation, id string) error {
	return s.answer("accept", id, "Pendiente de compra", wallapop.Price{})
}

func (s *fakeShop) DeclineOffer(_ context.Context, _ wallapop.Conversation, id string) error {
	return s.answer("decline", id, "Oferta rechazada", wallapop.Price{})
}

func (s *fakeShop) CounterOffer(_ context.Context, _ wallapop.Conversation, id string, price wallapop.Price) error {
	return s.answer("counter", id, "Pendiente de respuesta", price)
}

func (s *fakeShop) UserID(context.Context) (string, error) { return "me", s.fail["user"] }

func (s *fakeShop) Listing(_ context.Context, slug string) (wallapop.Listing, error) {
	item, ok := s.listing[slug]
	if !ok {
		return item, errors.Join(wallapop.ErrNotFound, s.fail["listing"])
	}
	return item, s.fail["listing"]
}

func (s *fakeShop) Terms(_ context.Context, id string) (wallapop.Terms, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, id)
	return s.terms[id], s.fail["terms"]
}

// MakeOffer lands like an answer to an offer does.
func (s *fakeShop) MakeOffer(_ context.Context, c wallapop.Conversation, id string, price wallapop.Price) error {
	if s.onAnswer != nil {
		s.onAnswer()
	}
	err := s.act("bid", c.ItemID+" "+euros(price))
	if (err == nil && !s.deaf) || s.lands {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.offers == nil {
			s.offers = map[string]wallapop.Offer{}
		}
		s.offers[id] = wallapop.Offer{ID: id, Price: price, Asking: s.terms[c.ItemID].Price, Items: 1, Status: "Pendiente de respuesta"}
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
	if s.deleting != nil {
		<-s.deleting
	}
	if s.onDelete != nil {
		s.onDelete()
	}
	if err := s.act("delete", id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = slices.DeleteFunc(s.items, func(i wallapop.Item) bool { return i.ID == id })
	return nil
}

func (s *fakeShop) ActivateItem(_ context.Context, id string) error {
	if err := s.act("activate", id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].ID == id && !s.overLimit {
			s.items[i].LimitStatus = "allowed"
		}
	}
	return nil
}

func (s *fakeShop) Vacation(context.Context) (wallapop.Vacation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fail["vacation"]; err != nil {
		return wallapop.Vacation{}, err
	}
	v := s.vacation
	v.Conditions = []string{"No se podrán <comprar>", "Seguirán visibles"}
	return v, nil
}

func (s *fakeShop) SetVacation(_ context.Context, until time.Time) error {
	if err := s.act("set vacation", until.Format(dayLayout)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vacation = wallapop.Vacation{On: !until.IsZero(), Until: until}
	if s.undated {
		s.vacation.Until = time.Time{}
	}
	return nil
}

func (s *fakeShop) ItemActions(_ context.Context, id string) (wallapop.Actions, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, id)
	return s.actions, s.fail["actions"]
}

type shown struct {
	id      int64
	text    string
	keys    telegram.Keyboard
	replyTo string
	asks    bool
	gone    bool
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
	// empty counts what Telegram refuses for having no text.
	empty int
	// frozen fails every edit, and stuck every delete.
	frozen, stuck bool
	// deleted are the owner's messages removed from the chat.
	deleted []int64
}

// alive is the chat as it is left.
func (p *phone) alive() []shown {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(p.chat), func(m shown) bool { return m.gone })
}

func (p *phone) erased() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.deleted)
}

func (p *phone) set(change func(*phone)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

func (p *phone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = r.ParseForm()
	method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	text := r.Form.Get("text")
	if p.frozen && method == "editMessageText" {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if text == "" && (method == "sendMessage" || method == "editMessageText") {
		p.empty++
		w.WriteHeader(http.StatusBadRequest)
		return
	}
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
	id, _ := strconv.ParseInt(r.Form.Get("message_id"), 10, 64)
	at := int(id) - 1000
	known := at >= 0 && at < len(p.chat)
	if known && p.chat[at].gone {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "message to edit not found")
		return
	}
	switch method {
	case "deleteMessage":
		switch {
		case p.stuck:
			w.WriteHeader(http.StatusBadRequest)
			return
		case known:
			p.chat[at].gone = true
		default:
			p.deleted = append(p.deleted, id)
		}
	case "editMessageReplyMarkup":
		if known {
			p.chat[at].keys = m.keys
		}
	case "sendMessage":
		m.id = int64(1000 + len(p.chat))
		p.chat = append(p.chat, m)
	case "editMessageText":
		if m.id = id; known {
			p.chat[at] = m
		}
	case "answerCallbackQuery":
		p.toasts = append(p.toasts, text)
	}
	fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, m.id)
}

func (p *phone) last(t *testing.T) shown {
	t.Helper()
	chat := p.alive()
	if len(chat) == 0 {
		t.Fatal("the chat is empty")
	}
	return chat[len(chat)-1]
}

func (p *phone) message(id int64) shown {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.chat[id-1000]
}

func (p *phone) count() int {
	return len(p.alive())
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
	d.botState = newBotState(config.Config{DataDir: dir, TelegramChat: "42"}, accounts, d.l, book)
	d.pause, d.readFirst = 0, 0
	d.open = func(_ context.Context, a *account.Account) (shop, error) {
		at := slices.Index([]string{"north", "south"}, a.Name)
		if at < 0 {
			return &fakeShop{}, nil
		}
		return d.shops[at], d.shops[at].fail["open"]
	}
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
	return wallapop.Conversation{ID: id, SelfID: "me", BuyerID: "b", ItemID: "i", With: "Ana <3", Item: "Desk & lamp", ItemSlug: "desk-1", Price: wallapop.Price{Amount: 160, Currency: "EUR"}, Mine: true}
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
	if told, err := d.tell(context.Background(), d.at(n), notice); err != nil || told == 0 {
		t.Fatalf("told %d: %v", told, err)
	}
	d.lanes.Wait()
	return d.phone.last(t)
}

func TestANoticeSaysWhoWhatAndWhere(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("Is <b>it</b> free?", "", "Hello & bye")})
	wants(t, m.text, "Ana &lt;3", "Desk &amp; lamp", "160 €", "para south", "Is &lt;b&gt;it&lt;/b&gt; free?\n"+onlyInApp+"\nHello &amp; bye")
	if strings.Contains(m.text, "(vende)") {
		t.Error("a sale reads as a purchase")
	}
	raw, _ := json.Marshal(m.keys)
	wants(t, string(raw), "https://es.wallapop.com/item/desk-1", "Responder")

	buying := talkOf("c")
	buying.Mine = false
	wants(t, d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: buying, Messages: texts("hi")}).text, "(vende)")
	wants(t, d.notice(t, 0, inbox.Notice{Kind: inbox.Sale, Chat: talkOf("c"), Messages: texts("<sold>")}).text, "Venta", "&lt;sold&gt;", "para north")
}

func TestLongMessagesFitTelegram(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	chat := talkOf("c")
	chat.With, chat.Item = strings.Repeat("😀", 500), strings.Repeat("&", 500)
	long := inbox.Notice{Kind: inbox.Message, Chat: chat, Messages: texts(strings.Repeat("😀", 5000), "second", strings.Repeat("x", 2990), "y")}
	for range 26 {
		long.Messages = append(long.Messages, texts(strings.Repeat("z", 500))...)
	}
	told, err := d.tell(context.Background(), d.at(0), long)
	if err != nil || told != 30 || d.phone.count() != 1 {
		t.Fatalf("told %d in %d cards: %v", told, d.phone.count(), err)
	}
	m := d.phone.last(t)
	if size := visibleSize(m.text); size > telegram.TextLimit {
		t.Errorf("a notice of %d", size)
	}
	wants(t, m.text, "😀…", "\nsecond\n", "x…\ny\n", "z…")
	if got := strings.Count(m.text, "z…"); got != 26 {
		t.Errorf("%d of the 26 last ones", got)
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
	if told, err := d.tell(context.Background(), d.at(0), inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("a")}); told != 0 || err == nil {
		t.Errorf("a bot nobody started told %d: %v", told, err)
	}
}

func TestAReplyGoesToItsConversationFromItsAccount(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	north := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c1"), Messages: texts("hi")})
	south := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c2"), Messages: texts("hi")})

	d.reply(1, south.id, "from the south")
	wants(t, d.phone.message(south.id).text, "from the south ✓")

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
		"loose text":       {0, "hello", looseText},
		"unknown message":  {5555, "hello", looseText},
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
	wants(t, failed.text, "No enviado", "Refused &lt;x&gt;")

	delete(d.shops[0].fail, "send")
	again := failed.button(t, "Reintentar")
	d.press(failed.id, again)
	d.press(failed.id, again)
	d.lanes.Wait()
	wants(t, d.phone.message(failed.id).text, "hello ✓")
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: hello", "send c: hello"}) {
		t.Errorf("sent %v, want one failure and one success", got)
	}

	d.shops[0].fail["send"] = fmt.Errorf("%w: cut", wallapop.ErrOutcomeUnknown)
	d.reply(2, m.id, "maybe")
	unsure := d.phone.last(t)
	wants(t, unsure.text, "No sé si le ha llegado")
	if unsure.has("Reintentar") {
		t.Error("a message that may have been sent offers to be sent again")
	}

	d.shops[0].fail["open"] = wallapop.ErrUnauthorized
	d.reply(3, m.id, "closed")
	wants(t, d.phone.last(t).text, "No enviado", "volver a entrar")
}

// Telegram is down while the reply is sent, refused or left in doubt.
func TestAnOutcomeIsToldOnceTelegramIsBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		method string
		err    error
		want   string
		again  bool
	}{
		"sent":     {want: "hello ✓"},
		"unsure":   {"send", wallapop.ErrOutcomeUnknown, "No sé si le ha llegado", false},
		"refused":  {"send", errors.New("refused"), "No enviado", true},
		"not open": {"open", errors.New("no route"), "No enviado", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
			d.shops[0].fail[tc.method] = tc.err
			d.phone.set(func(p *phone) { p.status = http.StatusBadGateway })
			d.reply(1, m.id, "hello")
			d.tellPending(t.Context())
			d.lanes.Wait()
			d.phone.set(func(p *phone) { p.status = 0 })
			before := d.shops[0].done()

			d.tellPending(t.Context())
			d.tellPending(t.Context())
			d.lanes.Wait()
			if d.phone.count() != 1 || !slices.Equal(d.shops[0].done(), before) {
				t.Fatalf("%d messages after doing %v", d.phone.count(), d.shops[0].done())
			}
			told := d.phone.last(t)
			wants(t, told.text, tc.want, "hi", "hello")
			// What went wrong rings again, and an edit does not.
			if moved := told.id != m.id; moved == (name == "sent") {
				t.Errorf("told in %d, and the card was %d", told.id, m.id)
			}
			if told.has("Reintentar") != tc.again {
				t.Errorf("the buttons are %+v", told.keys)
			}
			if tc.again {
				delete(d.shops[0].fail, tc.method)
				wants(t, d.tap(t, told.id, "Reintentar").text, "hello ✓")
			}
		})
	}
}

func TestSendingAgainNeverGetsStuck(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.shops[0].fail["send"] = errors.New("boom")
	d.reply(1, m.id, "hello")
	failed := d.phone.last(t)

	d.phone.set(func(p *phone) { p.status = http.StatusBadGateway })
	again := failed.button(t, "Reintentar")
	d.press(failed.id, again)
	d.lanes.Wait()
	d.phone.set(func(p *phone) { p.status = 0 })
	delete(d.shops[0].fail, "send")
	d.phone.set(func(p *phone) { p.frozen, p.stuck = true, true })
	d.press(failed.id, again)
	d.lanes.Wait()
	wants(t, d.phone.last(t).text, "hello ✓")
	if got := d.shops[0].done(); len(got) != 3 {
		t.Errorf("tried %v", got)
	}
	// The old message could not be deleted, and its button may still be pressed.
	d.press(failed.id, again)
	d.lanes.Wait()
	wants(t, d.phone.toast(), "Ya se envió")
	if got := d.shops[0].done(); len(got) != 3 {
		t.Errorf("sent again: %v", got)
	}
}

func TestAReplyFromAnotherUserSaysSo(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	if link, _ := d.book.Find(m.id); link.Chat.SelfID != "me" {
		t.Errorf("the user of the conversation was lost: %+v", link.Chat)
	}
	d.shops[0].fail["send"] = wallapop.ErrOtherUser
	d.reply(1, m.id, "hello")
	wants(t, d.phone.last(t).text, "No enviado", "es de otro usuario de Wallapop")
}

func TestAReplyLeftForAfterTheRestart(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	link, _ := d.book.Find(m.id)
	r := inbox.Reply{Message: 1, Account: link.Account, Chat: link.Chat, Text: "hello", State: inbox.Queued}
	if _, err := d.book.Take(r); err != nil {
		t.Fatal(err)
	}
	stopping, cancel := context.WithCancel(t.Context())
	cancel()
	d.deliver(stopping, d.at(0), r)
	if left := d.book.Unfinished(); len(left) != 1 || len(d.shops[0].done()) != 0 {
		t.Errorf("a stopping service did %v and left %+v", d.shops[0].done(), left)
	}
}

func TestWarnings(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	var early []string
	d.passSoon = func(a *account.Account) { early = append(early, a.Name) }
	chat := talkOf("c")
	for _, tc := range []struct {
		trouble inbox.Trouble
		chat    *wallapop.Conversation
		want    []string
	}{
		{inbox.SessionRejected, nil, []string{"⚠️ <b>south: Hay que volver a entrar</b>\nHasta entonces no aviso ni renuevo"}},
		{inbox.MemoryLost, nil, []string{"Puede que me haya saltado algún mensaje o venta de <b>south</b>"}},
		{inbox.NotReadable, nil, []string{"algo de <b>south</b> que no puedo leer"}},
		{inbox.NotReadable, &chat, []string{"algo que no puedo leer", "Ana &lt;3, para south"}},
	} {
		if err := d.warn(t.Context(), d.at(1), tc.trouble, tc.chat); err != nil {
			t.Fatal(err)
		}
		wants(t, d.phone.last(t).text, tc.want...)
	}
	d.reply(1, d.phone.last(t).id, "hello")
	if got := d.shops[1].done(); !slices.Equal(got, []string{"send c: hello"}) {
		t.Errorf("answering the warning did %v", got)
	}
	if !slices.Equal(early, []string{"south"}) {
		t.Errorf("brought forward the passes of %v", early)
	}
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
	ask := d.tap(t, late.id, "Reintentar")
	wants(t, ask.text, "¿Enviarlo igual a Ana &lt;3, para north? Es de hace 3 horas\nDesk &amp; lamp, 160 €\n\nhours")
	wants(t, d.tap(t, late.id, "Volver").text, "hi", "hours\n⚠️ No enviado: Me ha llegado tarde")
	if got := d.shops[0].done(); len(got) != 1 {
		t.Fatalf("it was sent without a yes: %v", got)
	}
	d.tap(t, late.id, "Reintentar")
	wants(t, d.tap(t, late.id, "Sí").text, "hi", "hours ✓")
	if got := d.shops[0].done(); len(got) != 2 || got[1] != "send c: hours" {
		t.Errorf("sent %v", got)
	}
}

func TestRepliesCutShortByAStop(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	for id, state := range map[int64]inbox.ReplyState{1: inbox.Queued, 2: inbox.Sending} {
		if _, err := d.book.Take(inbox.Reply{Message: id, Account: "north", Chat: talkOf("c"), Text: fmt.Sprint("text ", id), State: state, At: time.Now().Add(time.Duration(id) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	d = openDesk(t, dir, p)
	d.settleUnfinished()
	d.tellPending(context.Background())
	d.lanes.Wait()
	if p.count() != 1 || len(d.shops[0].done()) != 0 {
		t.Fatalf("told %d, did %v", p.count(), d.shops[0].done())
	}
	m := p.last(t)
	wants(t, m.text, "text 1\n⚠️ 1. No enviado: Me he reiniciado", "text 2\n❓", "No sé si le ha llegado")
	// Only what was not sent can be repeated.
	d.tap(t, m.id, "Reintentar")
	if d.phone.last(t).has("Reintentar") {
		t.Error("offers to repeat what may have been sent")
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
	list := d.phone.last(t)
	if !list.has("🔵 " + day(now, now) + "  Ana <3, Desk & lamp, south") {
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

func TestTheListOfConversationsGoesByDate(t *testing.T) {
	t.Parallel()
	d := stocked(t)
	now := time.Now()
	talk := func(id, who string, ago int, mine bool) wallapop.Conversation {
		c := person(id, who, "Mesa", 40)
		c.Messages = []wallapop.ChatMessage{{ID: "1", Kind: "text", Text: "Hola", At: now.AddDate(0, 0, -ago), Mine: mine}}
		return c
	}
	d.shops[0].talks = []wallapop.Conversation{talk("c1", "Ana", 30, false), talk("c2", "Bea", 2, true)}
	d.shops[1].talks = []wallapop.Conversation{talk("c3", "Carla", 0, true), talk("c4", "Dani", 1, false)}
	id, _ := d.menu(t)

	names := func(m shown) (got []string) {
		for _, row := range m.keys.Rows {
			for _, name := range []string{"Ana", "Bea", "Carla", "Dani"} {
				if strings.Contains(row[0].Text, name) {
					got = append(got, name)
				}
			}
		}
		return got
	}
	all := d.tap(t, id, "Mensajes")
	wants(t, all.text, "2 pendientes")
	if got := names(all); !slices.Equal(got, []string{"Carla", "Dani", "Bea", "Ana"}) {
		t.Errorf("the list goes %v", got)
	}
	if !all.has("🔵 Ayer  Dani, Mesa, south") {
		t.Errorf("it shows %+v", all.keys)
	}
	if got := names(d.tap(t, id, "Pendientes")); !slices.Equal(got, []string{"Dani", "Ana"}) {
		t.Errorf("without an answer there are %v", got)
	}
	if got := names(d.tap(t, id, "Todas")); len(got) != 4 {
		t.Errorf("all of them are %v", got)
	}
}

func TestDay(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 9, 30, 0, 0, time.Local)
	for want, at := range map[string]time.Time{
		"08:05":    time.Date(2027, 1, 1, 8, 5, 0, 0, time.Local),
		"Ayer":     time.Date(2026, 12, 31, 23, 59, 0, 0, time.Local),
		"30/12/26": time.Date(2026, 12, 30, 9, 0, 0, 0, time.Local),
	} {
		if got := day(at, now); got != want {
			t.Errorf("%v reads %q, want %q", at, got, want)
		}
	}
}

func TestMarkingTheConversationsAsRead(t *testing.T) {
	t.Parallel()
	d := stocked(t)
	now := time.Now()
	says := func(id, who string, at time.Time) wallapop.Conversation {
		c := person(id, who, "Mesa", 40)
		c.Messages = []wallapop.ChatMessage{{ID: "1", Kind: "text", Text: "Hola", At: at}}
		return c
	}
	d.shops[0].talks = []wallapop.Conversation{says("c1", "Ana", now.Add(-2*time.Second))}
	d.shops[1].talks = []wallapop.Conversation{says("c2", "Bea", now.AddDate(0, 0, -40))}
	id, _ := d.menu(t)
	mark := d.tap(t, id, "Mensajes").button(t, "Marcar todo leído")

	// Carla writes after the list was drawn, so she was not on it.
	d.shops[1].talks = append(d.shops[1].talks, says("c3", "Carla", now))
	d.hit(id, mark)
	if got := d.phone.toast(); got != "Todo leído" {
		t.Errorf("it says %q", got)
	}
	m := d.phone.message(id)
	wants(t, m.text, "1 pendiente")
	for _, row := range m.keys.Rows {
		if text := row[0].Text; strings.HasPrefix(text, iconWaiting) && !strings.Contains(text, "Carla") && !strings.Contains(text, "Pendientes") {
			t.Errorf("still waiting: %q", text)
		}
	}
	d.hit(id, mark)
	wants(t, d.phone.message(id).text, "1 pendiente")
	if m = d.tap(t, id, "Marcar todo leído"); m.has("☑️ Marcar todo leído") || strings.Contains(m.text, "pendiente") {
		t.Errorf("with all read it shows %q and %+v", m.text, m.keys)
	}

	// Ana again.
	d.shops[0].talks = []wallapop.Conversation{says("c1", "Ana", now.Add(time.Minute))}
	wants(t, d.through(t, id, "Menú", "Mensajes").text, "1 pendiente")

	d.shops[1].fail["open"] = errors.New("answered 500")
	if m = d.through(t, id, "Menú", "Mensajes"); m.has("☑️ Marcar todo leído") {
		t.Error("it can mark an account that was not read")
	}
	d.expectDone(t)
}
