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

// watchers reads the inbox of each account there is.
type watchers struct {
	cfg       config.Config
	bot       *botState
	pushEvery time.Duration

	mu     sync.Mutex
	byName map[string]*inbox.Watcher
}

func newWatchers(cfg config.Config, b *botState) *watchers {
	return &watchers{cfg: cfg, bot: b, pushEvery: inboxPushEvery, byName: map[string]*inbox.Watcher{}}
}

func (w *watchers) build(a *account.Account) *inbox.Watcher {
	b := w.bot
	return &inbox.Watcher{
		Dir:     a.Dir,
		Every:   w.cfg.InboxEvery,
		MaxWait: w.cfg.RetryEvery,
		Open:    func(ctx context.Context) (inbox.Reader, error) { return b.shop(ctx, a) },
		Tell:    func(ctx context.Context, notice inbox.Notice) (int, error) { return b.tell(ctx, a, notice) },
		Warn: func(ctx context.Context, t inbox.Trouble, chat *wallapop.Conversation) error {
			return b.warn(ctx, a, t, chat)
		},
		Settings: a.Settings,
		Log:      b.log.With("account", a.Name),
	}
}

// start watches an account until the context ends or the account is removed.
func (w *watchers) start(ctx context.Context, a *account.Account) {
	watcher := w.build(a)
	w.bot.work("inbox "+a.Name, a, func() {
		w.set(a.Name, watcher)
		defer w.set(a.Name, nil)
		ctx, cancel := a.Within(ctx)
		defer cancel()
		watcher.Run(ctx)
	})
}

func (w *watchers) set(name string, watcher *inbox.Watcher) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if watcher == nil {
		delete(w.byName, name)
		return
	}
	w.byName[name] = watcher
}

func (w *watchers) watcher(name string) (*inbox.Watcher, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	watcher, ok := w.byName[name]
	return watcher, ok
}

// push sends the metrics until the context ends.
func (w *watchers) push(ctx context.Context, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.pushEvery):
		}
		if err := metrics.New(w.cfg.Pushgateway, "wallapop-inbox").Push(ctx, w.gauges()); err != nil {
			log.Error("could not push the inbox metrics", "err", err)
		}
	}
}

func (w *watchers) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, watcher := range w.byName {
		watcher.Wake()
	}
}

func (w *watchers) status(account string) (inbox.Status, bool) {
	watcher, ok := w.watcher(account)
	if !ok {
		return inbox.Status{}, false
	}
	return watcher.Status(), true
}

func (w *watchers) gauges() []metrics.Gauge {
	var gauges []metrics.Gauge
	for _, s := range seriesOf(w.bot.accounts) {
		status, ok := w.status(s.account.Name)
		if !ok {
			continue
		}
		// 0 until the first read.
		read := 0.0
		if !status.LastRead.IsZero() {
			read = float64(status.LastRead.Unix())
		}
		gauges = append(gauges,
			metrics.Gauge{Name: "wallapop_inbox_last_read_timestamp", Help: "Unix time the inbox was last read", Account: s.name, Value: read},
			metrics.Gauge{Name: "wallapop_inbox_failures", Help: "Rounds failed in a row", Account: s.name, Value: float64(status.Failures)},
		)
	}
	return gauges
}
