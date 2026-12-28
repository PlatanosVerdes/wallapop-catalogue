package reactivate

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func TestRunStopsOnlyOnRefusals(t *testing.T) {
	cases := map[string]struct {
		status     int
		reason     string
		attempts   int
		needsHuman bool
		failures   int
		stopped    bool
	}{
		"dead session":    {status: 403, reason: "REFRESH_TOKEN_EXPIRED", attempts: 1, needsHuman: true, failures: 1, stopped: true},
		"refused":         {status: 403, attempts: 1, failures: 1, stopped: true},
		"broken listings": {status: 500, attempts: 3, failures: 3},
		"fine":            {status: 204, attempts: 3},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			attempts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"data":[{"id":"a","expired":{"flag":true}},{"id":"b","expired":{"flag":true}},{"id":"c","expired":{"flag":true}},{"id":"d"},{"id":"e","expired":{"flag":true},"limit_status":"listing_limit_exceeded"}]}`)
					return
				}
				attempts++
				if tc.reason != "" {
					w.Header().Set("x-wallapop-unauthorized", tc.reason)
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			store := session.NewStore(t.TempDir())
			if err := store.Save(&session.Session{CookieName: session.DefaultCookieName, CookieValue: "cookie", AccessToken: "access"}); err != nil {
				t.Fatal(err)
			}
			client := wallapop.New(store)
			client.BaseURL, client.WebURL = srv.URL, srv.URL

			res := Run(context.Background(), client, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if res.Inactive != 1 || res.Catalogue != 5 {
				t.Errorf("counted %+v", res)
			}
			if attempts != tc.attempts || res.NeedsHuman != tc.needsHuman || len(res.Failures) != tc.failures || (res.Error != "") != tc.stopped {
				t.Errorf("attempts %d, result %+v", attempts, res)
			}
		})
	}
}
