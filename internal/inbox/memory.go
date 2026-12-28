package inbox

import (
	"cmp"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	chatsKept      = 300
	messagesKept   = 2 * perChat
	unreadableKept = 300
)

// memory is what an account was already told. It lives in inbox.json in the account's folder.
type memory struct {
	path string

	Primed bool `json:"primed"`
	// Floor: what is not newer was there before the first run, or was forgotten to stay small.
	Floor int64 `json:"floor"`
	// Done is the newest message of the last round that ended well, where the next can stop.
	Done  int64            `json:"done"`
	Chats map[string]*told `json:"chats"`
	// Unreadable is what could not be read and was already told.
	Unreadable []wallapop.Unreadable `json:"unreadable,omitempty"`
	// Lost is set until the owner knows that an older memory was lost.
	Lost bool `json:"lost,omitempty"`
	// Rejected is set once the owner knows that the session was rejected.
	Rejected bool `json:"rejected,omitempty"`
}

type told struct {
	Floor    int64  `json:"floor"`
	Messages []mark `json:"messages"`
}

type mark struct {
	ID string `json:"id"`
	At int64  `json:"at"`
}

// openMemory always answers a memory that works. The error says that the old one was lost.
func openMemory(dir string) (*memory, error) {
	path := filepath.Join(dir, "inbox.json")
	m, err := load[memory](path)
	m.path = path
	if m.Chats == nil {
		m.Chats = map[string]*told{}
	}
	m.Lost = m.Lost || err != nil
	return &m, err
}

func (m *memory) save() error { return save(m.path, m) }

// newUnreadable leaves out what was told. Those without any id cannot be told apart, so only the first
// counts.
func (m *memory) newUnreadable(list []wallapop.Unreadable) []wallapop.Unreadable {
	var out []wallapop.Unreadable
	for _, u := range list {
		if !slices.Contains(m.Unreadable, u) && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

func (m *memory) addUnreadable(list []wallapop.Unreadable) {
	m.Unreadable = append(m.Unreadable, list...)
	m.Unreadable = m.Unreadable[max(0, len(m.Unreadable)-unreadableKept):]
}

func (m *memory) isNew(chat string, msg wallapop.ChatMessage) bool {
	at := msg.At.UnixMilli()
	t := m.Chats[chat]
	if t == nil {
		return at > m.Floor
	}
	return at > t.Floor && !slices.ContainsFunc(t.Messages, func(known mark) bool { return known.ID == markOf(msg).ID })
}

func (m *memory) add(chat string, messages []wallapop.ChatMessage) {
	t := m.Chats[chat]
	if t == nil {
		t = &told{Floor: m.Floor}
		m.Chats[chat] = t
	}
	for _, msg := range messages {
		t.Messages = append(t.Messages, markOf(msg))
	}
	slices.SortStableFunc(t.Messages, func(a, b mark) int { return cmp.Compare(a.At, b.At) })
	if extra := len(t.Messages) - messagesKept; extra > 0 {
		t.Floor = max(t.Floor, t.Messages[extra-1].At)
		t.Messages = slices.Clone(t.Messages[extra:])
	}
}

// trim forgets the quietest conversations, raising the floor so they do not come back as new.
func (m *memory) trim() {
	extra := len(m.Chats) - chatsKept
	if extra <= 0 {
		return
	}
	ids := make([]string, 0, len(m.Chats))
	for id := range m.Chats {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(m.Chats[a].last(), m.Chats[b].last()) })
	for _, id := range ids[:extra] {
		m.Floor = max(m.Floor, m.Chats[id].last())
		delete(m.Chats, id)
	}
}

func (t *told) last() int64 {
	if len(t.Messages) == 0 {
		return t.Floor
	}
	return t.Messages[len(t.Messages)-1].At
}

func markOf(msg wallapop.ChatMessage) mark {
	at := msg.At.UnixMilli()
	if msg.ID == "" {
		return mark{ID: strconv.FormatInt(at, 10), At: at}
	}
	return mark{ID: msg.ID, At: at}
}

func newest(chat wallapop.Conversation) int64 {
	var at int64
	for _, m := range chat.Messages {
		at = max(at, m.At.UnixMilli())
	}
	return at
}

func ago(d time.Duration, at int64) int64 { return at - d.Milliseconds() }
