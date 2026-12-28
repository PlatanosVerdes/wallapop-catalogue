// Package reactivate reactivates the expired listings of the catalogue.
package reactivate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/letgo"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

type Options struct {
	DryRun    bool
	MinPause  time.Duration
	MaxPause  time.Duration
	MaxPerRun int
	// LetGo is what the owner lets expire, nil for nothing.
	LetGo *letgo.List
	// Settings is what the owner turned off, nil for nothing.
	Settings *settings.Store
	// ByHand renews even with the renewals off, because the owner asked for it now.
	ByHand bool
}

type Failure struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Error string `json:"error"`
}

type Result struct {
	Account   string        `json:"account,omitempty"`
	StartedAt time.Time     `json:"started_at"`
	Duration  time.Duration `json:"duration"`
	DryRun    bool          `json:"dry_run,omitempty"`
	Catalogue int           `json:"catalogue"`
	Expired   int           `json:"expired"`
	Reserved  int           `json:"reserved,omitempty"`
	Inactive  int           `json:"inactive,omitempty"`
	// LetGo counts the expired listings left alone because the owner asked. They are not in Expired.
	LetGo int `json:"let_go,omitempty"`
	// Held means it stopped renewing because the list of those to let expire was lost.
	Held bool `json:"held,omitempty"`
	// SettingsLost means it stopped renewing because the settings cannot be read.
	SettingsLost bool      `json:"settings_lost,omitempty"`
	Skipped      int       `json:"skipped,omitempty"`
	Reactivated  []string  `json:"reactivated,omitempty"`
	Failures     []Failure `json:"failures,omitempty"`
	Error        string    `json:"error,omitempty"`
	// NeedsHuman: the session is gone, and retrying cannot fix it.
	NeedsHuman bool `json:"needs_human,omitempty"`
}

func (r Result) OK() bool { return r.Error == "" && len(r.Failures) == 0 }

func (r Result) Summary() string {
	who := "wallapop"
	if r.Account != "" {
		who += " " + r.Account
	}
	if r.Error != "" {
		return who + ": la pasada ha fallado: " + r.Error
	}
	if r.Held && len(r.Reactivated) == 0 {
		return who + ": no se ha renovado nada, se ha perdido la lista de los que se dejan caducar"
	}
	if r.SettingsLost && len(r.Reactivated) == 0 {
		return who + ": no se ha renovado nada, no se pueden leer los ajustes"
	}
	if r.Expired == 0 {
		return fmt.Sprintf("%s: %d anuncios, ninguno caducado", who, r.Catalogue)
	}
	verb := "reactivados"
	if r.DryRun {
		verb = "se reactivarian (dry run)"
	}
	msg := fmt.Sprintf("%s: %d de %d %s", who, len(r.Reactivated), r.Expired, verb)
	if len(r.Failures) > 0 {
		msg += fmt.Sprintf(", %d fallidos", len(r.Failures))
		for _, f := range r.Failures {
			msg += fmt.Sprintf("\n- %s: %s", f.Title, f.Error)
		}
	}
	return msg
}

// mayRenew notes why nothing can be renewed. The owner may change it during the pauses.
func (r *Result) mayRenew(opt Options, letGo letgo.State, log *slog.Logger) bool {
	if r.Held = letGo.Held; r.Held {
		log.Error("the list of what to let expire was lost, so nothing is renewed")
		return false
	}
	chosen, err := opt.Settings.Load()
	if r.SettingsLost = err != nil; r.SettingsLost {
		log.Warn("could not read the settings, so nothing is renewed", "err", err)
		return false
	}
	if opt.ByHand || chosen.On(settings.Renewals) {
		return true
	}
	log.Info("the renewals are off")
	tried := len(r.Reactivated) + len(r.Failures)
	r.LetGo += r.Expired - tried
	r.Expired, r.Skipped = tried, 0
	return false
}

func Run(ctx context.Context, client *wallapop.Client, opt Options, log *slog.Logger) Result {
	res := Result{StartedAt: time.Now(), DryRun: opt.DryRun}
	defer func() { res.Duration = time.Since(res.StartedAt).Round(time.Second) }()

	items, err := client.MyItems(ctx)
	if err != nil {
		res.Error = err.Error()
		res.NeedsHuman = errors.Is(err, wallapop.ErrUnauthorized)
		return res
	}
	res.Catalogue = len(items)

	letGo := opt.LetGo.State()
	var pending []wallapop.Item
	for _, item := range items {
		if item.Inactive() {
			res.Inactive++
			continue
		}
		switch {
		case item.NeedsReactivation() && letGo.IDs[item.ID]:
			res.LetGo++
		case item.NeedsReactivation():
			pending = append(pending, item)
		}
		if item.IsReserved() {
			res.Reserved++
		}
	}
	res.Expired = len(pending)
	if !res.mayRenew(opt, letGo, log) {
		return res
	}
	if len(pending) == 0 {
		log.Info("nothing to reactivate", "catalogue", res.Catalogue)
		return res
	}

	// Oldest first: they have been off the market longest.
	sort.Slice(pending, func(i, j int) bool { return pending[i].ModifiedDate < pending[j].ModifiedDate })
	if opt.MaxPerRun > 0 && len(pending) > opt.MaxPerRun {
		res.Skipped = len(pending) - opt.MaxPerRun
		pending = pending[:opt.MaxPerRun]
	}

	for i, item := range pending {
		if i > 0 && !opt.DryRun {
			if err := pause(ctx, opt.MinPause, opt.MaxPause); err != nil {
				res.Error = err.Error()
				return res
			}
		}

		// The owner may have asked during the pauses.
		now := opt.LetGo.State()
		if !res.mayRenew(opt, now, log) {
			return res
		}
		if now.IDs[item.ID] {
			res.LetGo++
			res.Expired--
			continue
		}

		if opt.DryRun {
			log.Info("would reactivate", "id", item.ID, "title", item.Title)
			res.Reactivated = append(res.Reactivated, item.Title)
			continue
		}

		if err := client.Reactivate(ctx, item.ID); err != nil {
			log.Error("reactivate failed", "id", item.ID, "title", item.Title, "err", err)
			res.Failures = append(res.Failures, Failure{ID: item.ID, Title: item.Title, Error: err.Error()})
			// Either refusal would meet every remaining item too, so stop here.
			if errors.Is(err, wallapop.ErrUnauthorized) || errors.Is(err, wallapop.ErrForbidden) {
				res.Error = err.Error()
				res.NeedsHuman = errors.Is(err, wallapop.ErrUnauthorized)
				return res
			}
			continue
		}
		log.Info("reactivated", "id", item.ID, "title", item.Title)
		res.Reactivated = append(res.Reactivated, item.Title)
	}
	return res
}

// Calls back to back are the pattern that reads as a bot.
func pause(ctx context.Context, min, max time.Duration) error {
	wait := min
	if max > min {
		wait += rand.N(max - min)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

// ResultFile is where the last pass is, in the folder of the account.
const ResultFile = "last_run.json"

func SaveResult(dir string, res Result) error {
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ResultFile), raw, 0o644)
}

func LoadResult(dir string) (Result, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, ResultFile))
	if err != nil {
		return Result{}, false
	}
	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return Result{}, false
	}
	return res, true
}
