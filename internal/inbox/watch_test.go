package inbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

var start = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func at(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }

func text(id string, minutes int) wallapop.ChatMessage {
	return wallapop.ChatMessage{ID: id, Kind: "text", Text: "text " + id, At: at(minutes)}
}

func mine(m wallapop.ChatMessage) wallapop.ChatMessage {
	m.Mine = true
	return m
}

func delivery(id string, minutes int, words, offer string) wallapop.ChatMessage {
	m := wallapop.ChatMessage{ID: id, Kind: "delivery_generic", Text: words, At: at(minutes)}
	if offer != "" {
		m.OfferURL = "https://wallapop.com/app/chat/offer/" + offer
	}
	return m
}

// site is a fake inbox: conversations sorted by their last message, in pages.
type site struct {
	chats    map[string]*wallapop.Conversation
	pageSize int
	err      error
	reads    int
	// failNext makes every page but the first fail.
	failNext   bool
	unreadable []wallapop.Unreadable
}

func newSite() *site { return &site{chats: map[string]*wallapop.Conversation{}, pageSize: 30} }

func (s *site) add(chat string, messages ...wallapop.ChatMessage) {
	c := s.chats[chat]
	if c == nil {
		c = &wallapop.Conversation{ID: chat, With: "Buyer " + chat, Mine: true}
		s.chats[chat] = c
	}
	for _, m := range messages {
		c.Messages = append([]wallapop.ChatMessage{m}, c.Messages...)
	}
}

func (s *site) Inbox(_ context.Context, from string, messages int) (wallapop.Inbox, error) {
	s.reads++
	if s.err != nil || (s.failNext && from != "") {
		return wallapop.Inbox{}, errors.Join(s.err, errors.New("answered 502"))
	}
	var all []wallapop.Conversation
	for _, c := range s.chats {
		chat := *c
		chat.Messages = slices.Clone(c.Messages[:min(len(c.Messages), messages)])
		all = append(all, chat)
	}
	slices.SortFunc(all, func(a, b wallapop.Conversation) int { return int(newest(b) - newest(a)) })
	skip, _ := strconv.Atoi(from)
	end := min(len(all), skip+s.pageSize)
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	page := wallapop.Inbox{Conversations: all[skip:end], Next: next}
	if from == "" {
		page.Unreadable = s.unreadable
	}
	return page, nil
}

type ear struct {
	heard []string
	// failAfter is how many notices get through before Telegram fails; -1 is never.
	failAfter int
	// each is how many messages fit in a notice; 0 is all.
	each int
	// troubles are what it was warned about, with the conversation.
	troubles []string
}

var kindNames = map[Kind]string{Message: "message", Offer: "offer", OfferNews: "news", Sale: "sale", Shipping: "shipping"}

func (e *ear) tell(_ context.Context, n Notice) (int, error) {
	if e.failAfter == 0 {
		return 0, errors.New("403")
	}
	e.failAfter--
	fits := n.Messages
	if e.each > 0 {
		fits = fits[:min(e.each, len(fits))]
	}
	var ids []string
	for _, m := range fits {
		ids = append(ids, m.ID)
	}
	e.heard = append(e.heard, fmt.Sprintf("%s %s %s", n.Chat.ID, kindNames[n.Kind], strings.Join(ids, "+")))
	return len(fits), nil
}

var troubleNames = map[Trouble]string{SessionRejected: "rejected", MemoryLost: "lost", NotReadable: "unreadable", SessionBack: "back"}

func (e *ear) warn(_ context.Context, t Trouble, chat *wallapop.Conversation) error {
	if e.failAfter == 0 {
		return errors.New("403")
	}
	about := ""
	if chat != nil {
		about = " " + chat.ID
	}
	e.troubles = append(e.troubles, troubleNames[t]+about)
	return nil
}

func (e *ear) expectTroubles(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(e.troubles, want) {
		t.Errorf("warned %q, want %q", e.troubles, want)
	}
	e.troubles = nil
}

func (e *ear) expect(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(e.heard, want) {
		t.Errorf("heard %q, want %q", e.heard, want)
	}
	e.heard = nil
}

