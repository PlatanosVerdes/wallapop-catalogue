// Package letgo remembers which listings of an account the owner lets expire instead of renewing them.
package letgo

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
)

// holdFor is a little under a day, so the next daily pass is not held too.
const holdFor = 23 * time.Hour

type List struct {
	path string
	mu   sync.Mutex
}

type saved struct {
	IDs []string `json:"ids"`
	// LostAt is when the list could not be read, and Told whether the owner knows.
	LostAt time.Time `json:"lost_at,omitzero"`
	Told   bool      `json:"told,omitempty"`
}

type State struct {
	IDs map[string]bool
	// Held means that nothing may be renewed: the list was lost, and what it had would be shown again.
	Held bool
	// Untold means that the owner does not know yet that it was lost.
	Untold bool
}

func Open(dir string) *List { return &List{path: filepath.Join(dir, "let_expire.json")} }

func (l *List) load() (saved, error) {
	s, err := atomicfile.LoadJSON[saved](l.path)
	if err == nil {
		return s, nil
	}
	s = saved{LostAt: time.Now()}
	if failed := atomicfile.SaveJSON(l.path, s); failed != nil {
		// Back in its place, or the next read would take the list for empty.
		return saved{}, errors.Join(err, failed, os.Rename(l.path+atomicfile.Unreadable, l.path))
	}
	return s, nil
}

// State is held when it answers an error. A nil list has nothing in it.
func (l *List) State() (State, error) {
	if l == nil {
		return State{}, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.load()
	if err != nil {
		return State{Held: true}, err
	}
	state := State{
		IDs:    map[string]bool{},
		Held:   !s.LostAt.IsZero() && time.Since(s.LostAt) < holdFor,
		Untold: !s.LostAt.IsZero() && !s.Told,
	}
	for _, id := range s.IDs {
		state.IDs[id] = true
	}
	return state, nil
}

func (l *List) change(edit func(*saved) bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.load()
	if err != nil {
		return err
	}
	if !edit(&s) {
		return nil
	}
	return atomicfile.SaveJSON(l.path, s)
}

// Set lets a listing expire, or has it renewed again.
func (l *List) Set(id string, let bool) error {
	return l.change(func(s *saved) bool {
		if slices.Contains(s.IDs, id) == let {
			return false
		}
		if let {
			s.IDs = append(s.IDs, id)
		} else {
			s.IDs = slices.DeleteFunc(s.IDs, func(other string) bool { return other == id })
		}
		return true
	})
}

// Forget drops the listings that no longer exist. An empty catalogue is not believed.
func (l *List) Forget(catalogue map[string]bool) error {
	if l == nil || len(catalogue) == 0 {
		return nil
	}
	return l.change(func(s *saved) bool {
		before := len(s.IDs)
		s.IDs = slices.DeleteFunc(s.IDs, func(id string) bool { return !catalogue[id] })
		return len(s.IDs) != before
	})
}

func (l *List) Told() error {
	return l.change(func(s *saved) bool { s.Told = true; return true })
}
