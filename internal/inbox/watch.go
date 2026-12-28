// Package inbox watches the accounts' conversations and remembers what was told and answered.
package inbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	// perChat is how many messages of each conversation are read.
	perChat  = 30
	maxPages = 20
	// overlap reads a little further than the last round: a message can show up late.
	overlap = 10 * time.Minute
)

type Reader interface {
	Inbox(ctx context.Context, from string, messages int) (wallapop.Inbox, error)
}

// Trouble is something to tell that is no message.
type Trouble int

const (
	// SessionRejected needs the owner to import the session again.
	SessionRejected Trouble = iota
	// MemoryLost means that what came meanwhile was not told.
	MemoryLost
	// NotReadable means there is something in the inbox that could not be read.
	NotReadable
	// SessionBack ends a SessionRejected.
	SessionBack
)

type Watcher struct {
	Dir string
	// Every is the usual wait. It doubles with each failure in a row, up to MaxWait.
	Every   time.Duration
	MaxWait time.Duration
	Open    func(ctx context.Context) (Reader, error)
	// Tell answers how many of the notice's messages are dealt with: Telegram took them, or they are Quiet.
	Tell func(ctx context.Context, n Notice) (int, error)
	// Warn tells a trouble, once if it gets through. The chat is the one it is about, or nil.
	Warn func(ctx context.Context, t Trouble, chat *wallapop.Conversation) error
	// Settings is what the owner turned off, nil for nothing.
	Settings *settings.Store
	Log      *slog.Logger

	memory *memory
	// damaged is set once the log says that the settings cannot be read.
	damaged bool
	once    sync.Once
	wake    chan struct{}

	mu     sync.Mutex
	status Status
}

// Status is public in /healthz, so the problem is a fixed phrase and never an answer's text.
type Status struct {
	LastRead time.Time `json:"last_read,omitzero"`
	Failures int       `json:"failures,omitempty"`
	Problem  string    `json:"problem,omitempty"`
	// Rejected lasts until the inbox is read again.
	Rejected bool `json:"rejected,omitempty"`
}

var (
	errTelling = errors.New("telling it")
	errNoStart = errors.New("nothing in the inbox has a date to start from")
)

func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *Watcher) setup() { w.once.Do(func() { w.wake = make(chan struct{}, 1) }) }

// Wake ends the wait: what made the last round fail may be solved.
func (w *Watcher) Wake() {
	w.setup()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Watcher) Run(ctx context.Context) {
	w.setup()
	for {
		err := w.Round(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.Log.Error("could not go through the inbox", "err", err, "failures", w.Status().Failures)
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-time.After(w.wait()):
		}
	}
}

// wait varies by a fifth, so the calls do not come like clockwork.
func (w *Watcher) wait() time.Duration {
	wait := w.Every
	for range w.Status().Failures {
		if wait *= 2; wait >= w.MaxWait {
			wait = max(w.MaxWait, w.Every)
			break
		}
	}
	return wait*4/5 + rand.N(wait*2/5+1)
}

// Round reads what changed and tells it, stopping at the first notice that does not get through.
func (w *Watcher) Round(ctx context.Context) error {
	if w.memory == nil {
		var err error
		if w.memory, err = openMemory(w.Dir); err != nil {
			w.Log.Error("the memory of the inbox was lost, starting anew", "err", err)
		}
	}
	read, err := w.round(ctx)
	w.note(read, err)
	return errors.Join(err, w.warnRejected(ctx, read, errors.Is(err, wallapop.ErrUnauthorized)))
}

// warnRejected tells it once, until the inbox is read again.
func (w *Watcher) warnRejected(ctx context.Context, read, rejected bool) error {
	switch {
	case rejected && !w.memory.Rejected:
		if err := w.warn(ctx, SessionRejected, nil); err != nil {
			return err
		}
		w.memory.Rejected = true
	case read && w.memory.Rejected:
		if err := w.warn(ctx, SessionBack, nil); err != nil {
			return err
		}
		w.memory.Rejected = false
	default:
		return nil
	}
	return w.memory.save()
}

