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

// File is where the list is, in the folder of the account.
const File = "let_expire.json"

const (
	// holdFor is a little under a day, so the next daily pass is not held too.
	holdFor = 23 * time.Hour
	// kept is far more than an account can have. They are not dropped for missing in the catalogue: it
	// may come short, and the listing would be renewed.
	kept = 500
)

type List struct {
	path string
	mu   sync.Mutex
	// unsaved is what the disk did not take.
	unsaved *saved
}

type saved struct {
	IDs []string `json:"ids"`
	// LostAt is when the list could not be read, and later when the owner was told.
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

func Open(dir string) *List { return &List{path: filepath.Join(dir, File)} }

func (l *List) load() saved {
	if l.unsaved != nil {
		return *l.unsaved
	}
	s, err := atomicfile.LoadJSON[saved](l.path)
	if err == nil && !l.onlyAside() {
		return s
	}
	s = saved{LostAt: time.Now()}
	_ = l.save(s, true)
	return s
}

// onlyAside is a list moved aside by a run that stopped before noting it.
func (l *List) onlyAside() bool {
	_, err := os.Stat(l.path)
	_, aside := os.Stat(l.path + atomicfile.Unreadable)
	return errors.Is(err, os.ErrNotExist) && aside == nil
}

// save keeps in memory what has already happened when the disk does not take it.
func (l *List) save(s saved, happened bool) error {
	err := atomicfile.SaveJSON(l.path, s)
	switch {
	case err == nil:
		l.unsaved = nil
	case happened:
		l.unsaved = &s
	}
	return err
}

// State of a nil list has nothing in it.
func (l *List) State() State {
	if l == nil {
		return State{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.load()
	lost := !s.LostAt.IsZero()
	state := State{
		IDs:    map[string]bool{},
		Held:   lost && (!s.Told || time.Since(s.LostAt) < holdFor),
		Untold: lost && !s.Told,
	}
	for _, id := range s.IDs {
		state.IDs[id] = true
	}
	return state
}

// Set lets a listing expire, or has it renewed again.
func (l *List) Set(id string, let bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.load()
	if slices.Contains(s.IDs, id) == let {
		return nil
	}
	s.IDs = slices.DeleteFunc(slices.Clone(s.IDs), func(other string) bool { return other == id })
	if let {
		s.IDs = append(s.IDs, id)
		s.IDs = s.IDs[max(0, len(s.IDs)-kept):]
	}
	return l.save(s, false)
}

// Told starts the time the owner has to choose again.
func (l *List) Told() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.load()
	s.Told, s.LostAt = true, time.Now()
	return l.save(s, true)
}
