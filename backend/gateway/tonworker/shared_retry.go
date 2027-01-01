package tonworker

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// The stock default path does not configure this gate. An explicitly mounted
// budget must be assigned to a provider quota scope, not derived from
// its endpoint, key, TON account or proof profile. It does not fence writers.
type sharedRetryBudget [16]byte

type sharedRetryStore interface {
	LoadRemaining(context.Context, sharedRetryBudget) (time.Duration, error)
	// ExtendRemaining must atomically keep the later deadline for this budget
	// and report its remaining delay in the store's clock after the write.
	ExtendRemaining(context.Context, sharedRetryBudget, time.Duration) (time.Duration, error)
}

type sharedRetryGate struct {
	budget sharedRetryBudget
	store  sharedRetryStore
}

const sharedRetryStoreBudget = 750 * time.Millisecond
const maxSharedRetryDelay = 24 * time.Hour // the maximum stock Retry-After hint

var (
	errSharedRetryReadUnknown  = errors.New("TON shared Retry-After read unavailable")
	errSharedRetryWriteUnknown = errors.New("TON shared Retry-After write unconfirmed")
)

func newWithSharedRetry(db *sql.DB, source Source, budget sharedRetryBudget, store sharedRetryStore) (*Worker, error) {
	if budget == (sharedRetryBudget{}) || store == nil {
		return nil, errors.New("TON shared Retry-After configuration unavailable")
	}
	w, err := New(db, source)
	if err != nil {
		return nil, err
	}
	w.sharedRetry = &sharedRetryGate{budget: budget, store: store}
	return w, nil
}

// Caller holds w.mu. No store transaction crosses an RPC. A still-active
// local hold needs no read. Each opt-in admission with pending provider work
// then verifies the same PG authority, rather than caching it for this process.
func (w *Worker) allowSharedProvider(ctx context.Context, at time.Time) (bool, error) {
	if at.Before(w.retryAt) {
		return false, nil
	}
	g := w.sharedRetry
	if g == nil {
		return true, nil
	}
	bounded, done := context.WithTimeout(ctx, sharedRetryStoreBudget)
	defer done()
	left, err := g.store.LoadRemaining(bounded, g.budget)
	if err != nil || bounded.Err() != nil || left < 0 || left > maxSharedRetryDelay {
		// This is not a provider observation. Leave durable watch/history and
		// financial state unchanged, but no longer offer fresh TON readiness.
		w.markObserved("", false)
		return false, errSharedRetryReadUnknown
	}
	if left == 0 {
		return true, nil
	}
	w.retryAt = time.Now().Add(left)
	w.markObserved("", false)
	return false, nil
}

// Caller already applied the required stock local hold, including revoking
// process readiness. A failed/unknown write cannot undo that protection.
// This is not protection if the process dies before storage acknowledges it.
func (w *Worker) saveSharedRetry(ctx context.Context) error {
	g := w.sharedRetry
	if g == nil {
		return nil
	}
	need := time.Until(w.retryAt)
	if need <= 0 {
		return nil
	}
	bounded, done := context.WithTimeout(context.WithoutCancel(ctx), sharedRetryStoreBudget)
	defer done()
	left, err := g.store.ExtendRemaining(bounded, g.budget, need)
	now := time.Now()
	if err != nil || bounded.Err() != nil || left < 0 || left > maxSharedRetryDelay || left < w.retryAt.Sub(now) {
		return errSharedRetryWriteUnknown
	}
	if until := now.Add(left); until.After(w.retryAt) {
		w.retryAt = until
	}
	return nil
}
