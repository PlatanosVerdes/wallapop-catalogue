package account

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
)

func open(t *testing.T, names ...string) *Set {
	t.Helper()
	accounts, err := Open(t.TempDir(), names)
	if err != nil {
		t.Fatal(err)
	}
	return accounts
}

func stored(t *testing.T, a *Account, user string) {
	t.Helper()
	sess := session.New("old.b.c.d.e")
	sess.UserID = user
	if err := a.Store.Save(sess); err != nil {
		t.Fatal(err)
	}
}

func renewAs(user string) func(context.Context, *session.Store) error {
	return func(_ context.Context, store *session.Store) error {
		next := *store.Current()
		next.UserID = user
		return store.Save(&next)
	}
}

func TestTheFirstAccountStaysAtTheRoot(t *testing.T) {
	dir := t.TempDir()
	accounts, err := Open(dir, []string{"north", "south"})
	if err != nil {
		t.Fatal(err)
	}
	list := accounts.List()
	if list[0].Dir != dir || list[1].Dir != filepath.Join(dir, "south") {
		t.Errorf("folders are %s and %s", list[0].Dir, list[1].Dir)
	}
}

func TestNamesThatCannotBeFoldersAreRefused(t *testing.T) {
	for _, names := range [][]string{{"a", "../b"}, {"a", "b/c"}, {"a", "A"}, {"a", ".."}} {
		if _, err := Open(t.TempDir(), names); err == nil {
			t.Errorf("%q was accepted", names)
		}
	}
}

func TestPickAsksWhichWhenThereAreTwo(t *testing.T) {
	two := open(t, "north", "south")
	if _, err := two.Pick(""); err == nil {
		t.Error("an ambiguous account was accepted")
	}
	if got, err := two.Pick("South"); err != nil || got != two.List()[1] {
		t.Errorf("South picked %v, %v", got, err)
	}
	one := open(t)
	if got, err := one.Pick(""); err != nil || got != one.List()[0] {
		t.Errorf("the only account was not picked: %v", err)
	}
}

func TestImport(t *testing.T) {
	broken := errors.New("rejected")
	cases := []struct {
		name    string
		renew   func(context.Context, *session.Store) error
		replace bool
		wantErr error
		want    string
	}{
		{name: "same user", renew: renewAs("1"), want: "new.b.c.d.e"},
		{name: "a stranger", renew: renewAs("9"), wantErr: ErrOtherUser, want: "old.b.c.d.e"},
		{name: "a stranger on purpose", renew: renewAs("9"), replace: true, want: "new.b.c.d.e"},
		{name: "the other account", renew: renewAs("2"), replace: true, wantErr: ErrOtherUser, want: "old.b.c.d.e"},
		{name: "a dead cookie", renew: func(context.Context, *session.Store) error { return broken }, wantErr: broken, want: "old.b.c.d.e"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			accounts := open(t, "north", "south")
			stored(t, accounts.List()[0], "1")
			stored(t, accounts.List()[1], "2")

			err := accounts.Import(context.Background(), accounts.List()[0], session.New("new.b.c.d.e"), c.replace, c.renew)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("error is %v, want %v", err, c.wantErr)
			}
			got, err := accounts.List()[0].Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if got.CookieValue != c.want {
				t.Errorf("stored %s, want %s", got.CookieValue, c.want)
			}
			if left, _ := filepath.Glob(filepath.Join(accounts.List()[0].Dir, ".import-*")); len(left) > 0 {
				t.Errorf("left behind %v", left)
			}
		})
	}
}

func TestImportReplacesAnUnreadableSession(t *testing.T) {
	accounts := open(t)
	if err := os.WriteFile(accounts.List()[0].Store.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := accounts.Import(context.Background(), accounts.List()[0], session.New("new.b.c.d.e"), false, renewAs("1")); err != nil {
		t.Fatal(err)
	}
}
