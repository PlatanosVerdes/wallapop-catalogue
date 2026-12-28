package wallapop

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
)

func accessToken(n int, expires time.Time) string {
	claims := fmt.Sprintf(`{"exp":%d,"sub":"user-1","n":%d}`, expires.Unix(), n)
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s"
}

// Every cookie works once, as if the refresh token inside rotated.
type rollingSite struct {
	mu        sync.Mutex
	renewals  int
	access    string
	badCookie bool
}

func (s *rollingSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path != PathSession {
		if r.Header.Get("Authorization") != "Bearer "+s.access {
			w.Header().Set(headerUnauthorized, reasonAccessExpired)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"conversations":[]}`)
		return
	}
	if !strings.HasSuffix(r.Header.Get("Cookie"), fmt.Sprintf("=cookie-%d", s.renewals)) {
		s.badCookie = true
		fmt.Fprint(w, `{}`)
		return
	}
	s.renewals++
	s.access = accessToken(s.renewals, time.Now().Add(time.Hour))
	http.SetCookie(w, &http.Cookie{Name: session.DefaultCookieName, Value: fmt.Sprintf("cookie-%d", s.renewals)})
	fmt.Fprintf(w, `{"token":%q}`, s.access)
}

func (s *rollingSite) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = "nobody has this one"
}

func TestClientsSharingASessionRenewOnce(t *testing.T) {
	t.Parallel()
	site := &rollingSite{access: "nobody has this one"}
	srv := httptest.NewServer(site)
	defer srv.Close()

	dir := t.TempDir()
	store := session.NewStore(dir)
	if err := store.Save(&session.Session{CookieName: session.DefaultCookieName, CookieValue: "cookie-0", AccessToken: "spent"}); err != nil {
		t.Fatal(err)
	}
	// A second store on the same folder is another process, as far as the lock can tell.
	other := session.NewStore(dir)
	if _, err := other.Load(); err != nil {
		t.Fatal(err)
	}

	const rounds = 5
	for range rounds {
		site.expire()
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				client := New([]*session.Store{store, other}[i%2])
				client.BaseURL, client.WebURL = srv.URL, srv.URL
				if _, _, err := client.Inbox(context.Background(), "", 1); err != nil {
					t.Error(err)
				}
				if err := client.Session.(*session.Store).SetNickname("M."); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}

	if site.badCookie || site.renewals != rounds {
		t.Fatalf("%d renewals for %d expiries, spent cookie used: %v", site.renewals, rounds, site.badCookie)
	}
	stored, err := session.NewStore(dir).Load()
	if err != nil || stored.CookieValue != fmt.Sprintf("cookie-%d", rounds) || stored.Nickname != "M." {
		t.Fatalf("stored cookie or name lost: %v", err)
	}
}

func TestATokenStoredByAnotherProcessCanBeSpentToo(t *testing.T) {
	t.Parallel()
	site := &rollingSite{access: "nobody has this one"}
	srv := httptest.NewServer(site)
	defer srv.Close()

	dir := t.TempDir()
	store := session.NewStore(dir)
	for n, holder := range []*session.Store{store, session.NewStore(dir)} {
		token := accessToken(100+n, time.Now().Add(time.Hour))
		if err := holder.Save(&session.Session{CookieName: session.DefaultCookieName, CookieValue: "cookie-0", AccessToken: token}); err != nil {
			t.Fatal(err)
		}
	}

	client := New(store)
	client.BaseURL, client.WebURL = srv.URL, srv.URL
	if _, _, err := client.Inbox(context.Background(), "", 1); err != nil {
		t.Fatal(err)
	}
	if site.renewals != 1 {
		t.Errorf("%d renewals", site.renewals)
	}
}
