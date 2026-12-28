package letgo

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
)

func check(t *testing.T, l *List, want State) {
	t.Helper()
	got, err := l.State()
	if err != nil || !maps.Equal(got.IDs, want.IDs) || got.Held != want.Held || got.Untold != want.Untold {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestTheChoiceIsKept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := Open(dir)
	check(t, l, State{})
	for _, id := range []string{"a", "b", "b", "c"} {
		if err := l.Set(id, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Set("c", false); err != nil {
		t.Fatal(err)
	}
	both := State{IDs: map[string]bool{"a": true, "b": true}}
	check(t, Open(dir), both)
	if err := l.Forget(nil); err != nil {
		t.Fatal(err)
	}
	check(t, l, both)
	if err := l.Forget(map[string]bool{"b": true, "z": true}); err != nil {
		t.Fatal(err)
	}
	check(t, Open(dir), State{IDs: map[string]bool{"b": true}})
	check(t, nil, State{})
}

func TestALostListHoldsEverything(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "let_expire.json")
	if err := os.WriteFile(path, []byte(`{"ids":["a"`), 0o600); err != nil {
		t.Fatal(err)
	}
	l := Open(dir)
	check(t, l, State{Held: true, Untold: true})
	check(t, Open(dir), State{Held: true, Untold: true})
	if raw, err := os.ReadFile(path + atomicfile.Unreadable); err != nil || string(raw) != `{"ids":["a"` {
		t.Errorf("moved aside as %q, %v", raw, err)
	}
	if err := errors.Join(l.Told(), l.Set("b", true)); err != nil {
		t.Fatal(err)
	}
	check(t, l, State{IDs: map[string]bool{"b": true}, Held: true})

	if err := atomicfile.SaveJSON(path, saved{IDs: []string{"b"}, LostAt: time.Now().Add(-24 * time.Hour), Told: true}); err != nil {
		t.Fatal(err)
	}
	check(t, l, State{IDs: map[string]bool{"b": true}})
}

func TestALossThatCannotBeSavedIsFoundAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "let_expire.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Saving needs the temporary name, taken by a folder.
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+".tmp", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if state, err := Open(dir).State(); err == nil || !state.Held {
			t.Fatalf("got %+v, %v", state, err)
		}
	}
}
