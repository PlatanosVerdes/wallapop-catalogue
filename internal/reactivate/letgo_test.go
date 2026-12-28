package reactivate

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/letgo"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func TestWhatIsLetGoIsNotRenewed(t *testing.T) {
	t.Parallel()
	const items = `{"data":[{"id":"a","title":"a","expired":{"flag":true}},{"id":"b","title":"b","expired":{"flag":true}},{"id":"c","title":"c"}]}`
	for name, tc := range map[string]struct {
		items   string
		status  int
		broken  bool
		during  string // let go while the first one is renewed
		renewed []string
		want    Result
		kept    []string
	}{
		"one":            {items: items, renewed: []string{"b"}, want: Result{Catalogue: 3, Expired: 1, LetGo: 1}, kept: []string{"a", "gone"}},
		"during a pass":  {items: strings.ReplaceAll(items, `"c"}`, `"c","expired":{"flag":true}}`), during: "c", renewed: []string{"b"}, want: Result{Catalogue: 3, Expired: 1, LetGo: 2}, kept: []string{"a", "gone", "c"}},
		"list lost":      {items: items, broken: true, want: Result{Catalogue: 3, Expired: 2, Held: true}},
		"short answer":   {items: `{"data":[{"id":"c","title":"c"}]}`, want: Result{Catalogue: 1}, kept: []string{"a", "gone"}},
		"empty answer":   {items: `{"data":[]}`, kept: []string{"a", "gone"}},
		"failed reading": {status: 500, want: Result{Error: "x"}, kept: []string{"a", "gone"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			list := letgo.Open(dir)
			for _, id := range []string{"a", "gone"} {
				if err := list.Set(id, true); err != nil {
					t.Fatal(err)
				}
			}
			if tc.broken {
				if err := os.WriteFile(filepath.Join(dir, "let_expire.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var renewed []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
					_, _ = io.WriteString(w, tc.items)
					return
				}
				renewed = append(renewed, strings.Split(r.URL.Path, "/")[4])
				if tc.during != "" {
					if err := list.Set(tc.during, true); err != nil {
						t.Error(err)
					}
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			store := session.NewStore(t.TempDir())
			if err := store.Save(&session.Session{CookieName: session.DefaultCookieName, CookieValue: "cookie", AccessToken: "access"}); err != nil {
				t.Fatal(err)
			}
			client := wallapop.New(store)
			client.BaseURL, client.WebURL = srv.URL, srv.URL

			res := Run(t.Context(), client, Options{LetGo: list}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if res.Catalogue != tc.want.Catalogue || res.Expired != tc.want.Expired || res.LetGo != tc.want.LetGo ||
				res.Held != tc.want.Held || (res.Error != "") != (tc.want.Error != "") || len(res.Failures) != 0 || !slices.Equal(renewed, tc.renewed) {
				t.Errorf("renewed %v: %+v", renewed, res)
			}
			state := list.State()
			if len(state.IDs) != len(tc.kept) || slices.ContainsFunc(tc.kept, func(id string) bool { return !state.IDs[id] }) {
				t.Errorf("keeps %v, want %v", state.IDs, tc.kept)
			}
		})
	}
}
