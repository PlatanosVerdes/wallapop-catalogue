// Package server answers /healthz: a dead session needs a human, a failed pass does not.
package server

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
)

type Health struct {
	Version    string
	Accounts   *account.Set
	WarnBefore time.Duration
	NextRun    func(account string) time.Time
	// Inbox is nil when the conversations are not watched.
	Inbox      func(account string) (inbox.Status, bool)
	BotMissing bool
	// BotFailing is since when Telegram cannot be read, zero while it can. Nil without a bot.
	BotFailing func() time.Time
}

type payload struct {
	// Status is the worst of the accounts.
	Status     string    `json:"status"`
	Version    string    `json:"version"`
	BotMissing bool      `json:"bot_missing,omitempty"`
	BotFailing time.Time `json:"bot_failing_since,omitzero"`
	Accounts   []state   `json:"accounts"`
}

type state struct {
	Account string `json:"account,omitempty"`
	Status  string `json:"status"`
	Session string `json:"session"`
	// The access token lasts minutes; what matters is how long the session can mint them.
	RenewableDays *float64           `json:"renewable_days_left,omitempty"`
	NextRun       string             `json:"next_run,omitempty"`
	LastRun       *reactivate.Result `json:"last_run,omitempty"`
	Inbox         *inbox.Status      `json:"inbox,omitempty"`
}

// inboxWarnAfter lets a passing failure go by without a word.
const (
	inboxWarnAfter = 3
	botWarnAfter   = 3 * time.Minute
)

func (h *Health) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		// Always 200: the blackbox probe reads anything else as down. The session alert
		// comes from wallapop_last_run_status.
		body := payload{Status: "ok", Version: h.Version, BotMissing: h.BotMissing}
		for _, a := range h.Accounts.List() {
			st := h.check(a)
			if st.Status == "down" || body.Status == "ok" {
				body.Status = st.Status
			}
			body.Accounts = append(body.Accounts, st)
		}
		if h.BotFailing != nil {
			body.BotFailing = h.BotFailing()
		}
		failing := !body.BotFailing.IsZero() && time.Since(body.BotFailing) >= botWarnAfter
		if body.Status == "ok" && (body.BotMissing || failing) {
			body.Status = "warn"
		}

		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(body)
	})
	return mux
}

func (h *Health) check(a *account.Account) state {
	st := state{Account: h.Accounts.Label(a), Status: "ok", Session: "ok"}
	down := func(why string) {
		st.Session = why
		st.Status = "down"
	}

	sess, err := a.Store.Load()
	switch {
	case err != nil:
		down(err.Error())
	case sess.CookieValue == "":
		down("no session cookie stored")
	default:
		if left, ok := sess.Renewable(); ok {
			days := left.Hours() / 24
			st.RenewableDays = &days
			switch {
			case left <= 0:
				down("the session cookie has expired")
			case left <= h.WarnBefore:
				st.Session = "expiring"
				st.Status = "warn"
			}
		}
	}

	if res, ok := reactivate.LoadResult(a.Dir); ok {
		st.LastRun = &res
		switch {
		case res.NeedsHuman && st.Status == "ok":
			// Only when the session looks fine, so its own reason is not buried.
			down("the last pass needs a human: " + res.Error)
		case res.NeedsHuman:
			st.Status = "down"
		case res.Error != "" && st.Status == "ok":
			st.Status = "warn"
		}
	}
	if h.Inbox != nil {
		if status, ok := h.Inbox(a.Name); ok {
			st.Inbox = &status
			switch {
			case status.Rejected && st.Status != "down":
				down("the session was rejected while reading the inbox")
			case status.Failures >= inboxWarnAfter && st.Status == "ok":
				st.Status = "warn"
			}
		}
	}
	if h.NextRun != nil {
		if next := h.NextRun(a.Name); !next.IsZero() {
			st.NextRun = next.Format(time.RFC3339)
		}
	}
	return st
}