func watcher(dir string, s *site, e *ear) *Watcher {
	return &Watcher{
		Dir: dir, Every: time.Minute, MaxWait: 15 * time.Minute,
		Open: func(context.Context) (Reader, error) { return s, nil },
		Tell: e.tell,
		Warn: e.warn,
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func round(t *testing.T, w *Watcher) {
	t.Helper()
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestTheFirstRunIsSilentAndRestartsForgetNothing(t *testing.T) {
	t.Parallel()
	s, e, dir := newSite(), &ear{failAfter: -1}, t.TempDir()
	for i := range 100 {
		s.add(fmt.Sprint("old", i), text(fmt.Sprint("m", i), i))
	}
	w := watcher(dir, s, e)
	round(t, w)
	e.expect(t)
	if s.reads != 1 {
		t.Errorf("the first run read %d pages", s.reads)
	}

	s.add("old3", text("n1", 200), mine(text("n2", 201)), text("n3", 202))
	s.add("fresh", text("f1", 203))
	round(t, w)
	e.expect(t, "old3 message n1+n3", "fresh message f1")

	w = watcher(dir, s, e)
	round(t, w)
	e.expect(t)
	s.add("old50", text("n4", 204))
	round(t, w)
	e.expect(t, "old50 message n4")
	if status := w.Status(); status.LastRead.IsZero() || status.Failures != 0 {
		t.Errorf("status is %+v", status)
	}
}

func TestAnEmptyInboxIsAlsoAFirstRun(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	w := watcher(t.TempDir(), s, e)
	round(t, w)
	s.add("a", text("1", 1))
	round(t, w)
	e.expect(t, "a message 1")
}

func TestWhatTelegramDidNotTakeIsToldLater(t *testing.T) {
	t.Parallel()
	s, e, dir := newSite(), &ear{failAfter: -1}, t.TempDir()
	s.pageSize = 2
	s.add("z", text("0", 0))
	w := watcher(dir, s, e)
	round(t, w)

	s.add("a", text("1", 100))
	s.add("b", text("2", 101))
	s.add("c", text("3", 102))
	e.failAfter = 1
	if err := w.Round(context.Background()); !errors.Is(err, errTelling) {
		t.Fatalf("the round ended with %v", err)
	}
	e.expect(t, "a message 1")
	if got := w.Status(); got.Failures != 1 || got.LastRead.IsZero() || got.Problem == "" {
		t.Errorf("status is %+v", got)
	}

	// Newer talk pushes the pending ones to later pages, and the service restarts in between.
	for i := range 5 {
		s.add(fmt.Sprint("later", i), mine(text(fmt.Sprint("l", i), 300+i)))
	}
	e.failAfter = -1
	round(t, watcher(dir, s, e))
	e.expect(t, "b message 2", "c message 3")
}

func TestALongNoticeIsTakenInParts(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1, each: 2}
	s.add("a", text("0", 0))
	w := watcher(t.TempDir(), s, e)
	round(t, w)
	s.add("a", text("1", 1), text("2", 2), text("3", 3))
	e.failAfter = 1
	if w.Round(context.Background()) == nil {
		t.Fatal("the failure was lost")
	}
	e.expect(t, "a message 1+2")
	e.failAfter = -1
	round(t, w)
	e.expect(t, "a message 3")
}

func TestMoreNewConversationsThanAPage(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	s.add("old", text("0", 0))
	w := watcher(t.TempDir(), s, e)
	round(t, w)
	for i := range 70 {
		s.add(fmt.Sprint("c", i), text(fmt.Sprint("m", i), 100+i))
	}
	round(t, w)
	if len(e.heard) != 70 || e.heard[0] != "c0 message m0" {
		t.Errorf("heard %d: %v", len(e.heard), e.heard[:min(3, len(e.heard))])
	}
}

func TestAMessageThatShowsUpLate(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	s.add("old", text("0", 0))
	w := watcher(t.TempDir(), s, e)
	round(t, w)
	s.add("a", text("2", 20))
	round(t, w)
	s.add("b", text("1", 19))
	round(t, w)
	e.expect(t, "a message 2", "b message 1")
}

func TestKinds(t *testing.T) {
	t.Parallel()
	buying := func(c *wallapop.Conversation) { c.Mine = false }
	for name, tc := range map[string]struct {
		before, after []wallapop.ChatMessage
		change        func(*wallapop.Conversation)
		want          []string
	}{
		"an offer between texts": {
			after: []wallapop.ChatMessage{text("1", 1), delivery("2", 2, "X ha hecho una oferta de 10,00€.", "o1"), text("3", 3)},
			want:  []string{"a message 1+3", "a offer 2"},
		},
		"the same offer again": {
			before: []wallapop.ChatMessage{delivery("1", -1, "X ha hecho una oferta de 10,00€.", "o1")},
			after:  []wallapop.ChatMessage{delivery("2", 2, "La oferta ha caducado", "o1")},
			want:   []string{"a offer 2"},
		},
		"several steps of an offer": {
			after: []wallapop.ChatMessage{delivery("1", 1, "X ha hecho una oferta de 90,00€.", "o1"), mine(delivery("2", 2, "Has hecho una contraoferta de 100,00€.", "o1")),
				delivery("3", 3, "¡Oferta aceptada! El comprador tiene 24h para comprar a este precio antes de que caduque la oferta.", "o1")},
			want: []string{"a offer 3"},
		},
		"what the owner did to an offer": {
			after: []wallapop.ChatMessage{mine(delivery("1", 1, "Has hecho una contraoferta de 100,00€.", "o1"))},
			want:  []string{"a offer 1"},
		},
		"an offer the owner made": {
			change: buying,
			after:  []wallapop.ChatMessage{delivery("1", 1, "¡Oferta aceptada!", "o1")},
			want:   []string{"a offer 1"},
		},
		"an offer the owner made, without a link": {
			change: buying,
			after:  []wallapop.ChatMessage{delivery("1", 1, "X ha rechazado tu oferta", ""), mine(delivery("2", 2, "Has enviado tu oferta", ""))},
			want:   []string{"a news 1"},
		},
		"a sale after its offer": {
			before: []wallapop.ChatMessage{delivery("1", -1, "¡Oferta aceptada!", "o1")},
			after:  []wallapop.ChatMessage{delivery("2", 2, "Felicidades, ¡has hecho una venta! Selecciona un método de envío para continuar.", "")},
			want:   []string{"a sale 2"},
		},
		"another offer": {
			before: []wallapop.ChatMessage{delivery("1", -1, "X ha hecho una oferta de 10,00€.", "o1")},
			after:  []wallapop.ChatMessage{delivery("2", 2, "X ha hecho una oferta de 12,00€.", "o2")},
			want:   []string{"a offer 2"},
		},
		"a sale and its steps": {
			after: []wallapop.ChatMessage{delivery("1", 1, "¡Has vendido tu producto!", ""), delivery("2", 2, "Paquete en camino", ""), delivery("3", 3, "Entregado", "")},
			want:  []string{"a sale 1"},
		},
		"a sale in words nobody knows": {
			after: []wallapop.ChatMessage{delivery("1", 1, "Prepara el paquete", ""), delivery("2", 2, "Paquete en camino", "")},
			want:  []string{"a shipping 1"},
		},
		"a sale that warns it may be called off": {
			after: []wallapop.ChatMessage{delivery("1", 1, "¡Has vendido Lamp! Envíalo en 5 días o la venta se cancelará.", "")},
			want:  []string{"a sale 1"},
		},
		"a sale with the link of its offer": {
			before: []wallapop.ChatMessage{delivery("1", -1, "X ha hecho una oferta de 10,00€.", "o1")},
			after:  []wallapop.ChatMessage{delivery("2", 2, "¡Has vendido Lamp!", "o1")},
			want:   []string{"a sale 2"},
		},
		"an offer without a link": {
			after: []wallapop.ChatMessage{delivery("1", 1, "X ha hecho una oferta de 10,00€.", "")},
			want:  []string{"a news 1"},
		},
		"an offer with a link of no use": {
			after: []wallapop.ChatMessage{delivery("1", 1, "X ha hecho una oferta de 10,00€.", "?src=chat")},
			want:  []string{"a news 1"},
		},
		"offers whose links end alike": {
			after: []wallapop.ChatMessage{delivery("1", 1, "Una oferta de 10,00€.", "o1/items"), delivery("2", 2, "Una oferta de 12,00€.", "o2/items"), delivery("3", 3, "Una oferta de 12,00€.", "o2?src=chat")},
			want:  []string{"a offer 1", "a offer 3"},
		},
		"the claim period of a sale": {
			after: []wallapop.ChatMessage{{ID: "1", Kind: "delivery_transaction_claim_period_started", Text: "Has vendido Lamp", At: at(1)}},
		},
		"a sale called off": {
			after: []wallapop.ChatMessage{delivery("1", 1, "La venta se ha cancelado", "")},
		},
		"steps of a sale from before": {
			before: []wallapop.ChatMessage{delivery("1", -1, "Prepara el paquete", "")},
			after:  []wallapop.ChatMessage{delivery("2", 2, "Paquete en camino", "")},
		},
		"the steps of a purchase": {
			change: buying,
			after:  []wallapop.ChatMessage{delivery("1", 1, "Tu paquete está en camino", ""), text("2", 2)},
			want:   []string{"a message 2"},
		},
		"the site's own notices": {
			after: []wallapop.ChatMessage{{ID: "1", Kind: "review", At: at(1)}, {ID: "2", Kind: "price_drop", At: at(2)}},
		},
		"a kind nobody knows": {
			after: []wallapop.ChatMessage{{ID: "1", Kind: "voice", At: at(1)}},
			want:  []string{"a message 1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, e := newSite(), &ear{failAfter: -1}
			s.add("other", text("0", 0))
			s.add("a", tc.before...)
			if tc.change != nil {
				tc.change(s.chats["a"])
			}
			w := watcher(t.TempDir(), s, e)
			round(t, w)
			s.add("a", tc.after...)
			round(t, w)
			round(t, w)
			e.expect(t, tc.want...)
		})
	}
}

func TestMemoryStaysSmall(t *testing.T) {
	t.Parallel()
	m, err := openMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range chatsKept + 50 {
		m.add(fmt.Sprint("c", i), []wallapop.ChatMessage{text(fmt.Sprint("m", i), i)})
	}
	for i := range messagesKept + 50 {
		m.add("long", []wallapop.ChatMessage{text(fmt.Sprint("l", i), 1000+i)})
	}
	m.trim()
	if len(m.Chats) != chatsKept || len(m.Chats["long"].Messages) != messagesKept {
		t.Errorf("kept %d conversations and %d messages", len(m.Chats), len(m.Chats["long"].Messages))
	}
	for chat, msg := range map[string]wallapop.ChatMessage{"c3": text("m3", 3), "c349": text("m349", 349), "long": text("l2", 1002)} {
		if m.isNew(chat, msg) {
			t.Errorf("%s came back as new in %s", msg.ID, chat)
		}
	}
	if !m.isNew("c3", text("new", 2000)) {
		t.Error("a forgotten conversation cannot say anything new")
	}
}

func TestFailuresWaitLongerAndNeverSpin(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	s.err = fmt.Errorf("reading: %w", wallapop.ErrUnauthorized)
	w := watcher(t.TempDir(), s, e)
	last := time.Duration(0)
	for i := range 40 {
		if w.Round(context.Background()) == nil {
			t.Fatal("the failure was lost")
		}
		wait := w.wait()
		if wait < w.Every || wait > w.MaxWait*6/5 {
			t.Fatalf("after %d failures it waits %s", i+1, wait)
		}
		last = wait
	}
	if last < w.MaxWait*4/5 {
		t.Errorf("after many failures it waits only %s", last)
	}
	if got := w.Status().Problem; got != "the session was rejected" {
		t.Errorf("the problem reads %q", got)
	}
	s.err = nil
	round(t, w)
	if wait := w.wait(); wait > w.Every*6/5 {
		t.Errorf("once it works it still waits %s", wait)
	}
}

func TestAQuietRoundReadsOnePageAndWritesNothing(t *testing.T) {
	t.Parallel()
	s, e, dir := newSite(), &ear{failAfter: -1}, t.TempDir()
	for i := range 70 {
		s.add(fmt.Sprint("c", i), text(fmt.Sprint("m", i), 100*i))
	}
	w := watcher(dir, s, e)
	round(t, w)
	s.add("a", text("new", 100000))
	round(t, w)

	if err := os.Remove(filepath.Join(dir, "inbox.json")); err != nil {
		t.Fatal(err)
	}
	s.reads = 0
	round(t, w)
	if _, err := os.Stat(filepath.Join(dir, "inbox.json")); !errors.Is(err, os.ErrNotExist) || s.reads != 1 {
		t.Errorf("a quiet round read %d pages and wrote its memory: %v", s.reads, err)
	}
}

func TestAPageThatFailsIsReadAgain(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	s.pageSize = 1
	s.add("old", text("0", 0))
	w := watcher(t.TempDir(), s, e)
	round(t, w)
	s.add("a", text("1", 100))
	s.add("b", text("2", 200))
	s.failNext = true
	if w.Round(context.Background()) == nil {
		t.Fatal("the failure was lost")
	}
	e.expect(t, "b message 2")
	s.failNext = false
	round(t, w)
	e.expect(t, "a message 1")
}

func TestARejectedSessionIsToldOnce(t *testing.T) {
	t.Parallel()
	s, e, dir := newSite(), &ear{failAfter: -1}, t.TempDir()
	w := watcher(dir, s, e)
	round(t, w)
	s.err = wallapop.ErrUnauthorized
	e.failAfter = 0
	_ = w.Round(context.Background())
	e.failAfter = -1
	_ = w.Round(context.Background())
	_ = w.Round(context.Background())
	_ = watcher(dir, s, e).Round(context.Background())
	e.expectTroubles(t, "rejected")
	s.err = errors.New("answered 502")
	_ = w.Round(context.Background())
	if !w.Status().Rejected {
		t.Error("another failure hid that the session was rejected")
	}
	s.err = nil
	round(t, w)
	if w.Status().Rejected {
		t.Error("it is still rejected after reading the inbox")
	}
	round(t, w)
	e.expectTroubles(t, "back")
	s.err = wallapop.ErrUnauthorized
	_ = w.Round(context.Background())
	e.expectTroubles(t, "rejected")
}

func TestALostMemoryStartsAnewAndIsTold(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"empty": "", "cut": `{"primed":true,"chats":{"a"`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, e, dir := newSite(), &ear{}, t.TempDir()
			s.add("a", text("1", 1))
			path := filepath.Join(dir, "inbox.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := watcher(dir, s, e).Round(context.Background()); !errors.Is(err, errTelling) {
				t.Fatalf("the round ended with %v", err)
			}
			e.failAfter = -1
			w := watcher(dir, s, e)
			round(t, w)
			round(t, w)
			e.expect(t)
			e.expectTroubles(t, "lost")
			if kept, err := os.ReadFile(path + ".unreadable"); err != nil || string(kept) != content {
				t.Errorf("the old memory was not kept: %q %v", kept, err)
			}
			s.add("a", text("2", 2))
			round(t, w)
			e.expect(t, "a message 2")
		})
	}
}

