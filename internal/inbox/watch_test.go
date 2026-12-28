package inbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

func (s *site) Inbox(_ context.Context, from string, messages int) ([]wallapop.Conversation, string, error) {
	s.reads++
	if s.err != nil {
		return nil, "", s.err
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
	return all[skip:end], next, nil
}

type ear struct {
	heard []string
	// failAfter is how many notices get through before Telegram fails; -1 is never.
	failAfter int
	// each is how many messages fit in a notice; 0 is all.
	each int
}

var kindNames = map[Kind]string{Message: "message", Offer: "offer", Sale: "sale", Shipping: "shipping"}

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
			want:  []string{"a message 1", "a offer 2", "a message 3"},
		},
		"the same offer again": {
			before: []wallapop.ChatMessage{delivery("1", -1, "X ha hecho una oferta de 10,00€.", "o1")},
			after:  []wallapop.ChatMessage{delivery("2", 2, "La oferta ha caducado", "o1")},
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
