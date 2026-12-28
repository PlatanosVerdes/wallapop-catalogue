package account

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/letgo"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
)

var (
	ErrOtherUser = errors.New("that session belongs to another Wallapop user")
	// ErrTaken is the session of a user another account has.
	ErrTaken = fmt.Errorf("%w, who has an account here", ErrOtherUser)
	ErrLast  = errors.New("the last account cannot be removed")
	// ErrNotThere is an account removed, or being removed.
	ErrNotThere = errors.New("that account is no longer there")
)

const (
	trialPrefix   = ".import-"
	removedFolder = "removed"
	// removedUnnamed has a dot so that no account can be called the same.
	removedUnnamed = "no.name"
)

// keptFiles are what an account leaves behind. The session is deleted.
var keptFiles = []string{reactivate.ResultFile, inbox.MemoryFile, letgo.File, settings.File}

// Try renews a session in a folder of its own, which is gone afterwards.
func (s *Set) Try(ctx context.Context, sess *session.Session, renew func(context.Context, *session.Store) error) (*session.Session, error) {
	dir, err := os.MkdirTemp(s.dir, trialPrefix)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	trial := session.NewStore(dir)
	if err := trial.Save(sess); err != nil {
		return nil, err
	}
	if err := renew(ctx, trial); err != nil {
		return nil, fmt.Errorf("it cannot mint a token: %w", err)
	}
	return trial.Current(), nil
}

// Import replaces the session of an account only when the new one works and belongs to the same user.
func (s *Set) Import(ctx context.Context, target *Account, sess *session.Session, replace bool,
	renew func(context.Context, *session.Store) error) error {
	fresh, err := s.Try(ctx, sess, renew)
	if err == nil {
		err = s.Replace(target, fresh, replace)
	}
	if err != nil {
		return fmt.Errorf("not stored: %w", err)
	}
	return nil
}

// Replace stores a session already tried. Another user than the one stored has to be asked for.
func (s *Set) Replace(target *Account, fresh *session.Session, otherUser bool) error {
	s.changing.Lock()
	defer s.changing.Unlock()
	if err := s.Free(target, fresh); err != nil {
		return err
	}
	stored, err := target.Store.Load()
	if err == nil && !otherUser && stored.UserID != "" && stored.UserID != fresh.UserID {
		return fmt.Errorf("%w (%s, this account is %s); --replace accepts it", ErrOtherUser, fresh.UserID, stored.UserID)
	}
	return target.Store.Save(fresh)
}

// Free fails when an account other than the target, nil for a new one, has the user of the session.
func (s *Set) Free(target *Account, fresh *session.Session) error {
	for _, a := range s.List() {
		if a == target {
			continue
		}
		stored, err := a.Store.Load()
		if errors.Is(err, session.ErrMissing) {
			continue
		}
		if err != nil {
			return err
		}
		if stored.UserID != "" && stored.UserID == fresh.UserID {
			return fmt.Errorf("%w: %s", ErrTaken, s.Label(a))
		}
	}
	return nil
}

// save needs changing held.
func (s *Set) save(next saved) error {
	if err := atomicfile.SaveJSON(s.path(), next); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved = next
	return nil
}

// Add makes an account of a session already tried.
func (s *Set) Add(fresh *session.Session) (*Account, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	if err := s.Free(nil, fresh); err != nil {
		return nil, err
	}
	before := s.saved
	e := entry{Name: s.newName()}
	adding := before
	adding.Adding = e.Name
	if err := s.save(adding); err != nil {
		return nil, err
	}
	added := before
	added.Accounts = append(slices.Clone(before.Accounts), e)
	a := newAccount(e.Name, s.folder(e))
	err := a.Store.Save(fresh)
	if err == nil {
		err = s.save(added)
	}
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(a.Dir), s.save(before))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, a)
	return a, nil
}

func (s *Set) newName() string {
	for {
		name := "acc-" + strings.ToLower(rand.Text()[:8])
		if _, err := os.Lstat(filepath.Join(s.dir, name)); errors.Is(err, os.ErrNotExist) && !s.Removed(name) {
			return name
		}
	}
}

// Removed says whether that account was removed, and not just left out of the settings.
func (s *Set) Removed(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.ContainsFunc(s.saved.Removed, func(r removal) bool { return r.Name == name })
}

// Remove waits for what uses the account to end. With done true it is gone, and the error is about its
// files, which Tidy tries again.
func (s *Set) Remove(ctx context.Context, a *Account) (done bool, err error) {
	if err := s.startRemoval(a); err != nil {
		return false, err
	}
	select {
	case <-a.idle:
	case <-ctx.Done():
		a.reopen()
		return false, ctx.Err()
	}

	s.changing.Lock()
	defer s.changing.Unlock()
	next := s.saved
	at := slices.IndexFunc(next.Accounts, func(e entry) bool { return e.Name == a.Name })
	gone := next.Accounts[at]
	next.Accounts = slices.Delete(slices.Clone(next.Accounts), at, at+1)
	next.Removed = append(slices.Clone(next.Removed), removal{entry: gone})
	if err := s.save(next); err != nil {
		a.reopen()
		return false, err
	}
	s.mu.Lock()
	s.list = slices.DeleteFunc(slices.Clone(s.list), func(other *Account) bool { return other == a })
	s.mu.Unlock()
	return true, s.clear(len(next.Removed) - 1)
}

func (s *Set) startRemoval(a *Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	open := slices.DeleteFunc(slices.Clone(s.list), (*Account).isClosing)
	switch {
	case !slices.Contains(open, a):
		return ErrNotThere
	case len(open) == 1:
		return ErrLast
	}
	a.close()
	return nil
}

// clear takes the files of a removed account out of the way. It needs changing held.
func (s *Set) clear(at int) error {
	r := s.saved.Removed[at]
	dir := s.folder(r.entry)
	if err := session.NewStore(dir).Delete(); err != nil {
		return err
	}
	to := filepath.Join(s.dir, removedFolder, cmp.Or(r.Name, removedUnnamed))
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, name := range keptFiles {
		for _, name := range []string{name, name + atomicfile.Unreadable} {
			if err := os.Rename(filepath.Join(dir, name), filepath.Join(to, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if !r.Root {
		// It stays when it has something that is not ours.
		_ = os.Remove(dir)
	}
	next := s.saved
	next.Removed = slices.Clone(next.Removed)
	next.Removed[at].Cleared = true
	return s.save(next)
}

// Tidy ends what a stop left halfway. Only the service calls it: a trial of another process would go too.
func (s *Set) Tidy() error {
	s.changing.Lock()
	defer s.changing.Unlock()
	var errs []error
	for _, pattern := range []string{trialPrefix + "*", filepath.Join("*", trialPrefix+"*")} {
		trials, _ := filepath.Glob(filepath.Join(s.dir, pattern))
		for _, dir := range trials {
			errs = append(errs, os.RemoveAll(dir))
		}
	}
	if s.saved.Adding != "" {
		err := os.RemoveAll(filepath.Join(s.dir, s.saved.Adding))
		if err == nil {
			next := s.saved
			next.Adding = ""
			err = s.save(next)
		}
		errs = append(errs, err)
	}
	for at, r := range s.saved.Removed {
		if !r.Cleared {
			errs = append(errs, s.clear(at))
		}
	}
	return errors.Join(errs...)
}
