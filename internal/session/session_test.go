package session

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tokenFor(left time.Duration) string {
	claims := fmt.Sprintf(`{"exp":%d,"sub":"user-1","device_id":"dev-1"}`, time.Now().Add(left).Unix())
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s"
}

func storeWith(t *testing.T, sess *Session) *Store {
	t.Helper()
	store := NewStore(t.TempDir())
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestRenew(t *testing.T) {
	t.Parallel()
	good, spent := tokenFor(time.Hour), tokenFor(10*time.Second)
	deadline := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	for name, tc := range map[string]struct {
		stored, used string
		renewal      Renewal
		mintErr      error
		wantMint     bool
		wantCookie   string
	}{
		"the token used is the stored one": {stored: good, used: good, renewal: Renewal{Access: "new", Cookie: "c2", Expires: deadline}, wantMint: true, wantCookie: "c2"},
		"the cookie did not roll":          {stored: good, used: good, renewal: Renewal{Access: "new"}, wantMint: true, wantCookie: "c1"},
		"somebody renewed already":         {stored: good, used: "older", wantCookie: "c1"},
		"renewed, but spent again":         {stored: spent, used: "older", renewal: Renewal{Access: "new", Cookie: "c2"}, wantMint: true, wantCookie: "c2"},
		"no token yet":                     {renewal: Renewal{Access: "new", Cookie: "c2"}, wantMint: true, wantCookie: "c2"},
		"the renewal fails":                {stored: good, used: good, mintErr: errors.New("boom"), wantMint: true, wantCookie: "c1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := storeWith(t, &Session{CookieValue: "c1", AccessToken: tc.stored})
			minted := false
			err := store.Renew(context.Background(), tc.used, func(_ context.Context, name, value string) (Renewal, error) {
				minted = true
				if name != DefaultCookieName || value != "c1" {
					t.Errorf("minting with %s=%s", name, value)
				}
				return tc.renewal, tc.mintErr
			})
			if !errors.Is(err, tc.mintErr) || minted != tc.wantMint {
				t.Fatalf("minted %v, err %v", minted, err)
			}

			wantAccess := tc.stored
			if tc.wantMint && tc.mintErr == nil {
				wantAccess = tc.renewal.Access
			}
			onDisk, err := NewStore(store.dir()).Load()
			if err != nil {
				t.Fatal(err)
			}
			for where, sess := range map[string]*Session{"memory": store.Current(), "disk": onDisk} {
				if sess.CookieValue != tc.wantCookie || sess.AccessToken != wantAccess || !sess.Expires.Equal(tc.renewal.Expires) {
					t.Errorf("%s holds %+v", where, sess)
				}
			}
		})
	}
}

