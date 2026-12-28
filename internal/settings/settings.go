// Package settings remembers what the owner turned off in an account.
package settings

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// File is where the settings are, in the folder of the account.
const File = "settings.json"

type Switch string

const (
	Messages Switch = "messages"
	// Offers leaves the paid sales alone, which are always told.
	Offers   Switch = "offers"
	Renewals Switch = "renewals"
	// Shown is off in a hidden account, which leaves the other switches as they were.
	Shown Switch = "shown"
	// read is never off: its Since is up to when the conversations were marked as read.
	read Switch = "read"
)

type State struct {
	Off bool `json:"off,omitempty"`
	// Since is when it was last turned on again: nothing from before is told.
	Since time.Time `json:"since,omitzero"`
}

// Settings has only what was ever changed. The rest is on.
type Settings map[Switch]State

func (s Settings) On(which Switch) bool { return !s[which].Off }

// Rings says whether what comes now is told: nothing is while the account is hidden.
func (s Settings) Rings(which Switch) bool { return s.On(which) && s.On(Shown) }

// Muted says whether something of that moment is not to be told.
func (s Settings) Muted(which Switch, at time.Time) bool {
	return !s.Rings(which) || at.Before(s[which].Since.Add(-wallapop.ClockSlack)) || at.Before(s[Shown].Since.Add(-wallapop.ClockSlack))
}

// Unread says whether a message of that moment came after the last mark.
func (s Settings) Unread(at time.Time) bool { return at.After(s[read].Since) }

type Store struct {
	path string
	mu   sync.Mutex
}

func Open(dir string) *Store { return &Store{path: filepath.Join(dir, File)} }

// Load answers everything on when there is no file, and also with the error when it cannot be read. That
// one is not moved aside, or the next read would take it for never written.
func (s *Store) Load() (Settings, error) {
	if s == nil {
		return Settings{}, nil
	}
	saved, err := atomicfile.ReadJSON[Settings](s.path)
	if saved == nil {
		saved = Settings{}
	}
	return saved, err
}

// Set also replaces a file that cannot be read, with the rest on.
func (s *Store) Set(which Switch, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, err := s.Load()
	if err == nil && now.On(which) == on {
		return nil
	}
	switch {
	case !on:
		now[which] = State{Off: true}
	case !now.On(which):
		now[which] = State{Since: time.Now()}
	}
	return atomicfile.SaveJSON(s.path, now)
}

// MarkRead marks what came up to a moment, and never goes back. It leaves alone a file that cannot be read,
// since replacing it would turn everything on.
func (s *Store) MarkRead(until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, err := s.Load()
	if err != nil || !now.Unread(until) {
		return err
	}
	now[read] = State{Since: until}
	return atomicfile.SaveJSON(s.path, now)
}
