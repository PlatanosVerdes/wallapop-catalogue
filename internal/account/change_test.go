package account

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
)

func sessionOf(user string) *session.Session {
	sess := session.New(user + ".b.c.d.e")
	sess.UserID = user
	return sess
}

func reopened(t *testing.T, dir string, names ...string) *Set {
	t.Helper()
	s, err := Open(dir, names)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func namesOf(s *Set) []string {
	var names []string
	for _, a := range s.List() {
		names = append(names, a.Name)
	}
	return names
}

func exists(parts ...string) bool {
	_, err := os.Stat(filepath.Join(parts...))
	return err == nil
}

// used gives an account every file it can have.
func used(t *testing.T, a *Account, user string) {
	t.Helper()
	stored(t, a, user)
	for _, name := range keptFiles {
		if err := os.WriteFile(filepath.Join(a.Dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnAddedAccountOutlivesTheSettings(t *testing.T) {
	t.Parallel()
	for name, env := range map[string][]string{"named": {"north", "south"}, "unnamed": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := reopened(t, dir, env...)
			if exists(dir, "accounts.json") {
				t.Error("it was written before any change")
			}
			before := namesOf(s)
			a, err := s.Add(sessionOf("9"))
			if err != nil {
				t.Fatal(err)
			}
			if a.Dir != filepath.Join(dir, a.Name) || !strings.HasPrefix(a.Name, "acc-") {
				t.Errorf("it is %s in %s", a.Name, a.Dir)
			}
			again := reopened(t, dir, "other")
			if got := namesOf(again); !slices.Equal(got, append(before, a.Name)) {
				t.Errorf("there are %q", got)
			}
			list := again.List()
			if sess, err := list[len(list)-1].Store.Load(); err != nil || sess.UserID != "9" || list[0].Dir != dir {
				t.Errorf("the session is %+v, %v, and the first is in %s", sess, err, list[0].Dir)
			}
			if _, err := s.Add(sessionOf("9")); !errors.Is(err, ErrTaken) || len(s.List()) != len(list) {
				t.Errorf("the same user again gives %v", err)
			}
		})
	}
}

func TestAddLeavesNothingWhenTheDiskFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := reopened(t, dir, "north")
	if err := os.Mkdir(s.path()+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.path()+".tmp", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(sessionOf("9")); err == nil {
		t.Fatal("it was added")
	}
	if added, _ := filepath.Glob(filepath.Join(dir, "acc-*")); len(added) > 0 || len(s.List()) != 1 {
		t.Errorf("left %v and %q", added, namesOf(s))
	}
}

func TestRemovingTheFirstTouchesNoOther(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := reopened(t, dir, "north", "south")
	north, south := s.List()[0], s.List()[1]
	used(t, north, "1")
	used(t, south, "2")
	for _, name := range []string{"chat.json", "panel.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if done, err := s.Remove(t.Context(), north); !done || err != nil {
		t.Fatal(done, err)
	}
	if exists(dir, "session.json") || exists(dir, removedFolder, "north", "session.json") {
		t.Error("the session is still there")
	}
	for _, name := range keptFiles {
		if exists(dir, name) || !exists(dir, removedFolder, "north", name) || !exists(south.Dir, name) {
			t.Errorf("%s is not where it should", name)
		}
	}
	if !exists(dir, "chat.json") || !exists(dir, "panel.json") || !exists(south.Dir, "session.json") {
		t.Error("it took what was not its own")
	}
	if got := namesOf(reopened(t, dir, "north", "south")); !slices.Equal(got, []string{"south"}) || !s.Removed("north") || s.Removed("west") {
		t.Errorf("there are %q", got)
	}
	if done, err := s.Remove(t.Context(), south); done || !errors.Is(err, ErrLast) {
		t.Errorf("the last one gives %t, %v", done, err)
	}
	if done, err := s.Remove(t.Context(), north); done || !errors.Is(err, ErrNotThere) {
		t.Errorf("a removed one gives %t, %v", done, err)
	}
}

func TestOneOfTwoRemovedAtOnceStays(t *testing.T) {
	t.Parallel()
	s := reopened(t, t.TempDir(), "north", "south")
	var wg sync.WaitGroup
	for _, a := range s.List() {
		wg.Go(func() { _, _ = s.Remove(t.Context(), a) })
	}
	wg.Wait()
	if got := namesOf(s); len(got) != 1 {
		t.Errorf("left %q", got)
	}
}

func TestRemovalWaitsForWhatIsUnderWay(t *testing.T) {
	t.Parallel()
	s := reopened(t, t.TempDir(), "north", "south")
	a := s.List()[1]
	release, _ := a.Use()
	within, cancel := a.Within(t.Context())
	defer cancel()
	ended := make(chan bool, 1)
	go func() { done, _ := s.Remove(t.Context(), a); ended <- done }()
	<-within.Done()
	if _, ok := a.Use(); ok {
		t.Error("something new started")
	}
	more, ok := a.Extend()
	if !ok {
		t.Fatal("what goes on from it was refused")
	}
	release()
	select {
	case <-ended:
		t.Fatal("it did not wait")
	case <-time.After(20 * time.Millisecond):
	}
	more()
	if !<-ended {
		t.Error("it was not removed")
	}
	if _, ok := a.Extend(); ok {
		t.Error("it can still be used")
	}
}

func TestARemovalCutShortChangesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := reopened(t, dir, "north", "south")
	a := s.List()[1]
	release, _ := a.Use()
	stopping, cancel := context.WithCancel(t.Context())
	cancel()
	if done, err := s.Remove(stopping, a); done || err == nil {
		t.Fatal(done, err)
	}
	release()
	again, ok := a.Use()
	if !ok || len(s.List()) != 2 || exists(dir, "accounts.json") {
		t.Fatal("it is no longer as it was")
	}
	again()
	if done, err := s.Remove(t.Context(), a); !done || err != nil {
		t.Error(done, err)
	}
}

func TestARestartEndsAChangeCutShort(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := reopened(t, dir, "north", "south")
	used(t, s.List()[0], "1")
	used(t, s.List()[1], "2")
	for _, folder := range []string{"acc-half", ".import-1", "south/.import-2"} {
		if err := session.NewStore(filepath.Join(dir, folder)).Save(sessionOf("3")); err != nil {
			t.Fatal(err)
		}
	}
	state := `{"accounts":[{"name":"south"}],"adding":"acc-half","removed":[{"name":"north","root":true}]}`
	if err := os.WriteFile(s.path(), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s = reopened(t, dir, "north", "south")
		if err := s.Tidy(); err != nil {
			t.Fatal(err)
		}
	}
	for _, gone := range []string{"acc-half", ".import-1", "south/.import-2", "session.json", settings.File} {
		if exists(dir, gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	if !exists(dir, "south", "session.json") || !exists(dir, removedFolder, "north", settings.File) || !slices.Equal(namesOf(s), []string{"south"}) {
		t.Errorf("left %q", namesOf(s))
	}
}

func TestABadListOfAccountsStopsTheStart(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]string{
		"damaged":            `{`,
		"null":               `null`,
		"empty":              `{"accounts":[]}`,
		"a folder elsewhere": `{"accounts":[{"name":"../b"}]}`,
		"unnamed folder":     `{"accounts":[{"name":""}]}`,
		"twice":              `{"accounts":[{"name":"a"},{"name":"A"}]}`,
		"two at the root":    `{"accounts":[{"name":"a","root":true},{"name":"b","root":true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(state), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(dir, []string{"north"}); err == nil {
				t.Error("it was accepted")
			}
		})
	}
}

func TestLabelsAndPickingByProfile(t *testing.T) {
	t.Parallel()
	s := reopened(t, t.TempDir())
	first := s.List()[0]
	if got := s.Label(first); got != "" {
		t.Errorf("the only one is called %q", got)
	}
	fresh := sessionOf("9")
	fresh.Nickname = "N O."
	added, err := s.Add(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if s.Label(first) != unnamed || s.Label(added) != "N O." {
		t.Errorf("they are called %q and %q", s.Label(first), s.Label(added))
	}
	if again := reopened(t, s.dir); again.Label(again.List()[1]) != "N O." {
		t.Error("the name is lost after a restart")
	}
	for name, want := range map[string]*Account{"principal": first, "n o.": added, added.Name: added} {
		if got, err := s.Pick(name); got != want || err != nil {
			t.Errorf("%s picked %v, %v", name, got, err)
		}
	}
}

func TestADeletedSessionDoesNotComeBack(t *testing.T) {
	t.Parallel()
	s := reopened(t, t.TempDir(), "north", "south")
	a := s.List()[1]
	stored(t, a, "2")
	minting, release := make(chan struct{}), make(chan struct{})
	renewed := make(chan error, 1)
	go func() {
		renewed <- a.Store.Renew(t.Context(), "", func(context.Context, string, string) (session.Renewal, error) {
			close(minting)
			<-release
			return session.Renewal{Access: "new"}, nil
		})
	}()
	<-minting
	removed := make(chan bool, 1)
	go func() { done, _ := s.Remove(t.Context(), a); removed <- done }()
	select {
	case <-removed:
		t.Error("it did not wait for the renewal")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-renewed; err != nil || !<-removed {
		t.Error("they did not both end", err)
	}
	if err := a.Store.SetNickname("x"); !errors.Is(err, session.ErrMissing) || exists(a.Dir, "session.json") {
		t.Errorf("the session came back: %v", err)
	}
}
