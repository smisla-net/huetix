package ethdelegated

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

type testQueue struct {
	jobs     []Claim
	recorded []Completion
	stale    bool
}

func (q *testQueue) Claim(_ context.Context, _ time.Duration) (Claim, bool, error) {
	if len(q.jobs) == 0 {
		return Claim{}, false, nil
	}
	c := q.jobs[0]
	q.jobs = q.jobs[1:]
	return c, true, nil
}
func (q *testQueue) Complete(_ context.Context, _ Claim, c Completion) (bool, error) {
	if q.stale {
		return false, nil
	}
	q.recorded = append(q.recorded, c)
	return true, nil
}

type testSource func(context.Context, ethnative.Event) (*ethnative.DelegatedNetCredit, error)

func (f testSource) ProveDelegatedTransfer(c context.Context, _ ethsource.Header, t ethnative.Event, _ string) (*ethnative.DelegatedNetCredit, error) {
	return f(c, t)
}
func makeClaim(id string) Claim {
	return Claim{Tx: ethnative.Event{TxHash: id, Raw: "1500", GasLimit: 25000}, LeaseEpoch: 1, Attempts: 1}
}

func TestDelegatedWorkerRetryDoesNotBlockNextProject(t *testing.T) {
	q := &testQueue{jobs: []Claim{makeClaim("A"), makeClaim("B"), makeClaim("reverted"), makeClaim("outside"), makeClaim("beneficiary"), makeClaim("inconsistent")}}
	w, e := NewWorker(q, testSource(func(_ context.Context, ev ethnative.Event) (*ethnative.DelegatedNetCredit, error) {
		switch ev.TxHash {
		case "A":
			return nil, ethsource.ErrUnavailable
		case "reverted":
			return nil, ethnative.ErrDelegatedReceiptReverted
		case "outside":
			return nil, nil
		case "beneficiary":
			return nil, ethnative.ErrDelegatedFeeRecipient
		case "inconsistent":
			return &ethnative.DelegatedNetCredit{PreWei: "100", PostWei: "1599", GasUsed: 21200}, nil
		}
		return &ethnative.DelegatedNetCredit{PreWei: "100", PostWei: "1600", GasUsed: 21200}, nil
	}), "fixed_source")
	if e != nil {
		t.Fatal(e)
	}
	now := time.Unix(1800000000, 0)
	w.now = func() time.Time { return now }
	for range 6 {
		ok, e := w.Step(context.Background())
		if e != nil || !ok {
			t.Fatalf("work %t %v", ok, e)
		}
	}
	for i, want := range []Outcome{Retry, Positive, Reverted, Outside, FeeRecipient, Retry} {
		c := q.recorded[i]
		if c.Outcome != want || (c.Proof != nil) != (want == Positive) {
			t.Fatalf("outcome %d %+v", i, c)
		}
	}
	if !q.recorded[0].RetryAt.Equal(now.Add(5 * time.Second)) {
		t.Fatal("wrong retry window")
	}
}

func TestDelegatedWorkerFencesStaleAndRespectsRateLimit(t *testing.T) {
	q := &testQueue{jobs: []Claim{makeClaim("rate"), makeClaim("stale"), makeClaim("shutdown")}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, e := NewWorker(q, testSource(func(_ context.Context, ev ethnative.Event) (*ethnative.DelegatedNetCredit, error) {
		if ev.TxHash == "rate" {
			return nil, ethsource.ErrRateLimit
		}
		if ev.TxHash == "shutdown" {
			cancel()
			return nil, nil
		}
		return &ethnative.DelegatedNetCredit{PreWei: "100", PostWei: "1600", GasUsed: 21200}, nil
	}), "fixed_source")
	if e != nil {
		t.Fatal(e)
	}
	now := time.Unix(1800000000, 0)
	w.now = func() time.Time { return now }
	if ok, e := w.Step(ctx); !ok || e != nil || len(q.recorded) != 1 || q.recorded[0].Category != "source_rate_limited" {
		t.Fatalf("rate: %t %v", ok, e)
	}
	if ok, e := w.Step(ctx); ok || e != nil || len(q.jobs) != 2 {
		t.Fatalf("source not cooled: %t %v", ok, e)
	}
	now = now.Add(16 * time.Second)
	q.stale = true
	if ok, e := w.Step(ctx); ok || e != nil || len(q.recorded) != 1 {
		t.Fatalf("completed stale result: %t %v", ok, e)
	}
	if ok, e := w.Step(ctx); ok || !errors.Is(e, context.Canceled) || len(q.recorded) != 1 {
		t.Fatalf("shutdown: %t %v", ok, e)
	}
}
