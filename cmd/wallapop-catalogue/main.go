package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/metrics"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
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

func cmdRun(cfg config.Config, accounts *account.Set, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "list what would be reactivated without touching anything")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	kind := byHand
	if *dryRun {
		kind = dryPass
	}
	clean := true
	for _, a := range accounts.List() {
		res := onePass(ctx, cfg, accounts, a, log, kind)
		fmt.Println(res.Summary())
		clean = clean && res.OK()
	}
	if !clean {
		return errors.New("the pass did not finish clean")
	}
	return nil
}

type passKind int

const (
	daily passKind = iota
	// byHand also renews in an account with the renewals off.
	byHand
	// dryPass says what byHand would do.
	dryPass
)

// onePass never sends a message itself: the alert rules decide.
func onePass(ctx context.Context, cfg config.Config, accounts *account.Set, a *account.Account, log *slog.Logger, kind passKind) reactivate.Result {
	if a.Name != "" {
		log = log.With("account", a.Name)
	}
	report := func(res reactivate.Result) reactivate.Result {
		res.Account = accounts.Label(a)
		if kind == dryPass {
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
		return report(reactivate.Result{StartedAt: time.Now(), Error: err.Error(), NeedsHuman: needsHuman(err)})
	}
	learnNickname(ctx, client, a.Store, log)

	return report(reactivate.Run(ctx, client, reactivate.Options{
		LetGo:     a.LetGo,
		Settings:  a.Settings,
		ByHand:    kind != daily,
		DryRun:    kind == dryPass,
		MinPause:  cfg.MinPause,
		MaxPause:  cfg.MaxPause,
		MaxPerRun: cfg.MaxPerRun,
	}, log))
}

// errNoSession is a session file that is missing or cannot be read.
var errNoSession = errors.New("no usable session")

// needsHuman says whether only a new session can fix it.
func needsHuman(err error) bool {
	return errors.Is(err, wallapop.ErrUnauthorized) || errors.Is(err, errNoSession)
}

func openClient(ctx context.Context, cfg config.Config, a *account.Account, log *slog.Logger) (*wallapop.Client, error) {
	if _, err := a.Store.Load(); err != nil {
		log.Error("no usable session", "err", err)
		return nil, fmt.Errorf("%w: %w", errNoSession, err)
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
func push(ctx context.Context, cfg config.Config, accounts *account.Set) error {
	var gauges []metrics.Gauge
	for _, s := range seriesOf(accounts) {
		if res, ok := reactivate.LoadResult(s.account.Dir); ok {
			gauges = append(gauges, gaugesOf(s.account, s.name, res)...)
		}
	}
	return metrics.New(cfg.Pushgateway, "wallapop-catalogue").Push(ctx, gauges)
}

// series is the name of an account in the metrics.
type series struct {
	account *account.Account
	name    string
}

// seriesOf falls back to the name in the settings: profile names can repeat, and the gateway
// refuses a push with the same series twice.
func seriesOf(accounts *account.Set) []series {
	var all []series
	taken := map[string]bool{}
	for _, a := range accounts.List() {
		name := accounts.Label(a)
		if taken[name] {
			name = cmp.Or(a.Name, "unnamed")
		}
		all, taken[name] = append(all, series{a, name}), true
	}
	return all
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
		{Name: "wallapop_expired_listings", Help: "Listings found expired in the last pass", Account: label, Value: float64(res.Expired + res.LetGo)},
		{Name: "wallapop_reactivated_listings", Help: "Listings reactivated in the last pass", Account: label, Value: float64(len(res.Reactivated))},
		{Name: "wallapop_session_days_remaining", Help: "Days before the session has to be imported again by hand", Account: label, Value: days},
	}
}

// renewTrial renews a session just given, and learns whose it is.
func renewTrial(cfg config.Config, log *slog.Logger) func(context.Context, *session.Store) error {
	return func(ctx context.Context, store *session.Store) error {
		client := newClient(cfg, store)
		if err := client.RenewSession(ctx); err != nil {
			return err
		}
		client.DeviceID = store.Current().Device()
		learnNickname(ctx, client, store, log)
		return nil
	}
}

func cmdSession(cfg config.Config, accounts *account.Set, args []string) error {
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

		a, err := accounts.Pick(*name)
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
		if err := accounts.Import(context.Background(), a, sess, *replace, renewTrial(cfg, slog.Default())); err != nil {
			return err
		}
		fmt.Printf("renewed once and stored in %s\n", a.Store.Path())
		printSession(accounts, a)
		return nil

	case "show":
		var failed error
		for _, a := range accounts.List() {
			if _, err := a.Store.Load(); err != nil {
				fmt.Printf("%s: %v\n", a.Name, err)
				failed = err
				continue
			}
			printSession(accounts, a)
		}
		return failed

	case "refresh":
		fs := flag.NewFlagSet("session refresh", flag.ExitOnError)
		name := fs.String("account", "", "which account, when there are several")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		a, err := accounts.Pick(*name)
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
		printSession(accounts, a)
		return nil

	default:
		return fmt.Errorf("unknown session subcommand %q", args[0])
	}
}

func printSession(accounts *account.Set, a *account.Account) {
	sess := a.Store.Current()
	if label := accounts.Label(a); label != "" {
		fmt.Printf("account:   %s (%s)\n", a.Name, label)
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
