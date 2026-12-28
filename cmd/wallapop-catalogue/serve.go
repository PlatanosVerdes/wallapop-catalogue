package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/server"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
)

func cmdServe(cfg config.Config, accounts []*account.Account, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	fs.IntVar(&cfg.Port, "port", cfg.Port, "port for /healthz")
	fs.DurationVar(&cfg.Interval, "interval", cfg.Interval, "time between reactivation passes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serve(ctx, cfg, accounts, log)
}

// serve runs until the context ends, and then lets what is half done finish.
func serve(ctx context.Context, cfg config.Config, accounts []*account.Account, log *slog.Logger) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	passes := newPassLoops(cfg, accounts, log)
	health := &server.Health{
		Version:    buildVersion,
		Accounts:   accounts,
		WarnBefore: cfg.WarnBefore,
		NextRun:    passes.nextRun,
	}
	listener := &commands.Listener{Bot: telegram.New(cfg.TelegramToken, cfg.TelegramChat), Log: log}
	listener.Bot.APIURL = cfg.TelegramURL
	var b *botState
	var inboxes *watchers
	if listener.Bot.Enabled() {
		book, err := inbox.OpenBook(cfg.DataDir)
		if err != nil {
			log.Error("the memory of the chat was lost, starting anew", "err", err)
		}
		b = newBotState(cfg, accounts, listener, book, passes.nextRun)
		b.passSoon = passes.soon
		health.BotFailing = listener.FailingSince
		if cfg.Inbox {
			inboxes = newWatchers(cfg, b)
			b.wake = inboxes.wake
			health.Inbox = inboxes.status
		}
	} else {
		health.BotMissing = true
		log.Error("no Telegram token or chat, so there is no bot and nobody is told anything")
	}

	srv := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Port),
		Handler:           health.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Info("listening", "addr", srv.Addr, "version", buildVersion)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server stopped", "err", err)
			stop()
		}
	}()

	var wg sync.WaitGroup
	passes.run(ctx, &wg)
	if b != nil {
		// Before listening, so a reply of now is not taken for one cut short.
		b.settleUnfinished()
		wg.Go(func() { b.keepTelling(ctx) })
		if inboxes != nil {
			inboxes.run(ctx, &wg, cfg, log)
		}
		wg.Go(func() { listener.Serve(ctx) })
	}

	<-ctx.Done()
	waitFor(func() { wg.Wait(); listener.Lanes.Wait() }, stopLimit)
	shutdown, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// stopLimit has to stay under the stop_grace_period in compose, or docker kills what is half done.
const stopLimit = 35 * time.Second

// waitFor lets what is half done finish, up to a limit.
func waitFor(finish func(), limit time.Duration) {
	done := make(chan struct{})
	go func() { finish(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// passLoops runs the daily pass of each account. Each waits on its own, so a dead session does not make
// the others retry.
type passLoops struct {
	cfg      config.Config
	accounts []*account.Account
	log      *slog.Logger
	early    []chan struct{}

	mu   sync.Mutex
	next map[string]time.Time
}

func newPassLoops(cfg config.Config, accounts []*account.Account, log *slog.Logger) *passLoops {
	p := &passLoops{cfg: cfg, accounts: accounts, log: log, next: map[string]time.Time{}}
	for range accounts {
		p.early = append(p.early, make(chan struct{}, 1))
	}
	return p
}

func (p *passLoops) run(ctx context.Context, wg *sync.WaitGroup) {
	for n := range p.accounts {
		wg.Go(func() { p.loop(ctx, n) })
	}
}

func (p *passLoops) loop(ctx context.Context, n int) {
	a := p.accounts[n]
	for {
		res, ran := scheduledPass(ctx, p.cfg, p.accounts, a, p.log)
		if !ran {
			return
		}
		// Retry soon, so a session imported by hand works in minutes, not tomorrow.
		wait := p.cfg.Interval
		if !res.OK() {
			wait = p.cfg.RetryEvery
		}
		at := time.Now().Add(wait)
		p.mu.Lock()
		p.next[a.Name] = at
		p.mu.Unlock()
		p.log.Info("next pass", "account", a.Name, "at", at.Format(time.RFC3339), "after_failure", !res.OK())
		select {
		case <-ctx.Done():
			return
		case <-p.early[n]:
		case <-time.After(wait):
		}
	}
}

func (p *passLoops) nextRun(account string) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.next[account]
}

// soon brings an account's pass forward.
func (p *passLoops) soon(n int) {
	select {
	case p.early[n] <- struct{}{}:
	default:
	}
}

// Two passes at once would reactivate the same listing twice.
var passing sync.Mutex

// scheduledPass answers false when the service stopped while waiting for another pass.
func scheduledPass(ctx context.Context, cfg config.Config, accounts []*account.Account, a *account.Account, log *slog.Logger) (reactivate.Result, bool) {
	passing.Lock()
	defer passing.Unlock()
	if ctx.Err() != nil {
		return reactivate.Result{}, false
	}
	return onePass(ctx, cfg, accounts, a, log, false), true
}