func (w *Watcher) note(read bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if read {
		w.status.LastRead = time.Now()
		w.status.Rejected = false
	}
	if err == nil {
		w.status.Failures, w.status.Problem = 0, ""
		return
	}
	w.status.Failures++
	w.status.Problem = problem(err)
	w.status.Rejected = w.status.Rejected || errors.Is(err, wallapop.ErrUnauthorized)
}

func problem(err error) string {
	switch {
	case errors.Is(err, errTelling):
		return "telegram does not take the notices"
	case errors.Is(err, wallapop.ErrUnauthorized):
		return "the session was rejected"
	case errors.Is(err, session.ErrMissing):
		return "no session was imported"
	}
	return "the inbox cannot be read"
}

func (w *Watcher) round(ctx context.Context) (read bool, err error) {
	reader, err := w.Open(ctx)
	if err != nil {
		return false, err
	}
	if !w.memory.Primed {
		if read, err := w.prime(ctx, reader); err != nil {
			return read, err
		}
		return true, w.warnLost(ctx)
	}

	seen, err := w.read(ctx, reader)
	read = err == nil
	if err := errors.Join(w.tell(ctx, seen.chats), w.warnUnreadable(ctx, seen), w.warnLost(ctx)); err != nil {
		return read, err
	}
	if err != nil {
		return read, err
	}
	if seen.newest > w.memory.Done {
		w.memory.Done = seen.newest
		return read, w.memory.save()
	}
	return read, nil
}

func (w *Watcher) warn(ctx context.Context, t Trouble, chat *wallapop.Conversation) error {
	if err := w.Warn(ctx, t, chat); err != nil {
		return fmt.Errorf("%w: %w", errTelling, err)
	}
	return nil
}

// chosen is read every time, because the owner may change it during a round.
func (w *Watcher) chosen() settings.Settings {
	chosen, err := w.Settings.Load()
	if err != nil && !w.damaged {
		w.Log.Warn("could not read the settings, so everything is told", "err", err)
	}
	w.damaged = err != nil
	return chosen
}

// silent means that nothing in the inbox is told, so neither is what may be missing from it.
func (w *Watcher) silent() bool {
	chosen := w.chosen()
	return !chosen.On(settings.Messages) && !chosen.On(settings.Offers)
}

func (w *Watcher) warnLost(ctx context.Context) error {
	if !w.memory.Lost {
		return nil
	}
	if !w.silent() {
		if err := w.warn(ctx, MemoryLost, nil); err != nil {
			return err
		}
	}
	w.memory.Lost = false
	return w.memory.save()
}

// warnUnreadable tells all that is new at once: a change in the site's format would touch every
// conversation.
func (w *Watcher) warnUnreadable(ctx context.Context, seen seen) error {
	list := w.memory.newUnreadable(seen.unreadable)
	if len(list) == 0 {
		return nil
	}
	w.Log.Error("part of the inbox could not be read", "parts", len(list))
	var about *wallapop.Conversation
	if id := list[0].ConversationID; !slices.ContainsFunc(list, func(u wallapop.Unreadable) bool { return u.ConversationID != id }) {
		if at := slices.IndexFunc(seen.chats, func(c wallapop.Conversation) bool { return c.ID == id }); at >= 0 {
			about = &seen.chats[at]
		}
	}
	if !w.silent() {
		if err := w.warn(ctx, NotReadable, about); err != nil {
			return err
		}
	}
	w.memory.addUnreadable(seen.unreadable)
	return w.memory.save()
}

