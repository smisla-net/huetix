package bnbstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

// This marker is emitted only before any publication attempt. It retains the
// public not-ready meaning and is never produced after an INSERT or COMMIT.
var errNativeProofRefresh = fmt.Errorf("%w: native proof may be refreshing", orderstore.ErrPaymentNotReady)

func classifyNativeProofError(err error) error {
	if errors.Is(err, orderstore.ErrPaymentNotReady) {
		return errNativeProofRefresh
	}
	return err
}

const nativeProofRecheck = 1500 * time.Millisecond

// A quote can span the start of another scan. Include the actual quote time
// in one workspace deadline, leaving room for final SQL and readback under
// the 18s request limit. Each phase can wait once, after rollback only.
type nativeProofBudget struct {
	deadline time.Time
	rechecks int
	quoted   bool
}

func newNativeProofBudget(workspace bool) nativeProofBudget {
	if workspace {
		return nativeProofBudget{deadline: time.Now().Add(15 * time.Second), rechecks: 2}
	}
	return nativeProofBudget{rechecks: 1}
}

// Only preflight needs to leave six seconds for the price provider. A quote
// that outlives the first proof can use the rest of the original deadline to
// await the captured scan. It gets one allocation recheck and no new quote.
func (b *nativeProofBudget) quoteReceived() {
	b.quoted = true
	b.rechecks = min(b.rechecks, 1)
}

func (b nativeProofBudget) remaining() time.Duration {
	if b.rechecks == 0 {
		return 0
	}
	if b.deadline.IsZero() {
		return nativeProofRecheck
	}
	if b.quoted {
		return time.Until(b.deadline)
	}
	return min(9*time.Second, time.Until(b.deadline))
}

func (b *nativeProofBudget) retry(ctx context.Context, refresh func(context.Context) bool, err error) (context.Context, context.CancelFunc) {
	left := b.remaining()
	if left <= 0 || refresh == nil || !errors.Is(err, errNativeProofRefresh) || ctx.Err() != nil {
		return nil, nil
	}
	b.rechecks--
	until := time.Now().Add(left)
	if !b.deadline.IsZero() && until.After(b.deadline) {
		until = b.deadline
	}
	wait, done := context.WithDeadline(ctx, until)
	if !refresh(wait) || wait.Err() != nil {
		done()
		return nil, nil
	}
	if b.deadline.IsZero() {
		return wait, done
	}
	done()
	return context.WithTimeout(ctx, nativeProofRecheck)
}
