package inbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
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
	Inbox(ctx context.Context, from string, messages int) ([]wallapop.Conversation, string, error)
}

type Watcher struct {
	Dir string
	// Every is the usual wait. It doubles with each failure in a row, up to MaxWait.
	Every   time.Duration
	MaxWait time.Duration
	Open    func(ctx context.Context) (Reader, error)
	// Tell answers how many of the notice's messages Telegram has accepted.
	Tell func(ctx context.Context, n Notice) (int, error)
	Log  *slog.Logger

	memory *memory
	once   sync.Once
	wake   chan struct{}

	mu     sync.Mutex
	status Status
}

// Status is public in /healthz, so the problem is a fixed phrase and never an answer's text.
type Status struct {
	LastRead time.Time `json:"last_read,omitzero"`
	Failures int       `json:"failures,omitempty"`
	Problem  string    `json:"problem,omitempty"`
}

var errTelling = errors.New("telling it")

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
	read, err := w.round(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	if read {
		w.status.LastRead = time.Now()
	}
	w.status.Problem = ""
	if err == nil {
		w.status.Failures = 0
		return nil
	}
	w.status.Failures++
	w.status.Problem = problem(err)
	return err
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
	if w.memory == nil {
		if w.memory, err = openMemory(w.Dir); err != nil {
			return false, err
		}
	}
	reader, err := w.Open(ctx)
	if err != nil {
		return false, err
	}
	if !w.memory.Primed {
		return w.prime(ctx, reader)
	}

	chats, newestSeen, err := w.read(ctx, reader)
	read = err == nil
	if told := w.tell(ctx, chats); told != nil {
		return read, told
	}
	if err != nil {
		return read, err
	}
	if newestSeen > w.memory.Done {
		w.memory.Done = newestSeen
		return read, w.memory.save()
	}
	return read, nil
}

// prime takes what is there as known: an account has hundreds of old conversations.
func (w *Watcher) prime(ctx context.Context, reader Reader) (bool, error) {
	chats, _, err := reader.Inbox(ctx, "", perChat)
	if err != nil {
		return false, err
	}
	for _, chat := range chats {
		w.memory.Floor = max(w.memory.Floor, newest(chat))
	}
	w.memory.Done = w.memory.Floor
	w.memory.Primed = true
	if err := w.memory.save(); err != nil {
		w.memory.Primed = false
		return true, err
	}
	w.Log.Info("inbox read for the first time, nothing told")
	return true, nil
}

// read follows the pages back to where the last good round began. With an error it still answers
// what it got.
func (w *Watcher) read(ctx context.Context, reader Reader) (chats []wallapop.Conversation, newestSeen int64, err error) {
	from := ""
	for range maxPages {
		page, next, err := reader.Inbox(ctx, from, perChat)
		if err != nil {
			return chats, newestSeen, err
		}
		oldest := int64(0)
		for _, chat := range page {
			at := newest(chat)
			if at == 0 {
				continue
			}
			newestSeen = max(newestSeen, at)
			oldest = at
			chats = append(chats, chat)
		}
		if next == "" || next == from || oldest <= ago(overlap, w.memory.Done) {
			return chats, newestSeen, nil
		}
		from = next
	}
	w.Log.Warn("the inbox had more pages with news than are read", "pages", maxPages)
	return chats, newestSeen, nil
}

type news struct {
	chat   string
	at     time.Time
	notice Notice
}

func (w *Watcher) tell(ctx context.Context, chats []wallapop.Conversation) error {
	var all []news
	changed := false
	seen := map[string]bool{}
	for _, chat := range chats {
		// A conversation moves up while the pages are read, so it can come twice.
		if seen[chat.ID] {
			continue
		}
		seen[chat.ID] = true
		notices, skip := sift(chat, func(m wallapop.ChatMessage) bool { return w.memory.isNew(chat.ID, m) })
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
	chats, _, err := reader.Inbox(ctx, "", perChat)
	slices.SortStableFunc(chats, func(a, b wallapop.Conversation) int { return cmp.Compare(newest(b), newest(a)) })
	return chats, err
}
