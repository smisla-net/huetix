package ethnative

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

// BuyerTransfer intentionally has no financial event identity. Only the
// existing finalized Scan method can supply settlement with a verified Event.
type BuyerTransfer struct{ Recipient, Raw string }

// BuyerHeads observes the same verified chain-1 header protocol without
// changing c.pin, which belongs solely to the finalized native scanner.
// The subordinate header client is never used to scan token transfers.
func (c *Client) BuyerHeads(ctx context.Context) (ethsource.Heads, error) { return c.source.Heads(ctx) }

// BuyerBlock reads one *numbered* full block for every active packed scope,
// once; never in the HTTP handler. Payload and receipt budgets fail closed.
// Reuse exactly the native financial profile's transaction and receipt predicates,
// but never export an Event or touch any settlement pin.
func (c *Client) BuyerBlock(ctx context.Context, h ethsource.Header, recipients []string) ([]BuyerTransfer, error) {
	if h.Height <= 0 || len(recipients) == 0 || len(recipients) > 64 {
		return nil, ethsource.ErrInvalid
	}
	watch := map[string]bool{}
	for _, addr := range recipients {
		a, ok := ordinaryAddress(addr)
		if !ok {
			return nil, ethsource.ErrInvalid
		}
		watch[a] = true
	}
	parent, e := c.Header(ctx, h.Height-1)
	if e != nil {
		return nil, e
	}
	raw, e := c.request(ctx, []call{rpc(1, "eth_getBlockByNumber", numeric(h.Height), true)}, 1<<20)
	if e != nil {
		return nil, e
	}
	var b block
	if e = json.Unmarshal(raw[0], &b); e != nil || b.Transactions == nil || len(b.Transactions) >= maxBlockTx {
		return nil, ethsource.ErrEvidence
	}
	gas, ok := quantity(b.GasUsed)
	if !ok || (gas == 0) != (len(b.Transactions) == 0) {
		return nil, ethsource.ErrEvidence
	}
	actual, e := b.header(parent, h)
	if e != nil || actual != h {
		return nil, ethsource.ErrEvidence
	}
	seen := map[string]bool{}
	var candidates []Event
	for i, t := range b.Transactions {
		id, e := t.identity(h, int64(i))
		if e != nil || seen[id] || t.To == nil {
			return nil, ethsource.ErrEvidence
		}
		seen[id] = true
		if bytes.Equal(t.To, []byte("null")) {
			continue
		}
		var addr string
		if json.Unmarshal(t.To, &addr) != nil {
			return nil, ethsource.ErrEvidence
		}
		a, ok := hexFixed(addr, 20)
		if !ok {
			return nil, ethsource.ErrEvidence
		}
		if !watch[a] {
			continue
		}
		v, include, e := t.candidate(h, id, a, int64(i))
		if e != nil {
			return nil, e
		}
		if include && v.Disposition == "" {
			candidates = append(candidates, v)
		}
	}
	if len(candidates) > 2 {
		return nil, ethsource.ErrRangeLimit
	}
	var out []BuyerTransfer
	for _, v := range candidates {
		if e = c.verifyReceipt(ctx, &v); e != nil {
			return nil, e
		}
		if v.Disposition == Verified {
			out = append(out, BuyerTransfer{v.To, v.Raw})
		}
	}
	pin, e := c.Header(ctx, h.Height)
	if e != nil {
		return nil, e
	}
	if pin != h {
		return nil, ethsource.ErrEvidence
	}
	return out, nil
}