// prime takes what is there as known: an account has hundreds of old conversations.
func (w *Watcher) prime(ctx context.Context, reader Reader) (bool, error) {
	page, err := reader.Inbox(ctx, "", perChat)
	if err != nil {
		return false, err
	}
	for _, chat := range page.Conversations {
		w.memory.Floor = max(w.memory.Floor, newest(chat))
	}
	// Without a date to start from, every old conversation would be news once it can be read.
	if w.memory.Floor == 0 && len(page.Unreadable) > 0 {
		return true, errors.Join(errNoStart, w.warnUnreadable(ctx, seen{chats: page.Conversations, unreadable: page.Unreadable}))
	}
	w.memory.addUnreadable(page.Unreadable)
	w.memory.Done = w.memory.Floor
	w.memory.Primed = true
	if err := w.memory.save(); err != nil {
		w.memory.Primed = false
		return true, err
	}
	w.Log.Info("inbox read for the first time, nothing told")
	return true, nil
}

type seen struct {
	chats      []wallapop.Conversation
	unreadable []wallapop.Unreadable
	newest     int64
}

// read follows the pages back to where the last good round began. With an error it still answers
// what it got.
func (w *Watcher) read(ctx context.Context, reader Reader) (seen, error) {
	var got seen
	from := ""
	for range maxPages {
		page, err := reader.Inbox(ctx, from, perChat)
		if err != nil {
			return got, err
		}
		got.unreadable = append(got.unreadable, page.Unreadable...)
		// A page where nothing has a date says nothing about where to stop.
		oldest := int64(math.MaxInt64)
		for _, chat := range page.Conversations {
			got.chats = append(got.chats, chat)
			if at := newest(chat); at > 0 {
				got.newest = max(got.newest, at)
				oldest = at
			}
		}
		if page.Next == "" || page.Next == from || oldest <= ago(overlap, w.memory.Done) {
			return got, nil
		}
		from = page.Next
	}
	w.Log.Warn("the inbox had more pages with news than are read", "pages", maxPages)
	return got, nil
}

type news struct {
	chat   string
	at     time.Time
	notice Notice
}

func (w *Watcher) tell(ctx context.Context, chats []wallapop.Conversation) error {
	var all []news
	changed := false
	chosen := w.chosen()
	seen := map[string]bool{}
	for _, chat := range chats {
		// A conversation moves up while the pages are read, so it can come twice.
		if seen[chat.ID] {
			continue
		}
		seen[chat.ID] = true
		notices, skip := sift(chat, chosen, func(m wallapop.ChatMessage) bool { return w.memory.isNew(chat.ID, m) })
		for _, n := range notices {
			all = append(all, news{chat: chat.ID, at: n.Messages[0].At, notice: n})
		}
		if len(skip) > 0 {
			w.memory.add(chat.ID, skip)
			changed = true
		}
	}
	if changed {
		w.memory.trim()
		if err := w.memory.save(); err != nil {
			return err
		}
	}

	slices.SortStableFunc(all, func(a, b news) int { return a.at.Compare(b.at) })
	for _, n := range all {
		for left := n.notice; len(left.Messages) > 0; left.Full = false {
			left.Quiet = w.chosen().Muted(switchOf(left.Kind), left.Messages[len(left.Messages)-1].At)
			told, err := w.Tell(ctx, left)
			if told > 0 {
				w.memory.add(n.chat, left.Messages[:told])
				w.memory.trim()
				if err := w.memory.save(); err != nil {
					return err
				}
				left.Messages = left.Messages[told:]
			}
			if err == nil && told == 0 {
				err = errors.New("no message was taken")
			}
			if err != nil {
				return fmt.Errorf("%w: %w", errTelling, err)
			}
		}
	}
	return nil
}

// Recent answers the first page alone, newest first, for the menu.
func Recent(ctx context.Context, reader Reader) ([]wallapop.Conversation, error) {
	page, err := reader.Inbox(ctx, "", perChat)
	chats := page.Conversations
	slices.SortStableFunc(chats, func(a, b wallapop.Conversation) int { return cmp.Compare(newest(b), newest(a)) })
	return chats, err
}
