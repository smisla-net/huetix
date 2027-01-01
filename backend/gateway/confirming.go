package gateway

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

const (
	buyerConfirmationPoll         = 8 * time.Second
	buyerConfirmationQueryTimeout = time.Second
	buyerConfirmationLimit        = 128
)

var errConfirmationCapacity = errors.New("provisional confirmation capacity exceeded")

// Check only the bounded set of currently actionable invoices. Even a legacy
// Paid/Expired/Cancelled order can make a shared coordinate ambiguous for this
// window. An overlap suppresses the hint; it does not change either invoice.
const buyerConfirmationCandidatesSQL = `
WITH active AS MATERIALIZED (
 SELECT trade_id, recipient, payable_raw, start_height, created_at, expires_at, amount_policy
 FROM huetix_m0.orders
 WHERE status='waiting' AND chain_id=$1 AND token_contract=$2
   AND start_height>0 AND amount_policy IN ($3,$4)
   AND created_at<=statement_timestamp() AND expires_at>statement_timestamp()
 LIMIT $5
)
SELECT a.trade_id,a.recipient,trunc(a.payable_raw)::text,a.start_height,a.created_at,a.expires_at,a.amount_policy,
 NOT EXISTS (
   SELECT 1 FROM huetix_m0.orders other
   WHERE other.chain_id=$1 AND other.token_contract=$2 AND other.recipient=a.recipient
     AND other.payable_raw=a.payable_raw AND other.trade_id<>a.trade_id
     AND other.created_at<a.expires_at AND other.expires_at>a.created_at
 )
FROM active a`

func buyerConfirmationCandidates(ctx context.Context, db *sql.DB) ([]scanner.ConfirmationCandidate, error) {
	rows, err := db.QueryContext(ctx, buyerConfirmationCandidatesSQL,
		orderstore.ChainID, orderstore.TokenContract, orderstore.AmountPolicy, settlement.LegacyPolicy, buyerConfirmationLimit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []scanner.ConfirmationCandidate
	n := 0
	for rows.Next() {
		n++
		if n > buyerConfirmationLimit {
			return nil, errConfirmationCapacity
		}
		var c scanner.ConfirmationCandidate
		var policy string
		var unambiguous bool
		if err := rows.Scan(&c.TradeID, &c.Recipient, &c.RawAmount, &c.StartHeight, &c.CreatedAt, &c.ExpiresAt, &policy, &unambiguous); err != nil {
			return nil, err
		}
		if unambiguous {
			c.LegacyWholeSecond = policy == settlement.LegacyPolicy
			candidates = append(candidates, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidates, nil
}

// The checkout endpoint sees only this cache. The ticker below owns database
// candidate lookup and bounded RPC, regardless of open browser tabs.
func (w *Workers) buyerConfirming(order orderstore.Order) bool {
	if w.scanner == nil || order.Status != "waiting" || order.ChainID != orderstore.ChainID ||
		order.TokenContract != orderstore.TokenContract || order.StartHeight <= 0 ||
		(order.AmountPolicy != orderstore.AmountPolicy && order.AmountPolicy != settlement.LegacyPolicy) {
		return false
	}
	return w.scanner.IsConfirming(scanner.ConfirmationCandidate{
		TradeID: order.TradeID, Recipient: order.Recipient, RawAmount: order.PayableRaw,
		StartHeight: uint64(order.StartHeight), CreatedAt: order.CreatedAt, ExpiresAt: order.ExpiresAt,
		LegacyWholeSecond: order.AmountPolicy == settlement.LegacyPolicy,
	})
}

func (w *Workers) runBuyerConfirmations(ctx context.Context) {
	defer w.scanner.ClearConfirmations()
	ticker := time.NewTicker(buyerConfirmationPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			status := w.scanner.Status()
			if !sourceQualificationReady(status) || status.Finalized == 0 || status.LastCheck.IsZero() || time.Since(status.LastCheck) > sourceStatusTTL ||
				status.Error != "" || status.GapReason != "" || status.Lag > sourceReadyLag {
				w.scanner.ClearConfirmations()
				continue
			}
			query, cancel := context.WithTimeout(ctx, buyerConfirmationQueryTimeout)
			candidates, err := buyerConfirmationCandidates(query, w.db)
			cancel()
			if err != nil || len(candidates) == 0 {
				w.scanner.ClearConfirmations()
				continue
			}
			if err := w.scanner.ObserveConfirming(ctx, candidates); err != nil {
				w.scanner.ClearConfirmations()
			}
		}
	}
}
