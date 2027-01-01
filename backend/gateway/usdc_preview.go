package gateway

import (
	"context"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// Explicit operator opt-in only. OFF consumes none of the mounted
// USDC provider's settlement allowance and does not query PG for previews.
func (r *usdcRuntime) enablePreview() {
	r.source.EnableUSDCPreviewPriority()
	r.preview = scanner.NewUSDCConfirmationLane(r.source, r.previewStatus)
}

// Only the USDC lane's own successful, caught-up watch is authoritative
// for a provisional USDC observation. The USDT RPC/cursor is unrelated.
func (r *usdcRuntime) previewStatus(addresses []string) scanner.Status {
	w := r.observation
	if w == nil || r.fence == nil || len(addresses) == 0 {
		return scanner.Status{}
	}
	for _, address := range addresses {
		if r.fence.Blocked(address) {
			return scanner.Status{}
		}
	}
	w.readyMu.RLock()
	defer w.readyMu.RUnlock()
	v := &w.readyView
	checked := v.at
	for _, address := range addresses {
		p, ok := w.readyProofLocked(address)
		if !ok || p.checkpoint != v.head {
			return scanner.Status{}
		}
		if p.at.Before(checked) {
			checked = p.at
		}
	}
	return scanner.Status{Finalized: v.head.Height, Cursor: v.head.Height, SourceGeneration: v.generation, LastCheck: checked}
}

func (r *usdcRuntime) buyerConfirming(o usdcstore.Invoice) bool {
	if r.preview == nil || o.Status != "waiting" && o.Status != "expired" || o.Method != usdcstore.Method || o.Contract != usdcstore.Contract || o.ChainID != 56 || o.AmountPolicy != usdcstore.AmountPolicy || o.Decimals != usdcstore.Decimals || o.CallbackProfile != usdcstore.CallbackProfile || o.StartHeight <= 0 {
		return false
	}
	return r.preview.IsConfirming(scanner.ConfirmationCandidate{TradeID: o.TradeID, Recipient: o.Recipient, RawAmount: o.RawAmount, StartHeight: uint64(o.StartHeight), CreatedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt})
}

// Only an already published, unambiguous invoice for the exact durable
// USDC watch may be previewed. The short read grace is not a payment grace:
// sameInvoiceEvent still checks inclusion strictly before original expiry.
const usdcPreviewSQL = `
WITH active AS MATERIALIZED (
 SELECT o.trade_id,o.recipient,o.payable_raw,o.start_height,o.created_at,o.expires_at
 FROM huetix_m0.orders o JOIN huetix_m0.usdc_scan_cursors w USING (project_id,recipient)
 WHERE o.status IN ('waiting','expired') AND o.method=$1 AND o.chain_id=56 AND o.token_contract=$2
 AND o.amount_policy=$3 AND o.usdc_callback_profile=$4 AND o.start_height>0 AND w.checked AND NOT w.incident
 AND o.created_at<=statement_timestamp() AND o.expires_at>statement_timestamp()-$5::integer*interval '1 second'
 LIMIT $6
)
SELECT a.trade_id,a.recipient,trunc(a.payable_raw)::text,a.start_height,a.created_at,a.expires_at,NOT EXISTS (
 SELECT FROM huetix_m0.orders o WHERE o.chain_id=56 AND o.token_contract=$2 AND o.recipient=a.recipient
 AND o.payable_raw=a.payable_raw AND o.trade_id<>a.trade_id AND o.created_at<a.expires_at AND o.expires_at>a.created_at
) FROM active a`

func (r *usdcRuntime) previewCandidates(ctx context.Context) ([]scanner.ConfirmationCandidate, error) {
	rows, err := r.db.QueryContext(ctx, usdcPreviewSQL, usdcstore.Method, usdcstore.Contract, usdcstore.AmountPolicy, usdcstore.CallbackProfile, int(scanner.USDCPreviewGrace/time.Second), buyerConfirmationLimit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scanner.ConfirmationCandidate
	for n := 0; rows.Next(); n++ {
		if n == buyerConfirmationLimit {
			return nil, errConfirmationCapacity
		}
		var c scanner.ConfirmationCandidate
		var unique bool
		if err = rows.Scan(&c.TradeID, &c.Recipient, &c.RawAmount, &c.StartHeight, &c.CreatedAt, &c.ExpiresAt, &unique); err != nil {
			return nil, err
		}
		if unique && r.previewStatus([]string{c.Recipient}).Finalized > 0 {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// Do not add optional RPC traffic while *any* durable USDC watch is
// catching up, even if that watch has no open invoices or is owned by
// another project. This read uses the same bounded cohort proof as the
// stock scheduling decision. A failure/oversize/out-of-date proof closes
// the optional lane without changing the durable loop or its cadence.
func (r *usdcRuntime) previewCaughtUp(ctx context.Context) bool {
	w := r.observation
	w.readyMu.RLock()
	head, checked, generation := w.readyView.head, w.readyView.at, w.readyView.generation
	w.readyMu.RUnlock()
	if since := time.Since(checked); head.Height == 0 || since < 0 || since > 6*time.Second {
		return false
	}
	if !usdcCaughtUpForSchedule(ctx, r.db, head) {
		return false
	}
	w.readyMu.RLock()
	defer w.readyMu.RUnlock()
	return w.readyView.generation == generation && w.readyView.head == head && time.Since(w.readyView.at) <= 6*time.Second
}

// Give known settlement obligations priority even at an exact, fresh cursor.
// After a restart or permit eviction, an unresolved staged event needs its
// own RPC verification. Do not spend the shared quota on advisory evidence
// while such a payment may need it. A read failure/timeout skips only preview.
func (r *usdcRuntime) previewSettlementIdle(ctx context.Context) bool {
	if r.previewDebt {
		// Even when no specific held scope may proceed, the pre-existing
		// global exact-head cohort proof in previewPass is still required.
		return r.fence != nil && USDCPreviewDebtIdle(ctx, r.db, r.fence.Skip())
	}
	check, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	var pending bool
	err := r.db.QueryRowContext(check, `SELECT EXISTS (
 SELECT FROM huetix_m0.usdc_inbox u JOIN huetix_m0.usdc_scan_cursors w USING(project_id,recipient)
 WHERE u.contract=$1 AND NOT u.incident AND NOT w.incident
 AND NOT EXISTS(SELECT FROM huetix_m0.settlement_results o JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
   WHERE (o.chain_id,o.tx_hash,o.ordinal)=(u.chain_id,u.tx_hash,u.ordinal) AND i.contract=$1))`, usdcstore.Contract).Scan(&pending)
	return err == nil && check.Err() == nil && !pending
}

func (r *usdcRuntime) previewPass(ctx context.Context) error {
	q, cancel := context.WithTimeout(ctx, buyerConfirmationQueryTimeout)
	defer cancel()
	cs, err := r.previewCandidates(q)
	if err != nil || len(cs) == 0 || !r.previewCaughtUp(q) || !r.previewSettlementIdle(q) {
		r.preview.Clear()
		return err
	}
	cancel()
	if err := r.preview.Observe(ctx, cs); err != nil {
		r.preview.Clear()
		return err
	}
	return nil
}

func (r *usdcRuntime) runPreview(ctx context.Context) {
	defer r.preview.Clear()
	ticker := time.NewTicker(buyerConfirmationPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = r.previewPass(ctx)
		}
	}
}
