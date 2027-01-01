package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Native BNB has no token contract or receipt-log ordinal. Its immutable
// whole-block observation is only eligible after ordinary finalized coverage;
// the booking and frozen callback must prove the same canonical transaction.
// Read past coverage, not the mutable ready/held/probe flags or current pilot
// configuration. In particular no pending observation qualifies on its own.
const bnbInvoiceDiagnosticsSQL = `
SELECT o.trade_id,o.method,
  CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp() THEN 'expired' ELSE o.status END,
  o.created_at,o.expires_at,
  coalesce(o.bnb_typed AND o.chain_id=56 AND o.token_contract IS NULL
    AND o.bnb_recipient=o.recipient AND o.start_height>1 AND o.payable_raw>0
    AND o.bnb_callback_profile='epusdt-bsc-bnb-v1'
    AND o.amount_policy='bsc-bnb-rounded-up-reserve-v1',false),
  e.trade_id IS NOT NULL,b.event_id IS NOT NULL,r.paid_event_id IS NOT NULL,
  CASE WHEN s.singleton THEN n.block_time END,
  d.state,d.attempts,d.due_at,d.last_error,d.delivered_at
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
LEFT JOIN huetix_m0.bnb_observations n
  ON (n.chain_id,n.method,n.tx_hash)=(56,'bsc.bnb',e.bnb_tx_hash)
  AND e.bnb_typed AND e.event_id='bsc.bnb:56:'||n.tx_hash
  AND (e.project_id,e.bnb_recipient,e.bnb_raw_wei)=(o.project_id,o.bnb_recipient,o.payable_raw)
  AND (n.project_id,n.recipient,n.raw_wei)=(e.project_id,e.bnb_recipient,e.bnb_raw_wei)
  AND n.block_height>=o.start_height AND n.block_time BETWEEN 1 AND 253402300799
LEFT JOIN huetix_m0.bnb_watch w ON (w.project_id,w.recipient)=(n.project_id,n.recipient)
LEFT JOIN huetix_m0.bnb_scan_state s ON s.singleton
  AND n.block_height BETWEEN w.start_height AND s.height
  AND n.block_time BETWEEN s.initial_time AND s.block_time
  AND (n.block_height<s.height OR (n.block_hash,n.block_time)=(s.block_hash,s.block_time))
LEFT JOIN huetix_m0.bnb_settlement_results r
  ON (r.chain_id,r.method,r.tx_hash,r.project_id,r.recipient,r.raw_wei)=
     (n.chain_id,n.method,n.tx_hash,n.project_id,n.recipient,n.raw_wei)
  AND (r.trade_id,r.paid_event_id)=(o.trade_id,e.event_id) AND r.disposition='booked'
LEFT JOIN huetix_m0.bnb_gross_pilot g
  ON (g.project_id,g.recipient,g.callback_version,g.callback_profile)=
     (o.project_id,o.bnb_recipient,o.callback_version,o.bnb_callback_profile)
LEFT JOIN huetix_m0.callback_versions v
  ON (v.project_id,v.version)=(g.project_id,g.callback_version)
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND ` + legacyCallbackVersionDestination + `
  AND octet_length(b.signed_body)>0
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.method='bsc.bnb'`

// ReadBNBInvoiceDiagnostics must only be mounted with the ordinary native
// schema. It projects a saved booking, not independent proof from a live RPC,
// not receipt of provisional funds, and not a merchant balance.
func (s *Store) ReadBNBInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	if project == "" || trade == "" {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if s == nil || s.DB == nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	var o InvoiceDiagnostics
	var native, effect, frozen, booked bool
	var seconds, attempts sql.NullInt64
	var due, ack sql.NullTime
	var state, lastError sql.NullString
	query, err := invoiceCallbackV2Query(ctx, s.DB, bnbInvoiceDiagnosticsSQL, legacyCallbackVersionDestination)
	if err != nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	err = s.DB.QueryRowContext(ctx, query, project, trade).
		Scan(&o.TradeID, &o.Method, &o.PaymentState, &o.IssuedAt, &o.ExpiresAt, &native, &effect, &frozen, &booked,
			&seconds, &state, &attempts, &due, &lastError, &ack)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if err != nil || !native || o.TradeID != trade || o.Method != "bsc.bnb" ||
		o.IssuedAt.IsZero() || !o.IssuedAt.Before(o.ExpiresAt) {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o.IssuedAt, o.ExpiresAt = o.IssuedAt.UTC(), o.ExpiresAt.UTC()
	switch o.PaymentState {
	case "waiting", "expired", "cancelled":
		if effect || frozen || booked || seconds.Valid {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
		return o, nil
	case "paid":
		if !effect || !frozen || !booked || !seconds.Valid {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
	default:
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	included := time.Unix(seconds.Int64, 0).UTC()
	if included.Before(o.IssuedAt) || !included.Before(o.ExpiresAt) {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o.BookingRecorded, o.InclusionAt = true, &included
	// Native compound event IDs include the raw transaction hash.
	o.Callback, err = readInvoiceCallbackDiagnostics("", state, attempts, due, lastError, ack)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	return o, nil
}
