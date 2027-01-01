package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

// Only the immutable inbox populated by successful finalized receipt
// verification may supply inclusion. Neither the mutable watch nor the buyer
// preview is a record of a particular booked event. Receipt ordinal is in
// the whole receipt, not the position in the block or in a filtered result.
const ethereumTokenInvoiceDiagnosticsSQL = `
SELECT o.trade_id,o.method,
  CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp() THEN 'expired' ELSE o.status END,
  o.created_at,o.expires_at,e.trade_id IS NOT NULL,b.event_id IS NOT NULL,r.paid_event_id IS NOT NULL,
  i.block_time,d.state,d.attempts,d.due_at,d.last_error,d.delivered_at
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
LEFT JOIN huetix_m0.eth_inbox i
  ON (i.network,i.tx_id,i.event_kind,i.event_index)=(e.eth_network,e.eth_tx_id,e.eth_event_kind,e.eth_event_index)
  AND (e.project_id,i.network,i.method,i.recipient_hex,i.amount_raw)=(o.project_id,$3,o.method,o.eth_recipient_hex,o.payable_raw)
  AND (e.eth_method,e.eth_recipient_hex,e.eth_raw)=(i.method,i.recipient_hex,i.amount_raw)
  AND (i.method,i.contract) IN (($4,$5),($6,$7))
  AND e.event_id=i.network||':'||i.tx_id||':'||i.event_kind||':'||i.event_index::text
  AND i.event_kind='erc20_log' AND i.event_index BETWEEN 0 AND i.log_index AND i.amount_raw>0
  AND i.block_time BETWEEN 1 AND 253402300799 AND i.block_number>o.eth_start_height
LEFT JOIN huetix_m0.eth_dispositions r
  ON (r.network,r.tx_id,r.event_kind,r.event_index)=(i.network,i.tx_id,i.event_kind,i.event_index)
  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id) AND r.disposition='booked'
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND ` + legacyCallbackVersion + `
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.eth_typed AND o.method IN ($4,$6)
  AND o.eth_callback_profile='epusdt-ethereum-v1'`

// ReadTokenInvoiceDiagnostics is available on the mounted Ethereum V14+
// catalog, without requiring issuance, a current quote or a provider. V14
// can hold USDT only; V15 adds USDC. Native has a separate evidence model.
func (s *EthereumStore) ReadTokenInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	if project == "" || trade == "" {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if s == nil || s.DB == nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	var o InvoiceDiagnostics
	var effect, outbox, booked bool
	var seconds, attempts sql.NullInt64
	var due, ack sql.NullTime
	var state, lastError sql.NullString
	query, err := invoiceCallbackV2Query(ctx, s.DB, ethereumTokenInvoiceDiagnosticsSQL, legacyCallbackVersion)
	if err != nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	err = s.DB.QueryRowContext(ctx, query, project, trade, ethrail.Network,
		ethrail.USDT, ethrail.USDTContract, ethrail.USDC, ethrail.USDCContract).
		Scan(&o.TradeID, &o.Method, &o.PaymentState, &o.IssuedAt, &o.ExpiresAt, &effect, &outbox, &booked,
			&seconds, &state, &attempts, &due, &lastError, &ack)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if err != nil || o.TradeID != trade || (o.Method != ethrail.USDT && o.Method != ethrail.USDC) ||
		o.IssuedAt.IsZero() || !o.IssuedAt.Before(o.ExpiresAt) {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o.IssuedAt, o.ExpiresAt = o.IssuedAt.UTC(), o.ExpiresAt.UTC()
	switch o.PaymentState {
	case "waiting", "expired", "cancelled":
		if effect || outbox || booked {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
		return o, nil
	case "paid":
		if !effect || !outbox || !booked || !seconds.Valid {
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
	// The compound Ethereum event ID contains the raw transaction hash.
	o.Callback, err = readInvoiceCallbackDiagnostics("", state, attempts, due, lastError, ack)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	return o, nil
}
