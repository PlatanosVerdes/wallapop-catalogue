package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/metrics"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/server"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

var buildVersion = "local"

const usage = `wallapop-catalogue ` + "%s" + `

  run [--dry-run]        one pass: reactivate everything expired
  serve [--port] [--interval]
                         the daily pass, the messages, the bot's commands and /healthz
  session import [--account <name>] [--replace] --cookie <value>
                         store the browser session cookie (also reads it on stdin);
                         --replace accepts another Wallapop user for that account
  session show           what is stored and whether it can renew itself
  session refresh [--account <name>]
                         renew now, which is how you check the session works
  sign <method> <path> <timestamp> [signature]
                         reproduce an X-Signature, or say which scheme matches a captured one

Configured through the environment (WALLA_*); see the README.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Printf(usage, buildVersion)
		return errors.New("no command given")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return err
	}
	log := newLogger(cfg.LogJSON)
	accounts, err := account.Open(cfg.DataDir, cfg.Accounts)
	if err != nil {
		return err
	}

	switch args[0] {
	case "run":
		return cmdRun(cfg, accounts, log, args[1:])
	case "serve":
		return cmdServe(cfg, accounts, log, args[1:])
	case "session":
		return cmdSession(cfg, accounts, args[1:])
	case "sign":
		return cmdSign(cfg, args[1:])
	case "help", "-h", "--help":
		fmt.Printf(usage, buildVersion)
		return nil
	default:
		fmt.Printf(usage, buildVersion)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func newLogger(asJSON bool) *slog.Logger {
	if asJSON {
		return slog.New(slog.NewJSONHandler(os.Stdout, nil))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, nil))
}

func newClient(cfg config.Config, store *session.Store) *wallapop.Client {
	client := wallapop.New(store)
	client.BaseURL = cfg.BaseURL
	client.WebURL = cfg.WebURL
	client.Scheme = cfg.Scheme
	client.AppVersion = cfg.AppVersion
	client.DeviceID = cfg.DeviceID
	if client.DeviceID == "" {
		if sess := store.Current(); sess != nil {
			client.DeviceID = sess.Device()
		}
	}
	return client
}

func cmdRun(cfg config.Config, accounts []*account.Account, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "list what would be reactivated without touching anything")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	clean := true
	for _, a := range accounts {
		res := onePass(ctx, cfg, accounts, a, log, *dryRun)
		fmt.Println(res.Summary())
		clean = clean && res.OK()
	}
	if !clean {
		return errors.New("the pass did not finish clean")
	}
	return nil
}

func cmdServe(cfg config.Config, accounts []*account.Account, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", cfg.Port, "port for /healthz")
	interval := fs.Duration("interval", cfg.Interval, "time between reactivation passes")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	next := newSchedule()
	listener := &commands.Listener{Bot: telegram.New(cfg.TelegramToken, cfg.TelegramChat), Log: log}
	var b *botState
	var inboxes *watchers
	if listener.Bot.Enabled() {
		book, err := inbox.OpenBook(cfg.DataDir)
		if err != nil {
			return err
		}
		b = newBotState(cfg, accounts, listener, book, next.at)
		if cfg.Inbox {
			inboxes = newWatchers(cfg, b)
			b.wake = inboxes.wake
		}
	}

	health := &server.Health{
		Version:    buildVersion,
		Accounts:   accounts,
		WarnBefore: cfg.WarnBefore,
		NextRun:    next.at,
	}
	if inboxes != nil {
		health.Inbox = inboxes.status
	}
	mux := http.NewServeMux()
	mux.Handle("/", health.Handler())
	srv := &http.Server{
		Addr:              ":" + strconv.Itoa(*port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Info("listening", "addr", srv.Addr, "version", buildVersion)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server stopped", "err", err)
			stop()
		}
	}()

	// Each account waits on its own, so a dead session does not make the others retry.
	var wg sync.WaitGroup
	for _, a := range accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				res := scheduledPass(ctx, cfg, accounts, a, log)

				// Retry soon, so a session imported by hand works in minutes, not tomorrow.
				wait := *interval
				if !res.OK() {
					wait = cfg.RetryEvery
				}
				at := time.Now().Add(wait)
				next.set(a.Name, at)
				log.Info("next pass", "account", a.Name, "at", at.Format(time.RFC3339), "after_failure", !res.OK())
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
		}()
	}

	if b != nil {
		// Listed before listening, so a reply of now is not taken for one cut short.
		left := b.book.Unfinished()
		wg.Go(func() { b.settleUnfinished(ctx, left) })
		if inboxes != nil {
			inboxes.run(ctx, &wg, cfg, log)
		}
		if cfg.TelegramPush {
			pushUpdates(ctx, mux, listener, log)
		} else {
			wg.Go(func() {
				if err := listener.Serve(ctx); err != nil {
					log.Error("the bot stopped listening", "err", err)
				}
			})
		}
	}

	<-ctx.Done()
	waitFor(func() { wg.Wait(); listener.Lanes.Wait() }, stopLimit)
	shutdown, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// stopLimit leaves time before docker kills the container, 10 s after asking it to stop.
const stopLimit = 7 * time.Second

// waitFor lets what is half done finish, up to a limit.
func waitFor(finish func(), limit time.Duration) {
	done := make(chan struct{})
	go func() { finish(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

type schedule struct {
	mu sync.Mutex
	by map[string]time.Time
}

func newSchedule() *schedule { return &schedule{by: map[string]time.Time{}} }

func (s *schedule) set(name string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by[name] = at
}

func (s *schedule) at(name string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.by[name]
}

// Two passes at once would reactivate the same listing twice.
var passing sync.Mutex

func scheduledPass(ctx context.Context, cfg config.Config, accounts []*account.Account, a *account.Account, log *slog.Logger) reactivate.Result {
	passing.Lock()
	defer passing.Unlock()
	return onePass(ctx, cfg, accounts, a, log, false)
}

// onePass never sends a message itself: the alert rules decide.
func onePass(ctx context.Context, cfg config.Config, accounts []*account.Account, a *account.Account, log *slog.Logger, dryRun bool) reactivate.Result {
	if a.Name != "" {
		log = log.With("account", a.Name)
	}
	report := func(res reactivate.Result) reactivate.Result {
		res.Account = a.Label()
		if dryRun {
			return res
		}
		if err := reactivate.SaveResult(a.Dir, res); err != nil {
			log.Error("could not save the run", "err", err)
		}
		if err := push(ctx, cfg, accounts); err != nil {
			log.Error("could not push metrics", "err", err)
		}
		return res
	}

	client, err := openClient(ctx, cfg, a, log)
	if err != nil {
		return report(reactivate.Result{StartedAt: time.Now(), Error: err.Error(), NeedsHuman: true})
	}
	learnNickname(ctx, client, a.Store, log)

	return report(reactivate.Run(ctx, client, reactivate.Options{
		DryRun:    dryRun,
		MinPause:  cfg.MinPause,
		MaxPause:  cfg.MaxPause,
		MaxPerRun: cfg.MaxPerRun,
	}, log))
}

func openClient(ctx context.Context, cfg config.Config, a *account.Account, log *slog.Logger) (*wallapop.Client, error) {
	if _, err := a.Store.Load(); err != nil {
		log.Error("no usable session", "err", err)
		return nil, err
	}
	client := newClient(cfg, a.Store)

	// The access token lasts five minutes, so it is always spent between passes.
	if a.Store.AccessSpent() {
		if err := client.RenewSession(ctx); err != nil {
			log.Error("the session could not be renewed", "err", err)
			return nil, err
		}
		log.Debug("session renewed")
	}
	if a.Store.Current().Nickname == "" {
		learnNickname(ctx, client, a.Store, log)
	}
	return client, nil
}

// learnNickname only affects how the account is called, so failing is no reason to stop.
func learnNickname(ctx context.Context, client *wallapop.Client, store *session.Store, log *slog.Logger) {
	name, err := client.Nickname(ctx)
	if err == nil {
		err = store.SetNickname(name)
	}
	if err != nil {
		log.Warn("could not read the profile name", "err", err)
	}
}

// push replaces the whole group, so it carries every account's last pass.
func push(ctx context.Context, cfg config.Config, accounts []*account.Account) error {
	var gauges []metrics.Gauge
	labels := seriesNames(accounts)
	for n, a := range accounts {
		label := labels[n]
		if res, ok := reactivate.LoadResult(a.Dir); ok {
			gauges = append(gauges, gaugesOf(a, label, res)...)
		}
	}
	return metrics.New(cfg.Pushgateway, "wallapop-catalogue").Push(ctx, gauges)
}

// seriesNames falls back to the name in the settings: profile names can repeat, and the gateway
// refuses a push with the same series twice.
func seriesNames(accounts []*account.Account) []string {
	var names []string
	for _, a := range accounts {
		name := a.Label()
		if slices.Contains(names, name) {
			name = a.Name
		}
		names = append(names, name)
	}
	return names
}

// Status: 0 fine, 1 a retry may fix it, 2 needs a human.
func gaugesOf(a *account.Account, label string, res reactivate.Result) []metrics.Gauge {
	status := 0.0
	switch {
	case res.NeedsHuman:
		status = 2
	case !res.OK():
		status = 1
	}
	// -1 when not known yet.
	days := -1.0
	if sess, err := a.Store.Load(); err == nil {
		if left, ok := sess.Renewable(); ok {
			days = left.Hours() / 24
		}
	}

	return []metrics.Gauge{
		{Name: "wallapop_last_run_status", Help: "0 fine, 1 failed, 2 needs a human", Account: label, Value: status},
		{Name: "wallapop_last_run_timestamp", Help: "Unix time of the last pass", Account: label, Value: float64(res.StartedAt.Add(res.Duration).Unix())},
		{Name: "wallapop_expired_listings", Help: "Listings found expired in the last pass", Account: label, Value: float64(res.Expired)},
		{Name: "wallapop_reactivated_listings", Help: "Listings reactivated in the last pass", Account: label, Value: float64(len(res.Reactivated))},
		{Name: "wallapop_session_days_remaining", Help: "Days before the session has to be imported again by hand", Account: label, Value: days},
	}
}

func cmdSession(cfg config.Config, accounts []*account.Account, args []string) error {
	if len(args) == 0 {
		return errors.New("session needs a subcommand: import, show or refresh")
	}

	switch args[0] {
	case "import":
		fs := flag.NewFlagSet("session import", flag.ExitOnError)
		cookie := fs.String("cookie", "", "the "+session.DefaultCookieName+" cookie from the browser")
		name := fs.String("account", "", "which account, when there are several")
		replace := fs.Bool("replace", false, "accept another Wallapop user for that account")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		a, err := account.Pick(accounts, *name)
		if err != nil {
			return err
		}

		var sess *session.Session
		if *cookie != "" {
			sess, err = session.Parse(*cookie)
		} else {
			var raw []byte
			if raw, err = io.ReadAll(os.Stdin); err == nil {
				sess, err = session.Parse(string(raw))
			}
		}
		if err != nil {
			return err
		}
		renew := func(ctx context.Context, store *session.Store) error {
			client := newClient(cfg, store)
			if err := client.RenewSession(ctx); err != nil {
				return err
			}
			client.DeviceID = store.Current().Device()
			learnNickname(ctx, client, store, slog.Default())
			return nil
		}
		if err := account.Import(context.Background(), accounts, a, sess, *replace, renew); err != nil {
			return err
		}
		fmt.Printf("renewed once and stored in %s\n", a.Store.Path())
		printSession(a)
		return nil

	case "show":
		var failed error
		for _, a := range accounts {
			if _, err := a.Store.Load(); err != nil {
				fmt.Printf("%s: %v\n", a.Name, err)
				failed = err
				continue
			}
			printSession(a)
		}
		return failed

	case "refresh":
		fs := flag.NewFlagSet("session refresh", flag.ExitOnError)
		name := fs.String("account", "", "which account, when there are several")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		a, err := account.Pick(accounts, *name)
		if err != nil {
			return err
		}
		if _, err := a.Store.Load(); err != nil {
			return err
		}
		if err := newClient(cfg, a.Store).RenewSession(context.Background()); err != nil {
			return err
		}
		fmt.Println("renewed")
		printSession(a)
		return nil

	default:
		return fmt.Errorf("unknown session subcommand %q", args[0])
	}
}

func printSession(a *account.Account) {
	sess := a.Store.Current()
	if a.Name != "" {
		fmt.Printf("account:   %s (%s)\n", a.Name, a.Label())
	}
	fmt.Printf("cookie:    %s\n", sess.CookieName)
	if claims, ok := sess.Claims(); ok {
		fmt.Printf("user:      %s\n", claims.Sub)
		fmt.Printf("device:    %s\n", sess.Device())
		fmt.Printf("token:     %s left\n", time.Until(time.Unix(claims.Exp, 0)).Round(time.Second))
	} else {
		fmt.Println("token:     none minted yet")
	}
	if left, ok := sess.Renewable(); ok {
		fmt.Printf("renewable: %s left (until %s)\n", left.Round(time.Hour), sess.Expires.Format(time.RFC3339))
	} else {
		fmt.Println("renewable: unknown until the first renewal")
	}
}

// cmdSign is kept for when Wallapop brings request signing back.
func cmdSign(cfg config.Config, args []string) error {
	if len(args) < 3 {
		return errors.New("sign needs: <method> <path> <timestamp> [signature]")
	}
	method, path := args[0], args[1]
	ts, err := strconv.ParseInt(strings.TrimSpace(args[2]), 10, 64)
	if err != nil {
		return fmt.Errorf("timestamp: %w", err)
	}

	if len(args) >= 4 {
		if scheme, ok := wallapop.MatchScheme(method, path, ts, args[3]); ok {
			fmt.Printf("matches scheme %q, set WALLA_SIGN_SCHEME=%s\n", scheme, scheme)
			return nil
		}
		fmt.Println("no known scheme reproduces that signature")
		for _, scheme := range wallapop.Schemes() {
			got, err := wallapop.Sign(scheme, method, path, ts)
			if err != nil {
				return err
			}
			fmt.Printf("  %-7s %s\n", scheme, got)
		}
		return errors.New("signature not reproduced")
	}

	scheme := cfg.Scheme
	if scheme == wallapop.SchemeNone {
		scheme = wallapop.SchemePipe
	}
	sig, err := wallapop.Sign(scheme, method, path, ts)
	if err != nil {
		return err
	}
	fmt.Println(sig)
	return nil
}
