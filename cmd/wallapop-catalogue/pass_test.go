package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/server"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
)

func TestOnePassPerAccount(t *testing.T) {
	var pushed string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/auth/session" && strings.Contains(r.Header.Get("Cookie"), "dead"):
			fmt.Fprint(w, `{"user":{},"expires":"1970-01-01T00:00:00.000Z"}`)
		case r.URL.Path == "/api/auth/session":
			fmt.Fprintf(w, `{"token":"minted","expires":%q}`, time.Now().Add(720*time.Hour).Format(time.RFC3339))
		case r.URL.Path == "/api/v3/users/me":
			fmt.Fprint(w, `{"micro_name":"N O."}`)
		case r.URL.Path == "/api/v3/user/items":
			fmt.Fprint(w, `{"data":[{"id":"1"},{"id":"2"}]}`)
		case strings.HasPrefix(r.URL.Path, "/metrics/job/"):
			raw, _ := io.ReadAll(r.Body)
			pushed = string(raw)
		default:
			t.Errorf("unexpected call to %s", r.URL.Path)
		}
	}))
	defer web.Close()

	accounts, err := account.Open(t.TempDir(), []string{"north", "south"})
	if err != nil {
		t.Fatal(err)
	}
	for i, cookie := range []string{"alive.b.c.d.e", "dead.b.c.d.e"} {
		if err := accounts.List()[i].Store.Save(session.New(cookie)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{BaseURL: web.URL, WebURL: web.URL, Scheme: "none", Pushgateway: web.URL}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	if res := onePass(context.Background(), cfg, accounts, accounts.List()[0], log, dryPass); !res.OK() {
		t.Fatalf("the dry run failed: %s", res.Error)
	}
	if _, ok := reactivate.LoadResult(accounts.List()[0].Dir); ok || pushed != "" {
		t.Error("a dry run was recorded as a pass")
	}

	if res := onePass(context.Background(), cfg, accounts, accounts.List()[0], log, daily); !res.OK() || res.Catalogue != 2 {
		t.Errorf("north came back as %+v", res)
	}
	if res := onePass(context.Background(), cfg, accounts, accounts.List()[1], log, daily); !res.NeedsHuman {
		t.Errorf("south came back as %+v", res)
	}
	for _, want := range []string{
		`wallapop_last_run_status{account="N O."} 0`,
		`wallapop_last_run_status{account="south"} 2`,
	} {
		if !strings.Contains(pushed, want) {
			t.Errorf("the push lacks %s:\n%s", want, pushed)
		}
	}
}

func TestOnlyARejectedSessionNeedsAHuman(t *testing.T) {
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		lose   bool
		human  bool
	}{
		"empty session": {answer: func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }, human: true},
		"401":           {answer: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, human: true},
		"missing file":  {answer: func(http.ResponseWriter, *http.Request) {}, lose: true, human: true},
		"bare 403":      {answer: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }},
		"502":           {answer: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }},
		"cut":           {answer: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			web := httptest.NewServer(tc.answer)
			defer web.Close()
			accounts, err := account.Open(t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.lose {
				if err := accounts.List()[0].Store.Save(session.New("a.b.c.d.e")); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.Config{BaseURL: web.URL, WebURL: web.URL, Scheme: "none"}
			res := onePass(context.Background(), cfg, accounts, accounts.List()[0], slog.New(slog.NewTextHandler(io.Discard, nil)), daily)
			if res.Error == "" || res.NeedsHuman != tc.human {
				t.Errorf("came back as %+v", res)
			}
		})
	}
}

func TestAccountsWithTheSameNameKeepTheirOwnSeries(t *testing.T) {
	var pushed string
	gateway := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		pushed = string(raw)
	}))
	defer gateway.Close()

	accounts, err := account.Open(t.TempDir(), []string{"north", "south"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts.List() {
		sess := session.New("a.b.c.d.e")
		sess.Nickname = "N O."
		if err := a.Store.Save(sess); err != nil {
			t.Fatal(err)
		}
		if err := reactivate.SaveResult(a.Dir, reactivate.Result{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := push(context.Background(), config.Config{Pushgateway: gateway.URL}, accounts); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`status{account="N O."}`, `status{account="south"}`} {
		if !strings.Contains(pushed, want) {
			t.Errorf("the push lacks %s:\n%s", want, pushed)
		}
	}
}

func TestTheDailyPassWithTheRenewalsOff(t *testing.T) {
	b, l, c := newBot(t)
	a := b.at(0)
	if err := a.Settings.Set(settings.Renewals, false); err != nil {
		t.Fatal(err)
	}
	res := onePass(t.Context(), b.cfg, b.accounts, a, b.log, daily)
	if !res.OK() || len(res.Reactivated) != 0 || res.LetGo != 1 {
		t.Errorf("the daily pass came back as %+v", res)
	}
	health := &server.Health{Accounts: only(t, b)}
	rec := httptest.NewRecorder()
	health.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	wants(t, rec.Body.String(), `"status": "ok"`)

	press(l, viewRenew)
	if text, _ := c.last(); strings.Contains(text, "N O.") {
		t.Errorf("the button of the menu went over an account with the renewals off: %s", text)
	}
	press(l, viewPass)
	text, _ := c.last()
	wants(t, text, "1 de 1 renovado")
}