func TestWhatCannotBeReadIsToldOnceAndStopsNothing(t *testing.T) {
	t.Parallel()
	s, e, dir := newSite(), &ear{failAfter: -1}, t.TempDir()
	s.add("old", text("0", 0))
	s.unreadable = []wallapop.Unreadable{{ConversationID: "known"}}
	w := watcher(dir, s, e)
	round(t, w)
	e.expectTroubles(t)

	s.add("a", text("1", 1))
	s.unreadable = append(s.unreadable, wallapop.Unreadable{ConversationID: "a", MessageID: "2"})
	round(t, w)
	e.expect(t, "a message 1")
	e.expectTroubles(t, "unreadable a")

	s.unreadable = append(s.unreadable, wallapop.Unreadable{}, wallapop.Unreadable{}, wallapop.Unreadable{ConversationID: "b"})
	round(t, w)
	round(t, watcher(dir, s, e))
	e.expectTroubles(t, "unreadable")
}

func TestManyUnreadablePartsAreToldOnce(t *testing.T) {
	t.Parallel()
	for _, n := range []int{unreadableKept, unreadableKept + 1, 3 * unreadableKept} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			s, e := newSite(), &ear{failAfter: -1}
			s.add("a", text("1", 1))
			w := watcher(t.TempDir(), s, e)
			round(t, w)
			part := func(i int) wallapop.Unreadable {
				return wallapop.Unreadable{ConversationID: "a", MessageID: fmt.Sprint(i)}
			}
			for i := range n {
				s.unreadable = append(s.unreadable, part(i))
			}
			for range 3 {
				round(t, w)
			}
			e.expectTroubles(t, "unreadable a")

			s.unreadable = append(s.unreadable[1:], part(n))
			for range 3 {
				round(t, w)
			}
			e.expectTroubles(t, "unreadable a")
			if len(w.memory.Unreadable) != n {
				t.Errorf("remembers %d parts", len(w.memory.Unreadable))
			}
		})
	}
}

