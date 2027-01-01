package tron

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"
)

// Conservative process-local pilot budget (at most two starts per second,
// no concurrency or startup burst). It is not a claimed provider entitlement.
// Account/day or endpoint-specific limits may be stricter; honor backpressure
// and keep the durable scanner cooldown and its issuance gate.
const requestSpacing = 500 * time.Millisecond

// Per-process advisory preview budget, not the TronGrid account entitlement.
// Bounded independent from payable traffic, which never consumes these slots.
const previewWindow = 15 * time.Minute
const previewStarts = 120
const previewHTTPTimeout = 2 * time.Second

var errPreviewDeferred = errors.New("tron: optional preview deferred")

type requestPacer struct {
	gate                chan struct{}
	spacing             time.Duration
	next, coolingUntil  time.Time
	coolingStatus       int
	quotaRetryAt        atomic.Pointer[time.Time]
	previewCoolingUntil time.Time
	balanceCoolingUntil time.Time
	financialWaiters    atomic.Int32
	optionalStarts      []time.Time // protected by gate, at most previewStarts
}

func newRequestPacer(spacing time.Duration) *requestPacer {
	return &requestPacer{gate: make(chan struct{}, 1), spacing: spacing}
}

// begin is shared by every upstream call on this stock client, including
// bootstrap, both Head reads, history pages and individual receipt reads.
// It holds one slot only for the current request; cancelled waiters neither
// transmit nor reserve future slots. end must follow a successful begin.
func (p *requestPacer) begin(ctx context.Context) error {
	p.financialWaiters.Add(1)
	defer p.financialWaiters.Add(-1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case p.gate <- struct{}{}:
	}
	if e := ctx.Err(); e != nil {
		p.end()
		return e
	}
	now := time.Now()
	if now.Before(p.coolingUntil) {
		e := &HTTPError{Status: p.coolingStatus, RetryAfter: p.coolingUntil.Sub(now)}
		p.end()
		return e
	}
	if now.Before(p.next) {
		t := time.NewTimer(p.next.Sub(now))
		defer t.Stop()
		select {
		case <-ctx.Done():
			p.end()
			return ctx.Err()
		case <-t.C:
		}
	}
	if e := ctx.Err(); e != nil {
		p.end()
		return e
	}
	p.next = time.Now().Add(p.spacing)
	return nil
}

// Optional traffic never queues ahead of settlement or holds the gate while
// waiting for spacing. An already-started request still shares the one-flight
// transport, but its own HTTP deadline bounds that unavoidable delay.
func (p *requestPacer) beginPreview(ctx context.Context) error {
	return p.beginOptional(ctx, false)
}

func (p *requestPacer) beginOptional(ctx context.Context, balance bool) error {
	for {
		if e := ctx.Err(); e != nil {
			return e
		}
		if p.financialWaiters.Load() != 0 {
			return errPreviewDeferred
		}
		select {
		case p.gate <- struct{}{}:
		default:
			return errPreviewDeferred
		}
		if e := ctx.Err(); e != nil {
			p.end()
			return e
		}
		if p.financialWaiters.Load() != 0 {
			p.end()
			return errPreviewDeferred
		}
		now := time.Now()
		if now.Before(p.coolingUntil) {
			e := &HTTPError{Status: p.coolingStatus, RetryAfter: p.coolingUntil.Sub(now)}
			p.end()
			return e
		}
		optionalHold := p.previewCoolingUntil
		if balance {
			optionalHold = p.balanceCoolingUntil
		}
		if now.Before(optionalHold) {
			e := &HTTPError{Status: http.StatusServiceUnavailable, RetryAfter: optionalHold.Sub(now)}
			p.end()
			return e
		}
		cutoff := now.Add(-previewWindow)
		expired := 0
		for expired < len(p.optionalStarts) && !p.optionalStarts[expired].After(cutoff) {
			expired++
		}
		if expired > 0 {
			copy(p.optionalStarts, p.optionalStarts[expired:])
			p.optionalStarts = p.optionalStarts[:len(p.optionalStarts)-expired]
		}
		if len(p.optionalStarts) >= previewStarts {
			p.end()
			return errPreviewDeferred
		}
		if d := p.next.Sub(now); d > 0 {
			p.end()
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
			continue
		}
		p.optionalStarts = append(p.optionalStarts, now)
		p.next = now.Add(p.spacing)
		return nil
	}
}

func (p *requestPacer) end() { <-p.gate }

// pause runs while the current request still holds the gate; even if the
// other caller already passed its DB read, it cannot send an extra request
// before the durable scanner cooldown is recorded. Don't sleep while holding
// a DB scanner lease for a long Retry-After; report backpressure immediately.
func (p *requestPacer) pause(e *HTTPError) {
	if d := e.RetryDelay(); d > 0 {
		p.coolingUntil = time.Now().Add(d)
		p.coolingStatus = e.Status
		if e.Status == http.StatusTooManyRequests {
			deadline := p.coolingUntil
			p.quotaRetryAt.Store(&deadline)
		}
	}
}

// pauseFullNodePreview runs under the same gate as pause, but never delays
// the independent financial read paths. Preview also skips its history query.
func (p *requestPacer) pauseFullNodePreview(d time.Duration) {
	if d > 0 {
		p.previewCoolingUntil = time.Now().Add(d)
	}
}

// pauseBalance honors account-endpoint backpressure for this optional read.
// Only an actual 429 from this endpoint can fence financial requests.
func (p *requestPacer) pauseBalance(d time.Duration) {
	if d > 0 {
		p.balanceCoolingUntil = time.Now().Add(d)
	}
}
