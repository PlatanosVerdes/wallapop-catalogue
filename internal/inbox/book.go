package inbox

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	linksKept = 500
	// goneKept is how many deleted cards of a conversation can still be answered: the owner may have been
	// writing to one.
	goneKept    = 2
	repliesKept = 200
	// textsKept is how many cards keep what they say. To answer an older one still works.
	textsKept = 100
)

// Link says which conversation a Telegram message is about.
type Link struct {
	Message int64 `json:"message"`
	// Account is its name in the settings.
	Account string                `json:"account"`
	Chat    wallapop.Conversation `json:"chat"`
	// Notice is what Wallapop wrote about an offer that cannot be read.
	Notice string `json:"notice,omitempty"`
	URL    string `json:"url,omitempty"`
	// Deal is the price offer of the message, zero when there is none.
	Deal Deal `json:"deal,omitzero"`
	// Reply is the unsent reply the message offers to send.
	Reply int64 `json:"reply,omitempty"`
	// Text is what the message says, in HTML. Messages of older versions have none, so they cannot be
	// written again.
	Text string `json:"text,omitempty"`
	// Live is the card of the conversation itself, and not of an offer, a sale or a warning. It has no
	// text. Talk is what it shows, oldest first, and Earlier that there is more before.
	Live    bool   `json:"live,omitempty"`
	Talk    []Line `json:"talk,omitempty"`
	Earlier bool   `json:"earlier,omitempty"`
	// Card is, in a prompt, the message its answer belongs to.
	Card int64 `json:"card,omitempty"`
	// Counter is, in a prompt for a price, the offer it is for.
	Counter string `json:"counter,omitempty"`
	// Buy is a listing the owner may make an offer for, which has no conversation until then. In a prompt,
	// Counter is the id of the offer to make.
	Buy bool `json:"buy,omitempty"`
	// Vacation is, in a prompt for a date, whose holidays it is for.
	Vacation string `json:"vacation,omitempty"`
	// Session is, in a prompt for a session, the account it is for.
	Session string `json:"session,omitempty"`
	// Closed is a message of a removed account, of which nothing else is kept.
	Closed bool `json:"closed,omitempty"`
	// Moved is the message that took the place of this one.
	Moved int64 `json:"moved,omitempty"`
	// Gone is a moved message no longer in the chat.
	Gone bool `json:"gone,omitempty"`
}

type DealState string

const (
	DealOpen DealState = ""
	// DealAnswering is saved before the call, so one cut short is never taken for not done.
	DealAnswering DealState = "answering"
	// DealUnsure is an answer nobody knows whether Wallapop took.
	DealUnsure DealState = "unsure"
	// DealDraft is an offer of the owner that waits for their yes.
	DealDraft DealState = "draft"
)

// Deal is a price offer as its card shows it.
type Deal struct {
	Offer wallapop.Offer `json:"offer"`
	State DealState      `json:"state,omitempty"`
	// Buying means the owner is the buyer.
	Buying bool `json:"buying,omitempty"`
	// New is an offer of the owner that Wallapop has not shown yet, and may not have.
	New bool `json:"new,omitempty"`
	// Accepted means the buyer can now buy at that price.
	Accepted bool `json:"accepted,omitempty"`
	// Proposed means the price is the owner's counter-offer, still without an answer.
	Proposed bool `json:"proposed,omitempty"`
	// Said is the last the chat wrote about it.
	Said string `json:"said,omitempty"`
	// Rung is the price the owner was last told aloud or set, see Ring.
	Rung string `json:"rung,omitempty"`
	// Question is what a yes has to carry. It works once.
	Question string `json:"question,omitempty"`
	// Tries counts the failed reads of one not read yet, or not shown yet by Wallapop.
	Tries int `json:"tries,omitempty"`
	// Outcome is what became of the owner's answer, in HTML, and Untold that Telegram has not taken it.
	Outcome string `json:"outcome,omitempty"`
	Untold  bool   `json:"untold,omitempty"`
}

// Read is false while only its id is known.
func (d Deal) Read() bool { return d.Offer.Price.Currency != "" }

// Ring is what deserves a sound when it changes. To a buyer any answer does.
func (d Deal) Ring() string {
	ring := fmt.Sprint(d.Offer.Price.Cents(), " ", d.Accepted)
	if d.Buying {
		ring += " " + d.Offer.Status
	}
	return ring
}