func TestTheFirstRunWaitsForADate(t *testing.T) {
	t.Parallel()
	s, e, dir := newSite(), &ear{failAfter: -1}, t.TempDir()
	s.unreadable = []wallapop.Unreadable{{ConversationID: "a"}}
	w := watcher(dir, s, e)
	for range 2 {
		if err := w.Round(t.Context()); !errors.Is(err, errNoStart) {
			t.Fatalf("got %v", err)
		}
	}
	e.expectTroubles(t, "unreadable")
	if w.Status().Failures != 2 {
		t.Errorf("status is %+v", w.Status())
	}

	s.unreadable = nil
	for i := range 40 {
		s.add(fmt.Sprint("old", i), text(fmt.Sprint("m", i), i))
	}
	w = watcher(dir, s, e)
	round(t, w)
	round(t, w)
	e.expect(t)
	s.add("old3", text("new", 100))
	round(t, w)
	e.expect(t, "old3 message new")
}

// A page with nothing readable must not hide the ones behind it.
func TestAPageWithNoDatesDoesNotEndTheRead(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	s.pageSize = 1
	s.add("old", text("0", 0))
	w := watcher(t.TempDir(), s, e)
	round(t, w)
	s.add("a", text("1", 1))
	blank := &blankFirst{site: s}
	w.Open = func(context.Context) (Reader, error) { return blank, nil }
	round(t, w)
	e.expect(t, "a message 1")
}

