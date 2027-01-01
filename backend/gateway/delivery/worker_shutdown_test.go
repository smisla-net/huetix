package delivery

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// Stop after classification, before the worker can persist the result.
type stopAfterResponse struct {
	Sender
	stop context.CancelFunc
}

func (s stopAfterResponse) Send(ctx context.Context, m Message) Result {
	r := s.Sender.Send(ctx, m)
	s.stop()
	return r
}

type shutdownProbe struct {
	t         *testing.T
	lease     Lease
	outcome   Result
	finishErr error
	calls     [3]int
}

func (p *shutdownProbe) ClaimDue(ctx context.Context, _ time.Duration) (Lease, bool, error) {
	p.calls[0]++
	return p.lease, true, ctx.Err()
}

func (p *shutdownProbe) Send(ctx context.Context, msg Message) Result {
	p.calls[1]++
	if ctx.Err() != nil || !reflect.DeepEqual(msg, p.lease.Message) {
		p.t.Fatal("send did not receive the original message on a live context")
	}
	return p.outcome
}

func (p *shutdownProbe) Finish(ctx context.Context, l Lease, outcome Result, wait time.Duration) error {
	p.calls[2]++
	if !reflect.DeepEqual(l, p.lease) || outcome != p.outcome {
		p.t.Fatal("receipt changed the lease or outcome")
	}
	if outcome != ACK {
		if ctx.Err() != context.Canceled || wait != delay(l.Attempt) {
			p.t.Fatal("non-ACK detached or changed backoff")
		}
		return ctx.Err()
	}
	deadline, ok := ctx.Deadline()
	if left := time.Until(deadline); ctx.Err() != nil || !ok || left <= 0 || left > 3*time.Second || wait != 0 {
		p.t.Fatal("ACK was not given a bounded live finalization context")
	}
	return p.finishErr
}

func TestShutdownAfterCallbackClassification(t *testing.T) {
	for _, tc := range []struct {
		result    Result
		finishErr error
		wantErr   error
		finishes  int
	}{
		{ACK, nil, nil, 1},
		{ACK, ErrLease, ErrLease, 1},
		{ACK, errQueue, errQueue, 1},
		{TransportFailure, nil, context.Canceled, 1},
		{Rejected, nil, context.Canceled, 1},
		{PolicyFailure, nil, context.Canceled, 1},
		{Result("unknown"), nil, ErrLease, 0},
	} {
		ctx, stop := context.WithCancel(context.Background())
		p := &shutdownProbe{t: t, outcome: tc.result, finishErr: tc.finishErr,
			lease: Lease{EventID: "event", Token: "lease", Attempt: 3,
				Message: Message{ProjectID: "A", TradeID: "trade", Body: []byte("signed")}}}
		w := Worker{Queue: p, Sender: stopAfterResponse{p, stop}}
		worked, err := w.Step(ctx)
		stopped := ctx.Err() == context.Canceled
		stop()
		if !worked || !stopped || !errors.Is(err, tc.wantErr) || p.calls != [3]int{1, 1, tc.finishes} {
			t.Fatalf("outcome %q: worked=%t stopped=%t err=%v calls=%v", tc.result, worked, stopped, err, p.calls)
		}
	}
}
