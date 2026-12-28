package config

import (
	"testing"
	"time"
)

// A field declared but not filled in Load reads as zero, and a zero wait spins.
func TestDefaultsAreUsable(t *testing.T) {
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct {
		name  string
		value time.Duration
	}{
		{"Interval", cfg.Interval},
		{"RetryEvery", cfg.RetryEvery},
		{"MinPause", cfg.MinPause},
		{"MaxPause", cfg.MaxPause},
		{"WarnBefore", cfg.WarnBefore},
		{"InboxEvery", cfg.InboxEvery},
	} {
		if d.value <= 0 {
			t.Errorf("%s defaulted to %s", d.name, d.value)
		}
	}
	if !cfg.Inbox || cfg.InboxEvery != 2*time.Minute {
		t.Errorf("by default Inbox is %v every %s", cfg.Inbox, cfg.InboxEvery)
	}
	if cfg.RetryEvery >= cfg.Interval {
		t.Errorf("RetryEvery (%s) should be shorter than Interval (%s)", cfg.RetryEvery, cfg.Interval)
	}
}

func TestSpinningWaitsAreRefused(t *testing.T) {
	for _, key := range []string{"WALLA_RETRY_EVERY", "WALLA_INTERVAL", "WALLA_INBOX_EVERY"} {
		t.Setenv(key, "0s")
		if _, err := Load(); err == nil {
			t.Errorf("%s=0s was accepted", key)
		}
	}
}

func TestAnUnknownSignSchemeIsRefused(t *testing.T) {
	t.Setenv("WALLA_SIGN_SCHEME", "nope")
	if _, err := Load(); err == nil {
		t.Fatal("an unknown scheme was accepted")
	}
}

func TestTheInboxSwitch(t *testing.T) {
	for value, want := range map[string]bool{"on": true, "off": false} {
		t.Setenv("WALLA_INBOX", value)
		if cfg, err := Load(); err != nil || cfg.Inbox != want {
			t.Errorf("%s: Inbox is %v, %v", value, cfg.Inbox, err)
		}
	}
	t.Setenv("WALLA_INBOX", "false")
	if _, err := Load(); err == nil {
		t.Error("a value that is neither on nor off was accepted")
	}
}
