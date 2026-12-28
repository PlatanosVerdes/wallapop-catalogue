// Package account maps each Wallapop account to its folder and session.
package account

import (
	"context"
	"sync"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/letgo"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
)

type Account struct {
	// Name never changes and is never given to another account. It names the folder.
	Name     string
	Dir      string
	Store    *session.Store
	LetGo    *letgo.List
	Settings *settings.Store

	mu      sync.Mutex
	uses    int
	closing bool
	// idle is closed once nothing uses an account being removed, and life ends when its removal starts.
	idle chan struct{}
	life context.Context
	end  context.CancelFunc
}

func newAccount(name, dir string) *Account {
	a := &Account{Name: name, Dir: dir, Store: session.NewStore(dir), LetGo: letgo.Open(dir), Settings: settings.Open(dir)}
	a.reopen()
	return a
}

// Use keeps the account from being removed until done is called. It answers false once a removal started.
func (a *Account) Use() (done func(), ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing {
		return nil, false
	}
	a.uses++
	return a.release, true
}

// Extend is Use for work that goes on from other work: it also holds a removal that is already waiting.
func (a *Account) Extend() (done func(), ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing && a.uses == 0 {
		return nil, false
	}
	a.uses++
	return a.release, true
}

func (a *Account) release() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.uses--
	if a.closing && a.uses == 0 {
		close(a.idle)
	}
}

// Within answers a context that also ends when the removal of the account starts.
func (a *Account) Within(ctx context.Context) (context.Context, context.CancelFunc) {
	a.mu.Lock()
	life := a.life
	a.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(life, cancel)
	return ctx, func() { stop(); cancel() }
}

func (a *Account) isClosing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closing
}

func (a *Account) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closing, a.idle = true, make(chan struct{})
	if a.uses == 0 {
		close(a.idle)
	}
	a.end()
}

func (a *Account) reopen() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closing = false
	a.life, a.end = context.WithCancel(context.Background())
}
