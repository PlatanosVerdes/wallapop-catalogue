package inbox

import (
	"errors"
	"path/filepath"
	"slices"
	"sync"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	linksKept   = 500
	repliesKept = 200
)

// Link says which conversation a Telegram message is about.
type Link struct {
	Message int64 `json:"message"`
	// Account is its name in the settings.
	Account string                `json:"account"`
	Chat    wallapop.Conversation `json:"chat"`
	// Offer is the one last shown in the message, nil once it is settled.
	Offer *wallapop.Offer `json:"offer,omitempty"`
	// Reply is the unsent reply the message offers to send.
	Reply int64 `json:"reply,omitempty"`
}

type ReplyState string

const (
	Queued ReplyState = "queued"
	// Sending is saved before the call, so one cut short is never taken for unsent.
	Sending ReplyState = "sending"
	Failed  ReplyState = "failed"
	Settled ReplyState = "settled"
)

// Reply is what the owner wrote for somebody, known by their Telegram message.
type Reply struct {
	Message int64                 `json:"message"`
	Account string                `json:"account"`
	Chat    wallapop.Conversation `json:"chat"`
	// Text is forgotten once it is settled.
	Text  string     `json:"text,omitempty"`
	State ReplyState `json:"state"`
}

// Book is the bot's memory of its own chat, in chat.json in the data folder.
type Book struct {
	path string
	mu   sync.Mutex
	pages
}

type pages struct {
	Links   []Link  `json:"links"`
	Replies []Reply `json:"replies"`
}

func OpenBook(dir string) (*Book, error) {
	b := &Book{path: filepath.Join(dir, "chat.json")}
	return b, load(b.path, &b.pages)
}

// change undoes itself when it cannot be saved: what is not on disk would be done twice.
func (b *Book) change(edit func(*pages)) error {
	next := pages{Links: slices.Clone(b.Links), Replies: slices.Clone(b.Replies)}
	edit(&next)
	next.Links = lastOf(next.Links, linksKept)
	next.Replies = lastOf(next.Replies, repliesKept)
	if err := save(b.path, next); err != nil {
		return err
	}
	b.pages = next
	return nil
}

func lastOf[T any](list []T, kept int) []T { return list[max(0, len(list)-kept):] }

// Tie links a message to its conversation, replacing what the message was before.
func (b *Book) Tie(link Link) error {
	link.Chat.Messages = nil
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.change(func(p *pages) {
		p.Links = slices.DeleteFunc(p.Links, func(l Link) bool { return l.Message == link.Message })
		p.Links = append(p.Links, link)
	})
}

func (b *Book) Find(message int64) (Link, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := slices.IndexFunc(b.Links, func(l Link) bool { return l.Message == message })
	if at < 0 {
		return Link{}, false
	}
	return b.Links[at], true
}

// Take records a reply, and answers false when that message was already taken.
func (b *Book) Take(r Reply) (bool, error) {
	r.Chat.Messages = nil
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.ContainsFunc(b.Replies, func(known Reply) bool { return known.Message == r.Message }) {
		return false, nil
	}
	err := b.change(func(p *pages) { p.Replies = append(p.Replies, r) })
	return err == nil, err
}

var ErrNotThere = errors.New("inbox: that reply is not waiting")

// Move takes a reply from one state to another, so only one of two callers gets it.
func (b *Book) Move(message int64, from, to ReplyState) (Reply, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := slices.IndexFunc(b.Replies, func(r Reply) bool { return r.Message == message && r.State == from })
	if at < 0 {
		return Reply{}, ErrNotThere
	}
	before := b.Replies[at]
	return before, b.change(func(p *pages) {
		p.Replies[at].State = to
		if to == Settled {
			p.Replies[at].Text = ""
		}
	})
}

// Unfinished answers the replies a stop left halfway.
func (b *Book) Unfinished() []Reply {
	b.mu.Lock()
	defer b.mu.Unlock()
	var left []Reply
	for _, r := range b.Replies {
		if r.State == Queued || r.State == Sending {
			left = append(left, r)
		}
	}
	return left
}