type blankFirst struct{ site *site }

func (b *blankFirst) Inbox(ctx context.Context, from string, messages int) (wallapop.Inbox, error) {
	if from == "" {
		return wallapop.Inbox{Next: "0"}, nil
	}
	return b.site.Inbox(ctx, from, messages)
}

func TestWakeEndsTheWait(t *testing.T) {
	t.Parallel()
	s, e := newSite(), &ear{failAfter: -1}
	rounds := make(chan struct{}, 10)
	w := watcher(t.TempDir(), s, e)
	w.Every, w.MaxWait = time.Hour, time.Hour
	w.Open = func(context.Context) (Reader, error) { rounds <- struct{}{}; return s, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	<-rounds
	w.Wake()
	select {
	case <-rounds:
	case <-time.After(5 * time.Second):
		t.Error("it kept waiting")
	}
	cancel()
	<-done
}

func TestAMessageComesWithWhatWasSaidBefore(t *testing.T) {
	t.Parallel()
	mine := func(id string, minutes int) wallapop.ChatMessage {
		m := text(id, minutes)
		m.Mine = true
		return m
	}
	chat := wallapop.Conversation{ID: "a", Mine: true, Messages: []wallapop.ChatMessage{
		text("6", 6), mine("5", 5), delivery("4", 4, "X ha hecho una oferta de 10,00€.", "o1"), text("3", 3), mine("2", 2), text("1", 1),
	}}
	fresh := map[string]bool{"3": true, "4": true, "5": true, "6": true}
	notices, _ := sift(chat, nil, func(m wallapop.ChatMessage) bool { return fresh[m.ID] })
	ids := func(messages []wallapop.ChatMessage) (out string) {
		for _, m := range messages {
			out += m.ID
		}
		return out
	}
	if len(notices) != 2 || ids(notices[0].Messages) != "36" || ids(notices[0].Before) != "125" || notices[1].Before != nil {
		t.Errorf("got %+v", notices)
	}
}
