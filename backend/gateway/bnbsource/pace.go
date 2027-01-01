package bnbsource

import (
	"context"
	"sync"
	"time"
)

// rpcPaceGate spaces local admission without accumulating burst credits.
// It is shared by reads on one HTTP lane, including optional preview.
type rpcPaceGate struct {
	mu             sync.Mutex
	next           time.Time
	interval       time.Duration // configured before publication; zero preserves stock
	blockReadsOnly bool
}

const MaxPacedReadsPerSecond = 12 // code bound, not a provider entitlement

func (p *rpcPaceGate) admit(ctx context.Context, method string) bool {
	if p.interval == 0 || (p.blockReadsOnly && (method == "eth_getCode" || method == "eth_getTransactionReceipt")) {
		return ctx.Err() == nil
	}
	for ctx.Err() == nil {
		p.mu.Lock()
		now := time.Now()
		wait := p.next.Sub(now)
		if wait <= 0 {
			p.next = now.Add(p.interval)
			p.mu.Unlock()
			return ctx.Err() == nil
		}
		p.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return false
}

func NewPacedGrossDirectClient(endpoint, recipient string, rps int) (*Client, error) {
	if rps < 0 || rps > MaxPacedReadsPerSecond {
		return nil, ErrLimit
	}
	c, err := NewGrossDirectClient(endpoint, recipient)
	if err != nil || rps == 0 {
		return c, err
	}
	// Ceiling by one ns so fractional spacing never exceeds the requested rate.
	c.rpc.(*httpRPC).pace.interval = time.Duration((int64(time.Second) + int64(rps) - 1) / int64(rps))
	return c, nil
}
