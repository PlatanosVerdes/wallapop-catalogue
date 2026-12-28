// Package account maps each Wallapop account to its folder and session.
package account

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/letgo"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
)

var validName = regexp.MustCompile(`^[\p{L}\p{N}_-]+$`)

type Account struct {
	// Name is the one in the settings, which names the folder.
	Name     string
	Dir      string
	Store    *session.Store
	LetGo    *letgo.List
	Settings *settings.Store
}

// Label is what people read: the profile's name once known. A single unnamed account needs none.
func (a *Account) Label() string {
	if a.Name == "" {
		return ""
	}
	if sess := a.Store.Current(); sess != nil && sess.Nickname != "" {
		return sess.Nickname
	}
	return a.Name
}

// Open keeps the first account at the root of the data folder, where a single account has always been.
func Open(dataDir string, names []string) ([]*Account, error) {
	if len(names) == 0 {
		names = []string{""}
	}
	seen := map[string]bool{}
	var accounts []*Account
	for i, name := range names {
		if name != "" && !validName.MatchString(name) {
			return nil, fmt.Errorf("account name %q: only letters, digits, - and _", name)
		}
		if seen[strings.ToLower(name)] {
			return nil, fmt.Errorf("account %q is listed twice", name)
		}
		seen[strings.ToLower(name)] = true

		dir := dataDir
		if i > 0 {
			dir = filepath.Join(dataDir, name)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		accounts = append(accounts, &Account{
			Name: name, Dir: dir, Store: session.NewStore(dir), LetGo: letgo.Open(dir), Settings: settings.Open(dir),
		})
	}
	return accounts, nil
}

// Pick takes an empty name only when there is a single account to mean.
func Pick(accounts []*Account, name string) (*Account, error) {
	if name == "" && len(accounts) == 1 {
		return accounts[0], nil
	}
	var names []string
	for _, a := range accounts {
		if name != "" && strings.EqualFold(a.Name, name) {
			return a, nil
		}
		names = append(names, a.Name)
	}
	if name == "" {
		return nil, fmt.Errorf("say which account with --account: %s", strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("no account %q, there is: %s", name, strings.Join(names, ", "))
}

var ErrOtherUser = errors.New("that session belongs to another Wallapop user")

// Import renews the session apart from the stored one, which is replaced only when the new one
// works and belongs to the same user.
func Import(ctx context.Context, accounts []*Account, target *Account, sess *session.Session, replace bool,
	renew func(context.Context, *session.Store) error) error {
	dir, err := os.MkdirTemp(target.Dir, ".import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	trial := session.NewStore(dir)
	if err := trial.Save(sess); err != nil {
		return err
	}
	if err := renew(ctx, trial); err != nil {
		return fmt.Errorf("not stored, it cannot mint a token: %w", err)
	}
	fresh := trial.Current()

	for _, a := range accounts {
		stored, err := a.Store.Load()
		if errors.Is(err, session.ErrMissing) {
			continue
		}
		if err != nil {
			if a == target {
				continue
			}
			return err
		}
		if a != target && stored.UserID != "" && stored.UserID == fresh.UserID {
			return fmt.Errorf("not stored: %w, the one of %s", ErrOtherUser, a.Label())
		}
		if a == target && !replace && stored.UserID != "" && stored.UserID != fresh.UserID {
			return fmt.Errorf("not stored: %w (%s, this account is %s); --replace accepts it", ErrOtherUser, fresh.UserID, stored.UserID)
		}
	}
	return target.Store.Save(fresh)
}
