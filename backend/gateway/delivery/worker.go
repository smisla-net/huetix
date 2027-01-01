package delivery

import (
	"context"
	"errors"
	"time"
)

var ErrLease = errors.New("callback_lease_invalid")

// ClaimDue must durably lease one due row (including expired leases) before
// returning; Finish must compare the event AND opaque lease token. DB clock
// owns lease expiry/retry times. Neither operation updates payment status.
type Lease struct {
	local          bool // verified by the PostgreSQL queue, never taken from a request
	EventID, Token string
	Attempt        int
	Message        Message
}
type Queue interface {
	ClaimDue(context.Context, time.Duration) (Lease, bool, error)
	Finish(context.Context, Lease, Result, time.Duration) error
}
type Sender interface {
	Send(context.Context, Message) Result
}
type Worker struct {
	Queue  Queue
	Sender Sender
}

func delay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 10 {
		attempt = 10
	}
	d := time.Second << uint(attempt-1)
	if d > 5*time.Minute {
		return 5 * time.Minute
	}
	return d
}

// Step attempts at most one frozen message. A lost ACK or failed Finish may
// repeat the exact same message; the merchant's durable credit must dedup it.
func (w Worker) Step(ctx context.Context) (bool, error) {
	if w.Queue == nil || w.Sender == nil {
		return false, ErrLease
	}
	l, ok, err := w.Queue.ClaimDue(ctx, 30*time.Second)
	if err != nil || !ok {
		return false, err
	}
	if l.EventID == "" || l.Token == "" || l.Attempt < 1 || l.Message.ProjectID == "" || l.Message.TradeID == "" || len(l.Message.Body) == 0 || len(l.Message.Body) > 4096 {
		return false, ErrLease
	}
	// For a local demo the committed order is already visible in Workspace.
	// Finish records consumption with the same lease fence, without HTTP.
	if l.local {
		return true, w.Queue.Finish(ctx, l, ACK, 0)
	}
	outcome := w.Sender.Send(ctx, l.Message)
	if outcome != ACK && outcome != TransportFailure && outcome != Rejected && outcome != PolicyFailure {
		return true, ErrLease
	}
	if outcome == ACK {
		// The sender already accepted the final HTTP 200. Shutdown may
		// cancel new claims and I/O, not this one fenced receipt write.
		ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		return true, w.Queue.Finish(ackCtx, l, ACK, 0)
	}
	return true, w.Queue.Finish(ctx, l, outcome, delay(l.Attempt))
}
func (w Worker) Run(ctx context.Context, onError func(error)) {
	for ctx.Err() == nil {
		worked, err := w.Step(ctx)
		if err != nil && onError != nil {
			onError(errors.New("callback_queue_unavailable"))
		}
		if worked && err == nil {
			continue
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
