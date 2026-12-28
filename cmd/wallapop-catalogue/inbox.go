package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/metrics"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// inboxPushEvery is slower than the reads: an alert does not need every minute.
const inboxPushEvery = 5 * time.Minute

type watchers struct {
	accounts  []*account.Account
	list      []*inbox.Watcher
	pushEvery time.Duration
}

func newWatchers(cfg config.Config, b *botState) *watchers {
	w := &watchers{accounts: b.accounts, pushEvery: inboxPushEvery}
	for n, a := range b.accounts {
		w.list = append(w.list, &inbox.Watcher{
			Dir:     a.Dir,
			Every:   cfg.InboxEvery,
			MaxWait: cfg.RetryEvery,
			Open:    func(ctx context.Context) (inbox.Reader, error) { return b.shop(ctx, n) },
			Tell:    func(ctx context.Context, notice inbox.Notice) (int, error) { return b.tell(ctx, n, notice) },
			Warn: func(ctx context.Context, t inbox.Trouble, chat *wallapop.Conversation) error {
				return b.warn(ctx, n, t, chat)
			},
			Settings: a.Settings,
			Log:      b.log.With("account", a.Name),
		})
	}
	return w
}

func (w *watchers) run(ctx context.Context, wg *sync.WaitGroup, cfg config.Config, log *slog.Logger) {
	for _, watcher := range w.list {
		wg.Go(func() { watcher.Run(ctx) })
	}
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.pushEvery):
			}
			if err := metrics.New(cfg.Pushgateway, "wallapop-inbox").Push(ctx, w.gauges()); err != nil {
				log.Error("could not push the inbox metrics", "err", err)
			}
		}
	})
}

func (w *watchers) wake() {
	for _, watcher := range w.list {
		watcher.Wake()
	}
}

func (w *watchers) status(account string) (inbox.Status, bool) {
	for n, a := range w.accounts {
		if a.Name == account {
			return w.list[n].Status(), true
		}
	}
	return inbox.Status{}, false
}

func (w *watchers) gauges() []metrics.Gauge {
	var gauges []metrics.Gauge
	for n, label := range seriesNames(w.accounts) {
		status := w.list[n].Status()
		// 0 until the first read.
		read := 0.0
		if !status.LastRead.IsZero() {
			read = float64(status.LastRead.Unix())
		}
		gauges = append(gauges,
			metrics.Gauge{Name: "wallapop_inbox_last_read_timestamp", Help: "Unix time the inbox was last read", Account: label, Value: read},
			metrics.Gauge{Name: "wallapop_inbox_failures", Help: "Rounds failed in a row", Account: label, Value: float64(status.Failures)},
		)
	}
	return gauges
}
