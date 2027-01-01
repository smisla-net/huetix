package bnbstore

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestNativeProofRetryOnlyBeforePublication(t *testing.T) {
	in := context.Background()
	budget := newNativeProofBudget(false)
	waited := 0
	refresh := func(ctx context.Context) bool {
		waited++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 1500*time.Millisecond {
			t.Fatal("proof wait unbounded")
		}
		return true
	}
	for _, err := range []error{nil, orderstore.ErrCommitUnknown, orderstore.ErrUnavailable, orderstore.ErrPaymentNotReady, orderstore.ErrAmountCapacity} {
		if retry, _ := budget.retry(in, refresh, err); retry != nil {
			t.Fatalf("non-refresh outcome retried: %v", err)
		}
	}
	marker := classifyNativeProofError(orderstore.ErrPaymentNotReady)
	if !errors.Is(marker, orderstore.ErrPaymentNotReady) {
		t.Fatal("public readiness error code changed")
	}
	retry, done := budget.retry(in, refresh, marker)
	if retry == nil || waited != 1 {
		t.Fatal("normal refresh did not permit a bounded recheck")
	}
	done()
	if retry.Err() != context.Canceled {
		t.Fatal("recheck deadline not released")
	}
	if retry, _ = budget.retry(in, refresh, marker); retry != nil || waited != 1 {
		t.Fatal("standalone create waited a second time")
	}
	budget = newNativeProofBudget(true)
	if retry, _ = budget.retry(in, func(context.Context) bool { return false }, marker); retry != nil {
		t.Fatal("worker failure was retried")
	}
}

func TestWorkspaceProofWaitSpansQuote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
		defer cancel()
		budget := newNativeProofBudget(true)
		marker := classifyNativeProofError(orderstore.ErrPaymentNotReady)
		probe := func(remaining, delay time.Duration) {
			t.Helper()
			retry, done := budget.retry(ctx, func(wait context.Context) bool {
				deadline, ok := wait.Deadline()
				if !ok || time.Until(deadline) != remaining {
					t.Fatalf("unexpected remaining wait %s", time.Until(deadline))
				}
				time.Sleep(delay)
				return wait.Err() == nil
			}, marker)
			if retry == nil {
				t.Fatal("freshly confirmed proof could not be rechecked")
			}
			defer done()
			if deadline, ok := retry.Deadline(); !ok || time.Until(deadline) != nativeProofRecheck {
				t.Fatal("SQL recheck has no independent bounded deadline")
			}
		}
		probe(9*time.Second, 5*time.Second)
		time.Sleep(2 * time.Second) // Quote overlaps the start of a new probe.
		budget.quoteReceived()
		probe(8*time.Second, 5200*time.Millisecond)
		if budget.remaining() > 0 {
			t.Fatal("a third scan should not be eligible")
		}
		budget = newNativeProofBudget(true)
		time.Sleep(15 * time.Second)
		if budget.remaining() > 0 {
			t.Fatal("a late phase reset the per-request wait budget")
		}
	})
}

func TestWorkspaceProofWaitUsesOnlyTimeLeftAfterColdQuote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
		defer cancel()
		budget := newNativeProofBudget(true)
		start := time.Now()
		time.Sleep(4 * time.Second)
		budget.quoteReceived()
		marker := classifyNativeProofError(orderstore.ErrPaymentNotReady)
		never := func(context.Context) bool { t.Fatal("unexpected proof wait"); return true }
		for _, err := range []error{orderstore.ErrCommitUnknown, orderstore.ErrPaymentNotReady, orderstore.ErrAmountCapacity} {
			if retry, _ := budget.retry(ctx, never, err); retry != nil {
				t.Fatal("publication or capacity error was retried")
			}
		}
		retry, done := budget.retry(ctx, func(wait context.Context) bool {
			if limit, ok := wait.Deadline(); !ok || !limit.Equal(start.Add(15*time.Second)) {
				t.Fatal("quote changed the original workspace deadline")
			}
			time.Sleep(10 * time.Second)
			return wait.Err() == nil
		}, marker)
		if retry == nil {
			t.Fatal("missed a verified publication within the original request budget")
		}
		defer done()
		if limit, ok := retry.Deadline(); !ok || time.Until(limit) != nativeProofRecheck {
			t.Fatal("final SQL retry must stay bounded")
		}
		if again, _ := budget.retry(ctx, never, marker); again != nil {
			t.Fatal("unused preflight wait carried into a second allocation retry")
		}
	})
}

func TestWorkspaceProofWaitRejectsLatePublicationAfterQuote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, limit := range []time.Duration{6 * time.Second, 18 * time.Second} {
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			budget := newNativeProofBudget(true)
			time.Sleep(4 * time.Second)
			budget.quoteReceived()
			retry, _ := budget.retry(ctx, func(wait context.Context) bool {
				<-wait.Done()
				return true
			}, errNativeProofRefresh)
			cancel()
			if retry != nil || time.Since(start) != min(limit, 15*time.Second) {
				t.Fatal("late publication or parent cancellation admitted a retry")
			}
		}
	})
}

func TestWorkspaceProofWaitHonorsCallerAndPublicationBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget := newNativeProofBudget(true)
		ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
		defer cancel()
		never := func(context.Context) bool { t.Fatal("non-proof failure waited"); return true }
		for _, err := range []error{nil, orderstore.ErrCommitUnknown, orderstore.ErrUnavailable, orderstore.ErrPaymentNotReady, orderstore.ErrAmountCapacity} {
			if retry, _ := budget.retry(ctx, never, err); retry != nil {
				t.Fatal("unexpected SQL retry")
			}
		}
		start := time.Now()
		marker := classifyNativeProofError(orderstore.ErrPaymentNotReady)
		if retry, _ := budget.retry(ctx, func(wait context.Context) bool {
			<-wait.Done()
			return true
		}, marker); retry != nil || time.Since(start) != 350*time.Millisecond {
			t.Fatal("cancelled caller escaped the wait")
		}
	})
}
