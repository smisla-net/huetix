package bnbsource

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// PreviewHit has none of the finalized evidence/cursor types. It is for a
// short-lived buyer hint only. An empty result means nothing about a payment.
type PreviewHit struct {
	Height, Timestamp uint64
	RawAmount         string
}

// Preview samples at most one latest full block and one matching receipt.
// No state, beneficiary records, historical reads, retries or RPC failover.
func (c *Client) Preview(ctx context.Context, amounts map[string]bool) (PreviewHit, error) {
	if ctx == nil || c == nil || c.rpc == nil || c.grossRecipient == "" || len(amounts) == 0 || len(amounts) > 16 {
		return PreviewHit{}, ErrLimit
	}
	ctx, done := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer done()
	r, err := sampleNativePreview(ctx, c.rpc, time.Now, func(ev Event) bool { return ev.Recipient == c.grossRecipient && amounts[ev.RawAmount] })
	return r.hit, err
}

const previewSampleRPCMax = 11
const previewBudgetBytes = 1 << 20

var errPreviewSample = errors.New("native BNB preview sample inconclusive")

type sampleResult struct {
	hit                    PreviewHit
	before, at, after, txs uint64
	receipt, eligible      bool
	calls, full, bytes     int
}
type sampleRPC struct {
	bytes       int
	rpc         RPC
	calls, full int
}

func (s *sampleRPC) Call(ctx context.Context, m string, p []any) (json.RawMessage, error) {
	if s.calls >= previewSampleRPCMax {
		return nil, ErrLimit
	}
	if m == "eth_getBlockByNumber" && len(p) == 2 && p[1] == true {
		if s.full != 0 {
			return nil, ErrLimit
		}
		s.full++
	}
	s.calls++
	remaining := previewBudgetBytes - s.bytes
	if remaining <= 0 {
		return nil, ErrLimit
	}
	maxWire := 64 << 10
	if m == "eth_getBlockByNumber" && len(p) == 2 && p[1] == true {
		maxWire = 512 << 10
	}
	if maxWire > remaining {
		maxWire = remaining
	}
	if h, ok := s.rpc.(*httpRPC); ok {
		return h.callWithBudget(ctx, m, p, int64(maxWire), &s.bytes)
	}
	raw, err := s.rpc.Call(ctx, m, p)
	s.bytes += len(raw)
	if len(raw) > maxWire {
		return nil, ErrLimit
	}
	return raw, err
}

// Sample exactly one recent block; only fetch corroboration for a plausibly matching direct transaction.
// "eligible" refers only to an included yet unfinalized sample, never payment
// intent, checkout, recipient admission or even an existing Huetix order.
func sampleNativePreview(ctx context.Context, rpc RPC, now func() time.Time, match func(Event) bool) (out sampleResult, err error) {
	s := &sampleRPC{rpc: rpc}
	c := NewVerifier(s)
	defer func() { out.calls = s.calls; out.full = s.full; out.bytes = s.bytes }()
	raw, err := c.call(ctx, "eth_getBlockByNumber", "latest", true)
	if err != nil {
		return out, err
	}
	m, ok := object(raw)
	if !ok {
		return out, ErrEvidence
	}
	h, err := headerFields(m)
	if err != nil {
		return out, err
	}
	out.at = h.Height
	var candidate Event
	var kind uint64
	seen := make(map[string]bool)
	actual, err := visitArray(m["transactions"], 1024, func(i uint64, v json.RawMessage) error {
		e, empty, err := parseTransaction(v, h, i)
		if err != nil || seen[e.TxHash] {
			return ErrEvidence
		}
		seen[e.TxHash] = true
		if !empty || e.RawAmount == "0" || e.Recipient == e.Sender || grossAddress(e.Recipient) == "" || !match(e) {
			return nil
		}
		k, supported, err := grossTxKind(v, e)
		if err != nil {
			return err
		}
		if supported {
			if candidate.TxHash != "" {
				return ErrLimit
			}
			candidate = e
			kind = k
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	out.txs = actual
	if candidate.TxHash == "" {
		return out, nil
	}
	b, err := c.Bound(ctx)
	if err != nil {
		return out, err
	}
	f := b.Head()
	out.before = f.Height
	if !grossHeadFresh(f, now()) {
		return out, errPreviewSample
	}
	if h.Height <= f.Height || h.Height-f.Height > 3 || !grossHeadFresh(h, now()) || h.Timestamp < f.Timestamp {
		return out, errPreviewSample
	}
	// Establish ancestry to the original pinned final; reject any inconsistency.
	branch := map[uint64]Header{f.Height: f, h.Height: h}
	child := h
	for child.Height > f.Height+1 {
		p, e := c.header(ctx, numberedTag(child.Height-1))
		if e != nil {
			return out, e
		}
		if p.Height != child.Height-1 || p.Hash != child.ParentHash || p.Timestamp > child.Timestamp {
			return out, ErrEvidence
		}
		branch[p.Height] = p
		child = p
	}
	if child.ParentHash != f.Hash || child.Timestamp < f.Timestamp {
		return out, ErrEvidence
	}
	count, err := c.call(ctx, "eth_getBlockTransactionCountByHash", h.Hash)
	if err != nil {
		return out, err
	}
	n, ok := quantity64(text(count))
	if !ok || n > 1024 {
		return out, ErrLimit
	}

	if actual != n {
		return out, ErrEvidence
	}
	{
		scoped, e := NewGrossDirectVerifier(s, candidate.Recipient)
		if e != nil {
			return out, e
		}
		out.receipt, err = scoped.ordinaryReceipt(ctx, candidate, kind)
		if err != nil {
			return out, err
		}
	}
	pin, err := c.header(ctx, numberedTag(h.Height))
	if err != nil {
		return out, err
	}
	if pin != h {
		return out, ErrEvidence
	}
	f2, err := c.header(ctx, "finalized")
	if err != nil {
		return out, err
	}
	out.after = f2.Height
	if f2.Height < f.Height || f2.Timestamp < f.Timestamp || !grossHeadFresh(f2, now()) {
		return out, ErrEvidence
	}
	if f2.Height == f.Height && f2 != f {
		return out, ErrEvidence
	}
	// A later finalized sample must itself be one of the pinned ancestors.
	if ancestor, found := branch[f2.Height]; found && f2 != ancestor {
		return out, ErrEvidence
	}
	out.eligible = out.receipt && f2.Height < h.Height && branch[f2.Height] == f2 && ctx.Err() == nil && grossHeadFresh(h, now())
	if out.eligible {
		out.hit = PreviewHit{candidate.Height, candidate.Timestamp, candidate.RawAmount}
	}
	return out, nil
}
