package inbox

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// quietEar hears the quiet notices apart.
type quietEar struct {
	ear
	quiet ear
}

func (e *quietEar) tell(ctx context.Context, n Notice) (int, error) {
	if n.Quiet {
		return e.quiet.tell(ctx, n)
	}
	return e.ear.tell(ctx, n)
}

func muted(dir string, s *site) (*Watcher, *quietEar) {
	e := &quietEar{ear: ear{failAfter: -1}, quiet: ear{failAfter: -1}}
	w := watcher(dir, s, &e.ear)
	w.Tell, w.Settings = e.tell, settings.Open(dir)
	return w, e
}

func turn(t *testing.T, w *Watcher, which settings.Switch, on bool) {
	t.Helper()
	if err := w.Settings.Set(which, on); err != nil {
		t.Fatal(err)
	}
}

// later is a moment after any switch turned in the test.
func later(m wallapop.ChatMessage, minutes int) wallapop.ChatMessage {
	m.At = time.Now().Add(time.Duration(minutes) * time.Minute).Truncate(time.Millisecond)
	return m
}

func TestWhatCameWhileOffIsNeverTold(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		which   settings.Switch
		restart bool
	}{
		"same run":                {settings.Messages, false},
		"after a restart":         {settings.Messages, true},
		"hidden":                  {settings.Shown, false},
		"hidden, after a restart": {settings.Shown, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir := newSite(), t.TempDir()
			s.add("a", text("0", 0))
			w, e := muted(dir, s)
			again := func() {
				if tc.restart {
					w, e = muted(dir, s)
				}
			}
			round(t, w)
			turn(t, w, tc.which, false)
			s.add("a", text("1", 10))
			round(t, w)
			if w.memory.Done != at(10).UnixMilli() {
				t.Error("its position did not move on")
			}
			// This one arrives between the last round while off and turning them on.
			s.add("b", text("2", 20))
			again()
			turn(t, w, tc.which, true)
			round(t, w)
			e.expect(t)
			e.quiet.expect(t)

			s.add("a", later(text("3", 0), 1))
			again()
			round(t, w)
			e.expect(t, "a message 3")
		})
	}
}

func TestTurningOffDropsWhatWasPending(t *testing.T) {
	t.Parallel()
	for name, on := range map[string]bool{"left off": false, "off and on at once": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir := newSite(), t.TempDir()
			s.add("a", text("0", 0))
			w, e := muted(dir, s)
			round(t, w)
			s.add("a", text("1", 10), delivery("2", 11, "Ana ha hecho una oferta", "x"))
			e.failAfter = 0
			if w.Round(t.Context()) == nil {
				t.Fatal("Telegram was down")
			}
			turn(t, w, settings.Messages, false)
			if on {
				turn(t, w, settings.Messages, true)
			}
			e.failAfter = -1
			round(t, w)
			round(t, w)
			e.expect(t, "a offer 2")
		})
	}
}

func TestTurningOffInTheMiddleOfARound(t *testing.T) {
	t.Parallel()
	s := newSite()
	w, e := muted(t.TempDir(), s)
	round(t, w)
	s.add("a", text("1", 10))
	s.add("b", text("2", 11))
	tell := w.Tell
	w.Tell = func(ctx context.Context, n Notice) (int, error) {
		defer turn(t, w, settings.Messages, false)
		return tell(ctx, n)
	}
	round(t, w)
	e.expect(t, "a message 1")
	e.quiet.expect(t, "b message 2")
}

func TestEachSwitchLeavesTheOtherAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		off         settings.Switch
		heard, soft []string
	}{
		"messages off": {settings.Messages, []string{"a offer 2", "b sale 3", "c shipping 4"}, nil},
		"offers off":   {settings.Offers, []string{"a message 1", "b sale 3", "c shipping 4"}, []string{"a offer 2"}},
		"hidden":       {settings.Shown, []string{"b sale 3", "c shipping 4"}, []string{"a offer 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite()
			w, e := muted(t.TempDir(), s)
			round(t, w)
			turn(t, w, tc.off, false)
			s.add("a", text("1", 10), delivery("2", 11, "Ana ha hecho una oferta", "x"))
			s.add("b", delivery("3", 12, "¡Has hecho una venta!", ""))
			s.add("c", delivery("4", 13, "Ya puedes preparar el paquete", ""))
			round(t, w)
			e.expect(t, tc.heard...)
			e.quiet.expect(t, tc.soft...)
			round(t, w)
			e.expect(t)
			e.quiet.expect(t)
		})
	}
}

func TestAMessageFromBeforeGoesAsContext(t *testing.T) {
	t.Parallel()
	s := newSite()
	w, _ := muted(t.TempDir(), s)
	round(t, w)
	turn(t, w, settings.Messages, false)
	turn(t, w, settings.Messages, true)
	s.add("a", text("1", 10), later(text("2", 0), 1))
	var got Notice
	w.Tell = func(_ context.Context, n Notice) (int, error) { got = n; return len(n.Messages), nil }
	round(t, w)
	if len(got.Messages) != 1 || got.Messages[0].ID != "2" || len(got.Before) != 1 || got.Before[0].ID != "1" {
		t.Errorf("told %+v", got)
	}
}

func TestWhatMayBeMissingIsToldWhateverIsOff(t *testing.T) {
	t.Parallel()
	for name, off := range map[string][]settings.Switch{
		"both off": {settings.Messages, settings.Offers}, "only messages": {settings.Messages}, "hidden": {settings.Shown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir := newSite(), t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "inbox.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			w, e := muted(dir, s)
			for _, which := range off {
				turn(t, w, which, false)
			}
			round(t, w)
			s.unreadable = []wallapop.Unreadable{{ConversationID: "x"}}
			round(t, w)
			round(t, w)
			e.expectTroubles(t, "lost", "unreadable")

			s.err = wallapop.ErrUnauthorized
			_ = w.Round(t.Context())
			e.expectTroubles(t, "rejected")

			s.err = nil
			turn(t, w, settings.Offers, true)
			round(t, w)
			e.expectTroubles(t, "back")
		})
	}
}

func TestASaleThatMayBeMissingIsToldWithBothOff(t *testing.T) {
	t.Parallel()
	s, dir := newSite(), t.TempDir()
	s.add("a", text("0", 0))
	w, _ := muted(dir, s)
	round(t, w)
	turn(t, w, settings.Messages, false)
	turn(t, w, settings.Offers, false)
	if err := os.WriteFile(filepath.Join(dir, "inbox.json"), []byte(`{"primed"`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.add("b", delivery("3", 12, "¡Has hecho una venta!", ""))
	w, e := muted(dir, s)
	round(t, w)
	round(t, w)
	e.expectTroubles(t, "lost")
}

func TestDamagedSettingsTellEverythingAndAreLoggedOnce(t *testing.T) {
	t.Parallel()
	s, dir := newSite(), t.TempDir()
	w, e := muted(dir, s)
	var log bytes.Buffer
	w.Log = slog.New(slog.NewTextHandler(&log, nil))
	round(t, w)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.add("a", text("1", 10))
	round(t, w)
	round(t, w)
	e.expect(t, "a message 1")
	if got := strings.Count(log.String(), "could not read the settings"); got != 1 {
		t.Errorf("logged %d times:\n%s", got, log.String())
	}
}
