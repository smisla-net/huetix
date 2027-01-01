package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

// The ordinary native rail has one top-level transaction, not a token log.
// Only a verified saved inbox row backed by the existing finalized block
// and receipt checks can explain a booking. Its native event key has no
// log ordinal and must not be exposed. A current watch, preview or RPC
// response is not authority for what was already booked. Bind the outbox
// to the exact immutable callback version and destination used at freeze.
const ethereumNativeInvoiceDiagnosticsSQL = `
SELECT o.trade_id,o.method,
  CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp() THEN 'expired' ELSE o.status END,
  o.created_at,o.expires_at,e.trade_id IS NOT NULL,b.event_id IS NOT NULL,r.paid_event_id IS NOT NULL,
  i.block_time,d.state,d.attempts,d.due_at,d.last_error,d.delivered_at,false
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
LEFT JOIN huetix_m0.eth_native_inbox i
  ON (i.tx_id,i.method,i.recipient_hex,i.amount_raw)=(e.eth_native_tx_id,e.eth_native_method,e.eth_native_recipient,e.eth_native_raw)
  AND e.project_id=o.project_id AND e.eth_native_verified
  AND (i.method,i.recipient_hex,i.amount_raw)=(o.method,o.eth_recipient_hex,o.payable_raw)
  AND i.verified AND i.disposition='verified' AND i.reason=''
  AND i.tx_type IN (0,1,2) AND i.gas_limit=21000 AND i.gas_used=21000
  AND i.sender<>i.recipient_hex AND i.amount_raw>0 AND i.tx_index>=0
  AND i.block_time BETWEEN 1 AND 253402300799 AND i.block_number>o.eth_start_height
  AND e.event_id=$4||':'||i.tx_id||':native_transfer'
LEFT JOIN huetix_m0.eth_native_dispositions r
  ON r.tx_id=i.tx_id AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND r.disposition='booked'
LEFT JOIN huetix_m0.callback_versions v
  ON (v.project_id,v.version,v.eth_profile)=(o.project_id,o.callback_version,o.eth_callback_profile)
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND ` + legacyCallbackVersionDestination + `
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.eth_typed AND o.method=$3
  AND o.eth_callback_profile='epusdt-ethereum-v1'`

// Delegated reads use the same finality predicate as buyer Info while
// awaiting booking. For Paid only the exact immutable retained-value proof
// behind this particular booking may supply inclusion. A later held watch,
// expired qualification or source outage cannot erase that history.
const ethereumDelegatedInvoiceDiagnosticsSQL = `
SELECT o.trade_id,o.method,
  CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp() THEN 'expired' ELSE o.status END,
  o.created_at,o.expires_at,e.trade_id IS NOT NULL,b.event_id IS NOT NULL,r.paid_event_id IS NOT NULL,
  f.block_time,d.state,d.attempts,d.due_at,d.last_error,d.delivered_at,` + ethBuyerPendingFinalizedProof + `
FROM huetix_m0.orders o
JOIN huetix_m0.eth_delegated_enrollment a
  ON (a.enrollment_id,a.project_id,a.recipient_hex)=(o.eth_delegated_enrollment_id,o.project_id,o.eth_recipient_hex)
JOIN huetix_m0.eth_delegated_watch w ON w.enrollment_id=a.enrollment_id
LEFT JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
LEFT JOIN huetix_m0.eth_delegated_positive p
  ON (p.tx_id,p.trade_id,p.project_id)=(e.eth_delegated_tx_id,e.trade_id,e.project_id)
  AND (p.project_id,p.recipient_hex,p.raw,p.pinned_code)=(o.project_id,o.eth_recipient_hex,o.payable_raw,a.pinned_code)
  AND p.post_wei-p.pre_wei=p.raw AND p.raw>0
  AND e.event_id=$4||':'||p.tx_id||':native_transfer'
LEFT JOIN huetix_m0.eth_delegated_job j ON j.tx_id=p.tx_id AND j.state='positive'
LEFT JOIN huetix_m0.eth_delegated_fact f
  ON (f.tx_id,f.trade_id,f.project_id,f.recipient_hex,f.raw)=(j.tx_id,p.trade_id,p.project_id,p.recipient_hex,p.raw)
  AND f.enrollment_id=a.enrollment_id AND p.gas_used<=f.gas_limit
  AND f.block_number>greatest(o.eth_start_height,w.start_height) AND f.block_number<=f.finalized_height
  AND f.block_time BETWEEN 1 AND 253402300799 AND f.block_time<=f.finalized_time
LEFT JOIN huetix_m0.eth_delegated_disposition r
  ON r.tx_id=f.tx_id AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND r.disposition='booked'
LEFT JOIN huetix_m0.callback_versions v
  ON (v.project_id,v.version,v.eth_profile)=(o.project_id,o.callback_version,o.eth_callback_profile)
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND ` + legacyCallbackVersionDestination + `
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.eth_typed AND o.method=$3
  AND o.eth_callback_profile='epusdt-ethereum-v1' AND o.eth_delegated_enrollment_id IS NOT NULL`

// ReadInvoiceDiagnostics preserves the token reader on V14/V15 and opens
// native on V16+ and its separate delegated evidence only on V17+.
// The caller authorizes and rechecks the exact project. Neither issuance
// nor readiness opens a new authorization path.
func (s *EthereumStore) ReadInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	result, err := s.ReadTokenInvoiceDiagnostics(ctx, project, trade)
	if !errors.Is(err, ErrMissing) || s == nil || !s.Native || project == "" || trade == "" {
		return result, err
	}
	return s.readNativeInvoiceDiagnostics(ctx, project, trade)
}

func (s *EthereumStore) readNativeInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	query := ethereumNativeInvoiceDiagnosticsSQL
	if s.DelegatedSchema {
		// V17 introduced a different source and proof authority. A tagged
		// invoice must never look like an unobserved ordinary invoice.
		query += " AND o.eth_delegated_enrollment_id IS NULL UNION ALL " + ethereumDelegatedInvoiceDiagnosticsSQL
	}
	var o InvoiceDiagnostics
	var effect, outbox, booked bool
	var seconds, attempts sql.NullInt64
	var due, ack sql.NullTime
	var state, lastError sql.NullString
	query, err := invoiceCallbackV2Query(ctx, s.DB, query, legacyCallbackVersionDestination)
	if err != nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	err = s.DB.QueryRowContext(ctx, query, project, trade, ethrail.Native, ethrail.Network).
		Scan(&o.TradeID, &o.Method, &o.PaymentState, &o.IssuedAt, &o.ExpiresAt, &effect, &outbox, &booked,
			&seconds, &state, &attempts, &due, &lastError, &ack, &o.NetworkConfirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if err != nil || o.TradeID != trade || o.Method != ethrail.Native ||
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
	o.Callback, err = readInvoiceCallbackDiagnostics("", state, attempts, due, lastError, ack)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	return o, nil
}
