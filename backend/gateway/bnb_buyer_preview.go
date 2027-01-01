package gateway

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

// The optional preview is an ephemeral buyer hint, independent of the money
// scanner. Only the background worker can sample the network; HTTP reads a
// single immutable atomic pointer and cannot start a sample or extend its TTL.
type bnbPreviewSource interface {
	Preview(context.Context, map[string]bool) (bnbsource.PreviewHit, error)
}
type bnbBuyerPreview struct {
	source  bnbPreviewSource
	current atomic.Pointer[bnbBuyerHint]
}
type bnbPreviewOrder struct {
	trade, project, recipient, raw, status string
	start, version                         int64
	created, expires                       time.Time
}
type bnbBuyerHint struct {
	row   bnbPreviewOrder
	until time.Time
}

func (p *bnbBuyerPreview) confirming(o bnbstore.Invoice) bool {
	if p == nil || o.Method != bnbsource.Method || o.ChainID != 56 || (o.Status != "waiting" && o.Status != "expired") || o.Terms.AmountPolicy != bnbstore.NativeAmountPolicy || o.CallbackProfile != bnbstore.NativeCallbackProfile {
		return false
	}
	h := p.current.Load()
	if h == nil || !time.Now().Before(h.until) {
		return false
	}
	k := h.row
	return k.trade == o.TradeID && k.project == o.ProjectID && k.recipient == o.Recipient && k.raw == o.Amount.PayableWei && k.start == o.StartHeight && k.version == o.CallbackVersion && k.created.Equal(o.CreatedAt) && k.expires.Equal(o.ExpiresAt)
}

// Use all statuses to test historical ambiguity, just like settlement. There
// is no match if another Paid/cancelled invoice shared this amount/window.
// The data query is local, read-only and scoped to the single approved pilot.
func (r *bnbRuntime) previewOrders(ctx context.Context) ([]bnbPreviewOrder, error) {
	p := r.pilot
	rows, err := r.db.QueryContext(ctx, `SELECT o.trade_id,o.project_id,o.bnb_recipient,trim_scale(o.payable_raw)::text,o.status,
 o.start_height,o.callback_version,o.created_at,o.expires_at FROM huetix_m0.orders o
 JOIN huetix_m0.bnb_gross_pilot g ON (g.project_id,g.recipient,g.callback_version,g.callback_profile)=(o.project_id,o.bnb_recipient,o.callback_version,o.bnb_callback_profile)
 JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(g.project_id,g.callback_version)
 WHERE (o.project_id,o.bnb_recipient,o.callback_version,g.source_digest,g.profile)=($1,$2,$3,$4,$5)
 AND o.method='bsc.bnb' AND o.chain_id=56 AND o.token_contract IS NULL AND o.amount_policy=$6 AND o.bnb_callback_profile=$7
 AND c.destination=$8 AND encode(sha256(convert_to(c.signing_key,'UTF8')),'hex')=$9
 AND o.expires_at > clock_timestamp()-interval '30 seconds' LIMIT 17`, p.Project, p.Recipient, p.CallbackVersion, p.SourceDigest, bnbsource.GrossDirectProfile, bnbstore.NativeAmountPolicy, bnbstore.NativeCallbackProfile, p.Destination, p.KeyDigest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var orders []bnbPreviewOrder
	for rows.Next() {
		var o bnbPreviewOrder
		if err := rows.Scan(&o.trade, &o.project, &o.recipient, &o.raw, &o.status, &o.start, &o.version, &o.created, &o.expires); err != nil {
			return nil, err
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(orders) > 16 {
		return nil, nil
	}
	return orders, nil
}
func matchingBNBHint(orders []bnbPreviewOrder, hit bnbsource.PreviewHit) (bnbPreviewOrder, bool) {
	var selected bnbPreviewOrder
	if hit.RawAmount == "" {
		return selected, false
	}
	at := time.Unix(int64(hit.Timestamp), 0)
	for _, o := range orders {
		if hit.RawAmount != o.raw || o.start < 1 || uint64(o.start) > hit.Height || at.Before(o.created) || !at.Before(o.expires) {
			continue
		}
		if selected.trade != "" {
			return bnbPreviewOrder{}, false
		}
		selected = o
	}
	return selected, selected.trade != "" && (selected.status == "waiting" || selected.status == "expired")
}

const (
	bnbPreviewIdlePoll      = 8 * time.Second
	bnbPreviewSpacing       = 61 * time.Second
	bnbPreviewErrorCooldown = time.Minute
	bnbPreviewHintTTL       = time.Second
)

// Keep at most 60 actual starts in every half-open hour without spending
// them in a burst. The extra second avoids locking to the 5 s buyer poll.
// Neither an idle interval nor a long process pause banks extra starts.
type bnbPreviewBudget struct{ next time.Time }

func (b *bnbPreviewBudget) ready(at time.Time) bool { return !at.Before(b.next) }
func (b *bnbPreviewBudget) allow(at time.Time) bool {
	if !b.ready(at) {
		return false
	}
	b.next = at.Add(bnbPreviewSpacing)
	return true
}
func (b *bnbPreviewBudget) pause(at time.Time, failed bool) time.Duration {
	if failed {
		retry := at.Add(bnbPreviewErrorCooldown)
		if retry.After(b.next) {
			b.next = retry
		}
	}
	if wait := b.next.Sub(at); wait > 0 {
		return wait
	}
	return bnbPreviewIdlePoll
}

func (r *bnbRuntime) runBuyerPreview(ctx context.Context) {
	var budget bnbPreviewBudget
	for ctx.Err() == nil {
		failed := r.previewPass(ctx, &budget)
		if !usdcSleep(ctx, budget.pause(time.Now(), failed)) {
			return
		}
	}
}

// Timestamp the proof before any further DB work. A slow invoice recheck
// must not extend the lifetime of an earlier provider result.
func newBNBBuyerHint(orders []bnbPreviewOrder, hit bnbsource.PreviewHit, proofAt, now time.Time) *bnbBuyerHint {
	until := proofAt.Add(bnbPreviewHintTTL)
	if now.Before(proofAt) || !now.Before(until) {
		return nil
	}
	if row, ok := matchingBNBHint(orders, hit); ok {
		return &bnbBuyerHint{row, until}
	}
	return nil
}

func (r *bnbRuntime) previewPass(ctx context.Context, budget *bnbPreviewBudget) bool {
	if !budget.ready(time.Now()) {
		return false
	}
	p := r.preview
	p.current.Store(nil)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	orders, err := r.previewOrders(ctx)
	if err != nil {
		return true
	}
	amounts := make(map[string]bool)
	for _, o := range orders {
		if o.status == "waiting" || o.status == "expired" {
			amounts[o.raw] = true
		}
	}
	if len(amounts) == 0 || !budget.allow(time.Now()) {
		return false
	}
	hit, err := p.source.Preview(ctx, amounts)
	if err != nil || ctx.Err() != nil {
		return true
	}
	if hit.RawAmount == "" {
		return false
	}
	proofAt := time.Now()
	orders, err = r.previewOrders(ctx)
	if err != nil || ctx.Err() != nil {
		return true
	}
	// Only the background proof can start the TTL; public reads cannot refresh it.
	p.current.Store(newBNBBuyerHint(orders, hit, proofAt, time.Now()))
	return false
}
