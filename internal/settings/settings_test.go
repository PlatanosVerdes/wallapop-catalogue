package settings

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func load(t *testing.T, s *Store) Settings {
	t.Helper()
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func set(t *testing.T, s *Store, which Switch, on bool) {
	t.Helper()
	if err := s.Set(which, on); err != nil {
		t.Fatal(err)
	}
}

func TestEverythingIsOnUntilChanged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := Open(dir)
	old := time.Now().Add(-time.Hour)
	for _, which := range []Switch{Messages, Offers, Renewals} {
		if got := load(t, s); !got.On(which) || got.Muted(which, old) {
			t.Errorf("%s starts off", which)
		}
	}
	set(t, s, Messages, true)
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); !os.IsNotExist(err) {
		t.Errorf("nothing changed, but it was saved: %v", err)
	}

	set(t, s, Messages, false)
	got := load(t, Open(dir))
	if got.On(Messages) || !got.On(Offers) || !got.Muted(Messages, time.Now().Add(time.Hour)) {
		t.Errorf("it has %+v", got)
	}

	set(t, s, Messages, true)
	got = load(t, Open(dir))
	if !got.On(Messages) || !got.Muted(Messages, old) || got.Muted(Messages, time.Now().Add(-wallapop.ClockSlack/2)) || got.Muted(Offers, old) {
		t.Errorf("it has %+v", got)
	}
	since := got[Messages].Since
	set(t, s, Messages, true)
	if again := load(t, s)[Messages].Since; !again.Equal(since) {
		t.Error("pressing it twice moved the start")
	}
}

func TestADamagedFileStaysDamagedUntilSaved(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{"cut": `{"messages":{"off":tr`, "empty": "", "another shape": `{"renewals":"off"}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got, err := Open(dir).Load(); err == nil || !got.On(Messages) || !got.On(Renewals) {
					t.Fatalf("read %+v, %v", got, err)
				}
			}
			set(t, Open(dir), Renewals, true)
			if got := load(t, Open(dir)); !got.On(Renewals) {
				t.Errorf("read %+v", got)
			}
		})
	}
}

func TestWithoutAStoreEverythingIsOn(t *testing.T) {
	t.Parallel()
	var s *Store
	if got := load(t, s); !got.On(Offers) {
		t.Errorf("read %+v", got)
	}
}

func TestHidingKeepsTheOtherSwitches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := Open(dir)
	set(t, s, Offers, false)
	set(t, s, Shown, false)
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if want := `{"offers":{"off":true},"shown":{"off":true}}`; err != nil || string(raw) != want {
		t.Errorf("it saved %s, %v", raw, err)
	}
	got := load(t, s)
	if !got.On(Messages) || got.On(Offers) || !got.On(Renewals) || got.Rings(Messages) || !got.Muted(Messages, time.Now().Add(time.Hour)) {
		t.Errorf("hidden it has %+v", got)
	}

	set(t, s, Shown, true)
	got = load(t, Open(dir))
	if !got.Rings(Messages) || got.Rings(Offers) || got.Muted(Messages, time.Now()) || !got.Muted(Messages, time.Now().Add(-time.Hour)) {
		t.Errorf("shown again it has %+v", got)
	}
}

func TestMarkRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, until := Open(dir), time.Now()
	if err := store.Set(Renewals, false); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{until, until.Add(-time.Hour)} {
		if err := store.MarkRead(at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Load()
	if err != nil || got.Unread(until) || !got.Unread(until.Add(time.Millisecond)) || got.On(Renewals) || !got.On(Messages) {
		t.Errorf("it has %+v, %v", got, err)
	}

	broken := []byte(`{"renewals":`)
	if err := os.WriteFile(filepath.Join(dir, File), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRead(until.Add(time.Hour)); err == nil {
		t.Error("a file that cannot be read was marked")
	}
	if left, _ := os.ReadFile(filepath.Join(dir, File)); string(left) != string(broken) {
		t.Errorf("and replaced with %s", left)
	}
}
