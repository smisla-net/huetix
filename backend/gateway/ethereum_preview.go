package gateway

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
)

type ethPreviewKey struct {
	project, trade, method, recipient, raw string
	created, expires                       int64 // immutable UTC milliseconds
}
type ethPreviewCandidate struct {
	key   ethPreviewKey
	fence int64
}
type ethPreviewSnapshot struct {
	at      time.Time
	matched map[ethPreviewKey]bool
}
type ethBuyerPreview struct {
	last atomic.Pointer[ethNativePreviewSnapshot]
}

func (s *ethPreviewSnapshot) confirming(o orderhttp.TRONInvoice) bool {
	return s != nil && time.Since(s.at) < 30*time.Second && s.matched[ethPreviewKey{o.ProjectID, o.TradeID, o.Method, o.RecipientHex, o.Raw, o.CreatedAt.UnixMilli(), o.ExpiresAt.UnixMilli()}]
}

type ethTokenPreviewSnapshot struct {
	ethPreviewSnapshot
	epochs map[string]string // exact generations used for the eligible watch query
}

type ethTokenBuyerPreview struct {
	last atomic.Pointer[ethTokenPreviewSnapshot]
}

func (rt *ethRuntime) confirmingTokenPreview(o orderhttp.TRONInvoice) bool {
	s := rt.buyerPreview.last.Load()
	if s == nil {
		return false
	}
	// Even if a read started before revocation publishes later, or the
	// source is requalified before the next preview, the old observation
	// cannot reopen this advisory. No buyer query or RPC is added.
	epoch := rt.tokenEpoch(o.Method)
	return epoch != "" && s.epochs[o.Method] == epoch && s.confirming(o)
}

const previewOrdersSQL = `SELECT o.project_id,o.trade_id,o.method,o.eth_recipient_hex,trunc(o.payable_raw)::text,o.created_at,o.expires_at,o.eth_start_height
 FROM huetix_m0.orders o JOIN huetix_m0.eth_scan_watch w ON w.method=o.method AND w.recipient_hex=o.eth_recipient_hex
 WHERE o.eth_typed AND o.method IN ('usdt.erc20','usdc.erc20') AND o.status IN ('waiting','expired')
 AND o.expires_at > now()-interval '30 minutes' AND NOT w.held
 AND w.checked_epoch <> '' AND w.checked_epoch = CASE o.method WHEN 'usdt.erc20' THEN $1 ELSE $2 END
` + previewEligible

const previewEligible = ` AND w.checked_at BETWEEN now()-interval '60 seconds' AND now()+interval '5 seconds'
 AND NOT EXISTS (SELECT 1 FROM huetix_m0.orders x WHERE x.eth_typed AND x.method=o.method AND x.trade_id<>o.trade_id
 AND x.eth_recipient_hex=o.eth_recipient_hex AND x.payable_raw=o.payable_raw AND x.created_at<o.expires_at AND x.expires_at>o.created_at)
 LIMIT 65`

func (rt *ethRuntime) readPreviewCandidates(ctx context.Context, query string, args ...any) ([]ethPreviewCandidate, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	rows, e := rt.db.QueryContext(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var cs []ethPreviewCandidate
	for rows.Next() {
		var c ethPreviewCandidate
		var a, b time.Time
		k := &c.key
		if e = rows.Scan(&k.project, &k.trade, &k.method, &k.recipient, &k.raw, &a, &b, &c.fence); e != nil {
			return nil, e
		}
		k.created, k.expires = a.UnixMilli(), b.UnixMilli()
		cs = append(cs, c)
	}
	return cs, rows.Err()
}

type ethObserver interface {
	ObserveRecent(context.Context, int64, []ethsource.Scope) ([]ethsource.Observation, error)
}

func (rt *ethRuntime) previewOnce(ctx context.Context) (err error) {
	var snap *ethTokenPreviewSnapshot
	defer func() { rt.buyerPreview.last.Store(snap) }() // source errors/reorg/overflow retract, do not latch
	if !rt.cfg.TokenBuyerPreview {
		return nil
	}
	src, ok := rt.source.(ethObserver)
	if !ok {
		return nil
	}
	epochs := map[string]string{ethrail.USDT: rt.tokenEpoch(ethrail.USDT)}
	if rt.cfg.USDC {
		epochs[ethrail.USDC] = rt.tokenEpoch(ethrail.USDC)
	}
	cs, e := rt.readPreviewCandidates(ctx, previewOrdersSQL, epochs[ethrail.USDT], epochs[ethrail.USDC])
	if e != nil || len(cs) == 0 || len(cs) > 64 {
		return e
	}
	floor := cs[0].fence
	var scopes []ethsource.Scope
	seen := map[ethsource.Scope]bool{}
	for _, c := range cs {
		t, _ := ethrail.Lookup(c.key.method)
		scope := ethsource.Scope{Contract: t.Contract, Recipient: c.key.recipient}
		if !seen[scope] {
			scopes = append(scopes, scope)
			seen[scope] = true
		}
		floor = min(floor, c.fence)
	}
	obs, e := src.ObserveRecent(ctx, floor, scopes)
	if e != nil {
		return e
	}
	matched := map[ethPreviewKey]bool{}
	for _, v := range obs {
		t, ok := ethrail.Contract(v.Contract)
		if !ok {
			continue
		}
		for _, c := range cs {
			k := c.key
			if k.method == t.Method && k.recipient == v.Recipient && k.raw == v.Raw && v.Height > c.fence && time.Unix(v.Time, 0).UnixMilli() >= k.created && time.Unix(v.Time, 0).UnixMilli() < k.expires {
				matched[k] = true
			}
		}
	}
	snap = &ethTokenPreviewSnapshot{ethPreviewSnapshot{time.Now(), matched}, epochs}
	return nil
}
func (rt *ethRuntime) runBuyerPreview(ctx context.Context) {
	defer rt.buyerPreview.last.Store(nil)
	for ctx.Err() == nil {
		pass, cancel := context.WithTimeout(ctx, 9*time.Second)
		e := rt.previewOnce(pass)
		cancel()
		pause := max(10*time.Second, ethsource.RetryAfter(e))
		if e != nil && pause < 30*time.Second {
			pause = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}
