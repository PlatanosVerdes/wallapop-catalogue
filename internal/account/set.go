package account

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
)

var validName = regexp.MustCompile(`^[\p{L}\p{N}_-]+$`)

// unnamed is what people read for an account without a name when there are more.
const unnamed = "Principal"

// Set is the accounts there are. The settings name them until the first change, and accounts.json after it.
type Set struct {
	dir string
	// changing is held while accounts.json or a session is replaced, which may wait for a renewal.
	changing sync.Mutex

	mu    sync.RWMutex
	list  []*Account
	saved saved
}

type saved struct {
	Accounts []entry `json:"accounts"`
	// Adding is an account whose folder may be half made.
	Adding string `json:"adding,omitempty"`
	// Removed keeps the names, so that none is used again.
	Removed []removal `json:"removed,omitempty"`
}

type entry struct {
	Name string `json:"name"`
	// Root is the first account of the settings, with its files next to those of the bot.
	Root bool `json:"root,omitempty"`
}

type removal struct {
	entry
	// Cleared is set once its files are out of the way.
	Cleared bool `json:"cleared,omitempty"`
}

func (s *Set) path() string { return filepath.Join(s.dir, "accounts.json") }

func (s *Set) folder(e entry) string {
	if e.Root {
		return s.dir
	}
	return filepath.Join(s.dir, e.Name)
}

// Open keeps the first account at the root of the data folder, where a single account has always been.
func Open(dataDir string, names []string) (*Set, error) {
	s := &Set{dir: dataDir}
	known, err := atomicfile.ReadJSON[*saved](s.path())
	if err != nil {
		return nil, err
	}
	if known != nil {
		s.saved = *known
	} else {
		if _, err := os.Stat(s.path()); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(fmt.Errorf("reading %s: it names no account", s.path()), err)
		}
		if len(names) == 0 {
			names = []string{""}
		}
		for i, name := range names {
			s.saved.Accounts = append(s.saved.Accounts, entry{Name: name, Root: i == 0})
		}
	}
	if err := s.saved.check(); err != nil {
		return nil, err
	}
	for _, e := range s.saved.Accounts {
		a := newAccount(e.Name, s.folder(e))
		if err := os.MkdirAll(a.Dir, 0o755); err != nil {
			return nil, err
		}
		// For its name. One that cannot be read is reported when it is used.
		_, _ = a.Store.Load()
		s.list = append(s.list, a)
	}
	return s, nil
}

func (s saved) check() error {
	if len(s.Accounts) == 0 {
		return errors.New("there is no account")
	}
	seen, roots := map[string]bool{}, 0
	for _, e := range s.Accounts {
		if e.Root {
			roots++
		}
		if !validName.MatchString(e.Name) && (e.Name != "" || !e.Root) {
			return fmt.Errorf("account name %q: only letters, digits, - and _", e.Name)
		}
		if seen[strings.ToLower(e.Name)] {
			return fmt.Errorf("account %q is listed twice", e.Name)
		}
		seen[strings.ToLower(e.Name)] = true
	}
	if roots > 1 {
		return errors.New("two accounts have their files at the root")
	}
	return nil
}

// List is a copy: accounts come and go while the service runs.
func (s *Set) List() []*Account {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.list)
}

func (s *Set) Named(name string) (*Account, bool) {
	return s.Find(func(a *Account) bool { return a.Name == name })
}

func (s *Set) Find(is func(*Account) bool) (*Account, bool) {
	list := s.List()
	at := slices.IndexFunc(list, is)
	if at < 0 {
		return nil, false
	}
	return list[at], true
}

func (s *Set) Several() bool { return len(s.List()) > 1 }

// Label is what people read: the profile's name once known. A single unnamed account needs none.
func (s *Set) Label(a *Account) string {
	if a.Name == "" && !s.Several() {
		return ""
	}
	if sess := a.Store.Current(); sess != nil && sess.Nickname != "" {
		return sess.Nickname
	}
	return cmp.Or(a.Name, unnamed)
}

// Pick takes an empty name only when there is a single account to mean. The profile's name also works,
// because the bot makes up the others.
func (s *Set) Pick(name string) (*Account, error) {
	list := s.List()
	if name == "" && len(list) == 1 {
		return list[0], nil
	}
	var names []string
	var labelled []*Account
	for _, a := range list {
		if name != "" && strings.EqualFold(a.Name, name) {
			return a, nil
		}
		label := s.Label(a)
		if name != "" && strings.EqualFold(label, name) {
			labelled = append(labelled, a)
		}
		if a.Name != "" && a.Name != label {
			label = a.Name + " (" + label + ")"
		}
		names = append(names, label)
	}
	switch {
	case len(labelled) == 1:
		return labelled[0], nil
	case name == "":
		return nil, fmt.Errorf("say which account with --account: %s", strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("no account %q, there is: %s", name, strings.Join(names, ", "))
}
