package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
)

// readLimit is how long a panel waits for what it shows.
const readLimit = 30 * time.Second

var reads atomic.Int64

// bounded stops waiting for a read at the limit, but lets it end: it may be renewing the session, and
// cutting that loses it. It runs in a lane so that a stop waits for it.
func bounded[T any](ctx context.Context, b *botState, a *account.Account, limit time.Duration, read func(context.Context) (T, error)) (T, error) {
	type answer struct {
		value T
		err   error
	}
	release, ok := a.Use()
	if !ok {
		var none T
		return none, errAccountGone
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	done := make(chan answer, 1)
	b.lanes.Do(fmt.Sprint("read ", reads.Add(1)), func() {
		defer release()
		defer cancel()
		value, err := read(ctx)
		done <- answer{value, err}
	})
	select {
	case got := <-done:
		return got.value, got.err
	case <-ctx.Done():
	}
	select {
	case got := <-done:
		return got.value, got.err
	default:
		var none T
		return none, ctx.Err()
	}
}
