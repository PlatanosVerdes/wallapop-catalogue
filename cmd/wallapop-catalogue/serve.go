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

func cmdServe(cfg config.Config, accounts *account.Set, log *slog.Logger, args []string) error {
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
func serve(ctx context.Context, cfg config.Config, accounts *account.Set, log *slog.Logger) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	if err := accounts.Tidy(); err != nil {
		log.Error("could not end a change of accounts left halfway", "err", err)
	}
	listener := &commands.Listener{Bot: telegram.New(cfg.TelegramToken, cfg.TelegramChat), Log: log}
	listener.Bot.APIURL = cfg.TelegramURL
	passes := newPassLoops(cfg, accounts, &listener.Lanes, log)
	health := &server.Health{
		Version:    buildVersion,
		Accounts:   accounts,
		WarnBefore: cfg.WarnBefore,
		NextRun:    passes.nextRun,
	}
	start := func(a *account.Account) { passes.start(ctx, a) }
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
			start = func(a *account.Account) {
				passes.start(ctx, a)
				inboxes.start(ctx, a)
			}
			health.Inbox = inboxes.status
		}
		b.start = start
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
	if b != nil {
		// Before listening, so a reply of now is not taken for one cut short.
		b.settleUnfinished()
	}
	for _, a := range accounts.List() {
		start(a)
	}
	if b != nil {
		wg.Go(func() { b.keepTelling(ctx) })
		if inboxes != nil {
			wg.Go(func() { inboxes.push(ctx, log) })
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

// passLoop is the daily pass of one account.
type passLoop struct {
	early chan struct{}
	next  time.Time
}

// passLoops runs the daily pass of each account. Each waits on its own, so a dead session does not make
// the others retry.
type passLoops struct {
	cfg      config.Config
	accounts *account.Set
	lanes    *commands.Lanes
	log      *slog.Logger

	mu     sync.Mutex
	byName map[string]*passLoop
}

func newPassLoops(cfg config.Config, accounts *account.Set, lanes *commands.Lanes, log *slog.Logger) *passLoops {
	return &passLoops{cfg: cfg, accounts: accounts, lanes: lanes, log: log, byName: map[string]*passLoop{}}
}

// start runs the passes of an account until the context ends or the account is removed.
func (p *passLoops) start(ctx context.Context, a *account.Account) {
	done, ok := a.Use()
	if !ok {
		return
	}
	loop := &passLoop{early: make(chan struct{}, 1)}
	p.mu.Lock()
	p.byName[a.Name] = loop
	p.mu.Unlock()
	p.lanes.Do("passes "+a.Name, func() {
		defer done()
		ctx, cancel := a.Within(ctx)
		defer cancel()
		p.run(ctx, a, loop)
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.byName, a.Name)
	})
}

func (p *passLoops) run(ctx context.Context, a *account.Account, loop *passLoop) {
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
		loop.next = at
		p.mu.Unlock()
		p.log.Info("next pass", "account", a.Name, "at", at.Format(time.RFC3339), "after_failure", !res.OK())
		select {
		case <-ctx.Done():
			return
		case <-loop.early:
		case <-time.After(wait):
		}
	}
}

func (p *passLoops) nextRun(account string) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if loop := p.byName[account]; loop != nil {
		return loop.next
	}
	return time.Time{}
}

// soon brings an account's pass forward.
func (p *passLoops) soon(a *account.Account) {
	p.mu.Lock()
	defer p.mu.Unlock()
	loop := p.byName[a.Name]
	if loop == nil {
		return
	}
	select {
	case loop.early <- struct{}{}:
	default:
	}
}

// Two passes at once would reactivate the same listing twice.
var passing = newTurn()

// scheduledPass answers false when the service stopped, or the account was removed, while waiting for another pass.
func scheduledPass(ctx context.Context, cfg config.Config, accounts *account.Set, a *account.Account, log *slog.Logger) (reactivate.Result, bool) {
	if passing.Lock(ctx) != nil {
		return reactivate.Result{}, false
	}
	defer passing.Unlock()
	return onePass(ctx, cfg, accounts, a, log, daily), true
}