func TestAnImportWaitsForTheRenewalAndWins(t *testing.T) {
	t.Parallel()
	store := storeWith(t, &Session{CookieValue: "old-1", AccessToken: "old"})
	imported := &Session{CookieValue: "imported", AccessToken: tokenFor(time.Hour)}
	other := NewStore(store.dir())

	saved := make(chan error, 1)
	err := store.Renew(context.Background(), "old", func(context.Context, string, string) (Renewal, error) {
		go func() { saved <- other.Save(imported) }()
		select {
		case <-saved:
			t.Error("the import did not wait")
		case <-time.After(50 * time.Millisecond):
		}
		return Renewal{Access: "old-renewed", Cookie: "old-2"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}

	err = store.Renew(context.Background(), "old-renewed", func(context.Context, string, string) (Renewal, error) {
		t.Error("renewed over the imported session")
		return Renewal{}, nil
	})
	if err != nil || store.Current().CookieValue != "imported" {
		t.Fatalf("holds %q, err %v", store.Current().CookieValue, err)
	}
}

func TestACancelledCallerDoesNotLoseTheRolledCookie(t *testing.T) {
	t.Parallel()
	store := storeWith(t, &Session{CookieValue: "c1", AccessToken: "old"})
	ctx, cancel := context.WithCancel(context.Background())
	err := store.Renew(ctx, "old", func(ctx context.Context, _, _ string) (Renewal, error) {
		cancel()
		return Renewal{Access: "new", Cookie: "c2"}, ctx.Err()
	})
	if err != nil || store.Current().CookieValue != "c2" {
		t.Fatalf("holds %q, err %v", store.Current().CookieValue, err)
	}
	if err := store.Renew(ctx, "new", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a renewal started for a cancelled caller: %v", err)
	}
}

func TestRenewWithoutAFile(t *testing.T) {
	t.Parallel()
	if err := NewStore(t.TempDir()).Renew(context.Background(), "", nil); !errors.Is(err, ErrMissing) {
		t.Fatalf("got %v", err)
	}
}

func TestTheFileStaysPrivate(t *testing.T) {
	t.Parallel()
	store := storeWith(t, &Session{CookieValue: "c1"})
	info, err := os.Stat(store.Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, err %v", info.Mode(), err)
	}
	left, err := os.ReadDir(store.dir())
	if err != nil || len(left) != 1 {
		t.Fatalf("the folder holds %v, err %v", left, err)
	}
}

// blockWrites puts a folder where the temporary file goes, as root ignores permissions.
func blockWrites(t *testing.T, store *Store) (unblock func()) {
	t.Helper()
	tmp := store.Path() + ".tmp"
	if err := os.MkdirAll(filepath.Join(tmp, "in the way"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(tmp); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNoRenewalWhenTheDiskTakesNoWrites(t *testing.T) {
	t.Parallel()
	store := storeWith(t, &Session{CookieValue: "c1", AccessToken: "old"})
	blockWrites(t, store)
	err := store.Renew(context.Background(), "old", func(context.Context, string, string) (Renewal, error) {
		t.Error("the cookie was rolled with nowhere to save it")
		return Renewal{}, nil
	})
	if err == nil {
		t.Fatal("expected an error")
	}
}

func TestARolledCookieTheDiskRefused(t *testing.T) {
	t.Parallel()
	fresh := tokenFor(time.Hour)
	noMint := func(t *testing.T) func(context.Context, string, string) (Renewal, error) {
		return func(context.Context, string, string) (Renewal, error) {
			t.Error("minted again")
			return Renewal{}, nil
		}
	}

	for name, tc := range map[string]struct {
		meanwhile func(*testing.T, *Store)
		then      func(*testing.T, *Store) error
		want      string
	}{
		"is saved by the next renewal": {
			then: func(t *testing.T, s *Store) error { return s.Renew(context.Background(), "old", noMint(t)) },
			want: "c2",
		},
		"survives a reload": {
			meanwhile: func(t *testing.T, s *Store) {
				if _, err := s.Load(); err != nil {
					t.Fatal(err)
				}
			},
			then: func(t *testing.T, s *Store) error { return s.Renew(context.Background(), "old", noMint(t)) },
			want: "c2",
		},
		"is saved with the nickname": {
			then: func(_ *testing.T, s *Store) error { return s.SetNickname("M.") },
			want: "c2",
		},
		"loses to an import": {
			meanwhile: func(t *testing.T, s *Store) {
				if err := NewStore(s.dir()).Save(&Session{CookieValue: "imported", AccessToken: fresh}); err != nil {
					t.Fatal(err)
				}
			},
			then: func(t *testing.T, s *Store) error { return s.Renew(context.Background(), "old", noMint(t)) },
			want: "imported",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := storeWith(t, &Session{CookieValue: "c1", AccessToken: "old"})
			var unblock func()
			err := store.Renew(context.Background(), "old", func(context.Context, string, string) (Renewal, error) {
				unblock = blockWrites(t, store)
				return Renewal{Access: fresh, Cookie: "c2"}, nil
			})
			if err == nil {
				t.Fatal("the failed save was not reported")
			}
			if err := store.Renew(context.Background(), "old", noMint(t)); err == nil {
				t.Fatal("still blocked, but no error")
			}

			unblock()
			if tc.meanwhile != nil {
				tc.meanwhile(t, store)
			}
			if err := tc.then(t, store); err != nil {
				t.Fatal(err)
			}
			onDisk, err := NewStore(store.dir()).Load()
			if err != nil || onDisk.CookieValue != tc.want || onDisk.AccessToken != fresh {
				t.Fatalf("disk holds %+v, err %v", onDisk, err)
			}
			if store.Current().CookieValue != tc.want {
				t.Fatalf("memory holds %q", store.Current().CookieValue)
			}
		})
	}
}

func TestSetNicknameChangesNothingElse(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := Session{
		CookieName: "name", CookieValue: "c1", AccessToken: "tok", DeviceID: "dev", UserID: "user",
		Nickname: "Old", ImportedAt: at, RenewedAt: at, Expires: at,
	}
	stored := want
	store := storeWith(t, &stored)
	if err := store.SetNickname(""); err != nil {
		t.Fatal(err)
	}
	if got := *store.Current(); got != want {
		t.Fatalf("an empty name changed it to %+v", got)
	}

	want.Nickname = "New"
	if err := store.SetNickname("New"); err != nil {
		t.Fatal(err)
	}
	onDisk, err := NewStore(store.dir()).Load()
	if err != nil {
		t.Fatal(err)
	}
	for where, got := range map[string]*Session{"disk": onDisk, "memory": store.Current()} {
		if *got != want {
			t.Errorf("%s holds %+v", where, got)
		}
	}
}

func TestLooksLikeASession(t *testing.T) {
	t.Parallel()
	run := strings.Repeat("aB3-_xYz90", 40)
	jwe := "eyJhbGciOiJkaXIifQ.." + run[:16] + "." + run + "." + run[:22]
	for text, want := range map[string]bool{
		jwe:                                   true,
		" " + jwe + "\n":                      true,
		DefaultCookieName + "=" + jwe:         true,
		"take it: " + jwe + " thanks":         true,
		jwe[:300]:                             true,
		run[:200]:                             true,
		"https://example.com/?t=" + jwe:       true,
		"'" + jwe + "'":                       true,
		folded(jwe, 76):                       true,
		folded(jwe, 30):                       true,
		"look:\n" + folded(jwe, 40):           true,
		strings.ReplaceAll(jwe, ".", ". "):    true,
		"a.b.c.d.e":                           false,
		"vale....gracias":                     false,
		"foto.de.la.moto.jpg":                 false,
		"www.mi.tienda.com.es":                false,
		"Hey Joe vale. Te veo. Gracias. 10 A": false,
		strings.Repeat("Vale, a las 10 Te veo. ", 30): false,
		`{"session_token":"x"}`:                       true,
		`{"cookie_value": "` + jwe + `"}`:             true,
		"":                                            false,
		"Hello. Yes. Fine. Thanks. Bye":               false,
		"06.12.34.56.78":                              false,
		"{hi}":                                        false,
		strings.Repeat("ja", 200):                     false,
		"https://example.com/" + run + "?a=" + run: false,
	} {
		if got := Looks(text); got != want {
			t.Errorf("%.40q is %t", text, got)
		}
	}
}

func folded(text string, width int) string {
	var lines []string
	for len(text) > width {
		lines, text = append(lines, text[:width]), text[width:]
	}
	return strings.Join(append(lines, text), "\n")
}

func TestParseJoinsACookieInSeveralLines(t *testing.T) {
	t.Parallel()
	cookie := "eyJhbGciOiJkaXIifQ.." + strings.Repeat("aB3-_", 40) + ".b.c"
	for name, text := range map[string]string{
		"value":     folded(cookie, 40),
		"windows":   strings.ReplaceAll(folded(cookie, 40), "\n", "\r\n  "),
		"with name": folded(DefaultCookieName+"="+cookie, 12),
	} {
		sess, err := Parse(text)
		if err != nil || sess.CookieValue != cookie || sess.CookieName != DefaultCookieName {
			t.Errorf("%s: %+v, %v", name, sess, err)
		}
	}
}
