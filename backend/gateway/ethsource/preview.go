package ethsource

import (
	"context"
	"time"
)

// Observation deliberately lacks tx/log identity: it can never serve as input
// to Scan, the durable inbox, Paid, outbox or settlement.
type Observation struct {
	Contract, Recipient, Raw string
	Height, Time             int64
}

// A fresh, numbered finalized boundary. This read deliberately never sets
// c.proven: a checkout hint must not change the financial scanner's own pin.
func (c *Client) buyerFinal(ctx context.Context, head Header) (Header, error) {
	f, e := c.readHeader(ctx, "finalized")
	if e != nil {
		return Header{}, e
	}
	p, e := c.Header(ctx, f.Height)
	if e != nil {
		return Header{}, e
	}
	now := time.Now().Unix()
	if p != f || f.Time < now-1800 || f.Time > now+5 || f.Height == head.Height && f != head || f.Height < head.Height && f.Time >= head.Time || f.Height > head.Height && f.Time <= head.Time {
		return Header{}, ErrEvidence
	}
	return f, nil
}

// ObserveRecent is a bounded optional UX read from this reader's existing RPC.
// The latest pin is explicitly not stored as a financial finality proof.
func (c *Client) ObserveRecent(ctx context.Context, floor int64, scopes []Scope) ([]Observation, error) {
	f, e := makeFilter(scopes)
	if e != nil || floor < 0 {
		return nil, ErrInvalid
	}
	if e = c.chain(ctx); e != nil {
		return nil, e
	}
	head, e := c.readHeader(ctx, "latest")
	if e != nil {
		return nil, e
	}
	now := time.Now().Unix()
	if head.Time < now-60 || head.Time > now+5 {
		return nil, ErrEvidence
	}
	if head.Height <= floor {
		return nil, nil
	}
	initial, e := c.buyerFinal(ctx, head)
	if e != nil {
		return nil, e
	}
	if initial.Height >= head.Height {
		return nil, nil
	}
	// The approved DEV provider accepts 100 blocks inclusive, not 128. One
	// ancient invoice must never expand the shared filter beyond that budget.
	from := max(floor+1, initial.Height+1, head.Height-99)
	events, e := c.readTransfers(ctx, head, from, head.Height, f, 8)
	if e != nil {
		return nil, e
	}
	if len(events) == 0 {
		return nil, nil
	}
	final, e := c.buyerFinal(ctx, head)
	if e != nil {
		return nil, e
	}
	if final.Height < initial.Height || final.Height == initial.Height && final != initial || final.Height > initial.Height && final.Time <= initial.Time {
		return nil, ErrEvidence
	}
	out := make([]Observation, 0, len(events))
	for _, v := range events {
		if v.Height <= final.Height {
			continue
		}
		if v.Time <= final.Time {
			return nil, ErrEvidence
		}
		out = append(out, Observation{v.Contract, v.To, v.Raw, v.Height, v.Time})
	}
	// Re-pin the numbered head AFTER receipt and finality checks, so changes
	// during that entire evidence window invalidate the whole advisory result.
	pinned, e := c.Header(ctx, head.Height)
	if e != nil {
		return nil, e
	}
	if pinned != head {
		return nil, ErrEvidence
	}
	return out, nil
}