// Line is a message of a conversation as a card shows it.
type Line struct {
	Mine bool      `json:"mine,omitempty"`
	Text string    `json:"text"`
	At   time.Time `json:"at,omitzero"`
	// New is one that the card was sent to tell, Due an older one still without an answer, and Cut one that
	// goes on.
	New bool `json:"new,omitempty"`
	Due bool `json:"due,omitempty"`
	Cut bool `json:"cut,omitempty"`
}

type ReplyState string

const (
	Queued ReplyState = "queued"
	// Sending is saved before the call, so one cut short is never taken for unsent.
	Sending ReplyState = "sending"
	Sent    ReplyState = "sent"
	// Unsure is a reply nobody knows whether it was sent.
	Unsure ReplyState = "unsure"
	Failed ReplyState = "failed"
)

func (s ReplyState) Settled() bool { return s == Sent || s == Unsure || s == Failed }

// Reply is what the owner wrote for somebody, known by their Telegram message.
type Reply struct {
	Message int64                 `json:"message"`
	Account string                `json:"account"`
	Chat    wallapop.Conversation `json:"chat"`
	Text    string                `json:"text,omitempty"`
	State   ReplyState            `json:"state"`
	// At is when it was written, or sent if it already was.
	At time.Time `json:"at,omitzero"`
	// Outcome is what the owner has to know, in HTML, and Told whether Telegram took it.
	Outcome string `json:"outcome,omitempty"`
	Told    bool   `json:"told,omitempty"`
	// Status is the message that tells it, 0 until there is one.
	Status int64 `json:"status,omitempty"`
	// To is the message it was written to, and Card the one that shows it, 0 until there is one.
	To   int64 `json:"to,omitempty"`
	Card int64 `json:"card,omitempty"`
	// Apart is a reply its card has no room for, told in a message of its own.
	Apart bool `json:"apart,omitempty"`
	// Cleared is set once the owner's message was deleted, so the card has the only copy.
	Cleared bool `json:"cleared,omitempty"`
	// Past is a reply no longer shown with its state: Wallapop shows it as sent, or the owner dismissed it.
	Past bool `json:"past,omitempty"`
}

// Litter is a message with nothing worth keeping.
type Litter struct {
	Message int64     `json:"message"`
	Since   time.Time `json:"since"`
}

// Book is the bot's memory of its own chat, in chat.json in the data folder.
type Book struct {
	path string
	mu   sync.Mutex
	pages
	// written is what the file has.
	written []byte
}

type pages struct {
	Links     []Link     `json:"links"`
	Replies   []Reply    `json:"replies"`
	Deletions []Deletion `json:"deletions,omitempty"`
	// Prompt is the message waiting for the owner to write, 0 for none.
	Prompt int64    `json:"prompt,omitempty"`
	Litter []Litter `json:"litter,omitempty"`
	// Wipes are the messages with a session still to be deleted.
	Wipes []int64 `json:"wipes,omitempty"`
	// Alerts are the warnings about a rejected session still standing, by account.
	Alerts map[string]int64 `json:"alerts,omitempty"`
	// Damaged are the accounts whose owner knows that their settings cannot be read.
	Damaged []string `json:"damaged,omitempty"`
}

// OpenBook always answers a book that works. The error says that the old one was lost.
func OpenBook(dir string) (*Book, error) {
	b := &Book{path: filepath.Join(dir, "chat.json")}
	var err error
	b.pages, err = atomicfile.LoadJSON[pages](b.path)
	return b, err
}

// change is for what must be on disk before going on, or a restart would do it twice. It undoes itself
// when it cannot be saved.
func (b *Book) change(edit func(*pages)) error {
	before := b.pages
	if err := b.note(edit); err != nil {
		b.pages = before
		return err
	}
	return nil
}

// note is for what has already happened: it is kept in memory even when it cannot be saved.
func (b *Book) note(edit func(*pages)) error {
	next := b.pages
	next.Links, next.Replies = slices.Clone(b.Links), slices.Clone(b.Replies)
	next.Deletions, next.Litter = slices.Clone(b.Deletions), slices.Clone(b.Litter)
	next.Wipes = slices.Clone(b.Wipes)
	next.Alerts, next.Damaged = maps.Clone(b.Alerts), slices.Clone(b.pages.Damaged)
	edit(&next)
	next.Links = lastOf(next.Links, linksKept)
	next.Replies = lastOf(next.Replies, repliesKept)
	next.dropTexts()
	b.pages = next
	raw, err := json.Marshal(next)
	if err != nil || bytes.Equal(raw, b.written) {
		return err
	}
	if err := atomicfile.Write(b.path, raw); err != nil {
		b.written = nil
		return err
	}
	b.written = raw
	return nil
}

