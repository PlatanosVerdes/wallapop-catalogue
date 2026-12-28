package letgo

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
)

func check(t *testing.T, l *List, want State) {
	t.Helper()
	got := l.State()
	if !maps.Equal(got.IDs, want.IDs) || got.Held != want.Held || got.Untold != want.Untold {
		t.Errorf("got %+v, want %+v", got, want)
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
	full := saved{}
	for i := range kept {
		full.IDs = append(full.IDs, fmt.Sprint(i))
	}
	if err := errors.Join(atomicfile.SaveJSON(l.path, full), l.Set("new", true)); err != nil {
		t.Fatal(err)
	}
	if got := Open(dir).State().IDs; len(got) != kept || got["0"] || !got["1"] || !got["new"] {
		t.Errorf("kept %d", len(got))
	}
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

func TestAStopWhileNotingTheLoss(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "let_expire.json"+atomicfile.Unreadable), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(t, Open(dir), State{Held: true, Untold: true})
	check(t, Open(dir), State{Held: true, Untold: true})
}

func TestItIsHeldUntilTold(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := atomicfile.SaveJSON(filepath.Join(dir, "let_expire.json"), saved{LostAt: time.Now().Add(-48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	l := Open(dir)
	check(t, l, State{Held: true, Untold: true})
	if err := l.Told(); err != nil {
		t.Fatal(err)
	}
	check(t, l, State{Held: true})
}

func TestADiskThatTakesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "let_expire.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Saving needs the temporary name, taken by a folder.
	if err := os.MkdirAll(filepath.Join(path+".tmp", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	l := Open(dir)
	check(t, l, State{Held: true, Untold: true})
	if l.Told() == nil {
		t.Fatal("it was saved")
	}
	check(t, l, State{Held: true})
	if l.Set("a", true) == nil {
		t.Error("a choice was taken without being saved")
	}
	check(t, l, State{Held: true})
	if err := os.RemoveAll(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := l.Set("a", true); err != nil {
		t.Fatal(err)
	}
	check(t, Open(dir), State{IDs: map[string]bool{"a": true}, Held: true})
}
