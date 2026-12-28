package reactivate

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func TestTheRenewalsSwitch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		off, byHand, damaged, during bool
		renewed, expired, letGo      int
		lost                         bool
	}{
		"on":                {renewed: 3, expired: 3},
		"off":               {off: true, letGo: 3},
		"off, by hand":      {off: true, byHand: true, renewed: 3, expired: 3},
		"off during a pass": {during: true, renewed: 1, expired: 1, letGo: 2},
		"damaged":           {damaged: true, expired: 3, lost: true},
		"damaged, by hand":  {damaged: true, byHand: true, expired: 3, lost: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			chosen := settings.Open(dir)
			turnOff := func() {
				if err := chosen.Set(settings.Renewals, false); err != nil {
					t.Error(err)
				}
			}
			if tc.off {
				turnOff()
			}
			if tc.damaged {
				if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			renewed := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"data":[{"id":"a","expired":{"flag":true}},{"id":"b","expired":{"flag":true}},{"id":"c","expired":{"flag":true}},{"id":"d"}]}`)
					return
				}
				renewed++
				if tc.during {
					turnOff()
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			store := session.NewStore(dir)
			if err := store.Save(&session.Session{CookieName: session.DefaultCookieName, CookieValue: "cookie", AccessToken: "access"}); err != nil {
				t.Fatal(err)
			}
			client := wallapop.New(store)
			client.BaseURL, client.WebURL = srv.URL, srv.URL

			res := Run(t.Context(), client, Options{Settings: chosen, ByHand: tc.byHand}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if !res.OK() || res.NeedsHuman || res.Catalogue != 4 || renewed != tc.renewed || len(res.Reactivated) != tc.renewed ||
				res.Expired != tc.expired || res.LetGo != tc.letGo || res.SettingsLost != tc.lost {
				t.Errorf("renewed %d: %+v", renewed, res)
			}
		})
	}
}