// dropTexts forgets what the oldest cards say, unless they have an answer that was not sent.
func (p *pages) dropTexts() {
	var cards []int
	for i, l := range p.Links {
		if l.Text != "" || l.Notice != "" || l.Deal.Said != "" || len(l.Talk) > 0 {
			cards = append(cards, i)
		}
	}
	if len(cards) <= textsKept {
		return
	}
	slices.SortFunc(cards, func(a, b int) int { return cmp.Compare(p.Links[a].Message, p.Links[b].Message) })
	for _, i := range cards[:len(cards)-textsKept] {
		l := &p.Links[i]
		if slices.ContainsFunc(p.Replies, func(r Reply) bool { return r.Card == l.Message && r.State != Sent && !r.Past }) {
			continue
		}
		l.Earlier = l.Earlier || len(l.Talk) > 0
		l.Text, l.Talk, l.Notice, l.Deal.Said = "", nil, "", ""
	}
}

func lastOf[T any](list []T, kept int) []T { return list[max(0, len(list)-kept):] }

// Tie links a message to its conversation, replacing what the message was before.
func (b *Book) Tie(link Link) error {
	link.Chat.Messages = nil
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) { p.tie(link) })
}

func (p *pages) tie(link Link) {
	if at := slices.IndexFunc(p.Links, func(l Link) bool { return l.Message == link.Message }); at >= 0 {
		p.Links[at] = link
		return
	}
	p.Links = append(p.Links, link)
}

func (b *Book) Find(message int64) (Link, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.find(message)
}

func (p *pages) find(message int64) (Link, bool) {
	at := slices.IndexFunc(p.Links, func(l Link) bool { return l.Message == message })
	if at < 0 {
		return Link{}, false
	}
	return p.Links[at], true
}

func (p *pages) reply(message int64) int {
	return slices.IndexFunc(p.Replies, func(r Reply) bool { return r.Message == message })
}

// Take records a reply, and answers false when that message was already taken.
func (b *Book) Take(r Reply) (bool, error) {
	r.Chat.Messages = nil
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reply(r.Message) >= 0 {
		return false, nil
	}
	err := b.change(func(p *pages) { p.Replies = append(p.Replies, r) })
	return err == nil, err
}

func (b *Book) Reply(message int64) (Reply, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := b.reply(message)
	if at < 0 {
		return Reply{}, false
	}
	return b.Replies[at], true
}

var ErrNotThere = errors.New("inbox: that is not waiting")

// Move takes a reply from one state to another, so only one of two callers gets it.
func (b *Book) Move(message int64, from, to ReplyState) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := b.reply(message)
	if at < 0 || b.Replies[at].State != from || b.Replies[at].Past {
		return ErrNotThere
	}
	return b.change(func(p *pages) {
		p.Replies[at].State = to
		if to == Sending {
			p.Replies[at].At = time.Now()
		}
	})
}

// Dismiss has a reply that was not sent, or is in doubt, shown no more. It cannot be sent afterwards.
func (b *Book) Dismiss(message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := b.reply(message)
	if at < 0 || b.Replies[at].Past || (b.Replies[at].State != Failed && b.Replies[at].State != Unsure) {
		return ErrNotThere
	}
	return b.change(func(p *pages) { p.Replies[at].Past = true })
}

// Settle records how a reply ended, which is still to be told.
func (b *Book) Settle(message int64, state ReplyState, outcome string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		at := p.reply(message)
		if at < 0 {
			return
		}
		r := &p.Replies[at]
		r.State, r.Outcome, r.Told = state, outcome, false
	})
}

// Told records the message that told how a reply ended.
func (b *Book) Told(message, status int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		if at := p.reply(message); at >= 0 {
			p.Replies[at].Told, p.Replies[at].Status = true, status
		}
	})
}

// Unfinished answers the replies a stop left halfway.
func (b *Book) Unfinished() []Reply {
	return b.replies(func(r Reply) bool { return !r.State.Settled() })
}

// Untold answers the replies whose outcome the owner does not know yet.
func (b *Book) Untold() []Reply {
	return b.replies(func(r Reply) bool { return r.State.Settled() && !r.Told && !r.Past })
}

func (b *Book) replies(wanted func(Reply) bool) []Reply {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(b.Replies), func(r Reply) bool { return !wanted(r) })
}
