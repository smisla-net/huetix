package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

// Each proof is an exact durable key lookup. In particular two logs in one
// transaction are separate evidence. The job can be pending during an audit
// but must still retain the original verified set's time, digest and window.
// Current watch/source health and transient audit attempts prove nothing
// about an already booked invoice. No address, transaction, body or secret
// is selected into the projection.
const tronInvoiceDiagnosticsSQL = `
SELECT o.trade_id,o.method,
  CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp() THEN 'expired' ELSE o.status END,
  o.created_at,o.expires_at,e.trade_id IS NOT NULL,b.event_id IS NOT NULL,r.paid_event_id IS NOT NULL,
  i.block_time_ms,j.tx_id IS NOT NULL,
  EXISTS (SELECT FROM huetix_m0.tron_scan_incidents x
    WHERE (x.method,x.recipient_hex,x.tx_id)=(i.method,i.recipient_hex,i.tx_id)),
  d.state,d.attempts,d.due_at,d.last_error,d.delivered_at
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
LEFT JOIN huetix_m0.tron_inbox i
  ON (i.network,i.tx_id,i.event_kind,i.event_index)=(e.tron_network,e.tron_tx_id,e.tron_event_kind,e.tron_event_index)
  AND (e.project_id,i.network,i.method,i.recipient_hex,i.amount_raw)=(o.project_id,$3,o.method,o.tron_recipient_hex,o.payable_raw)
  AND (e.tron_method,e.tron_recipient_hex,e.tron_raw)=(i.method,i.recipient_hex,i.amount_raw)
  AND e.event_id=i.network||':'||i.tx_id||':'||i.event_kind||':'||i.event_index::text
  AND i.source_profile='trongrid-account-solidified-v1' AND i.amount_raw>0
  AND i.block_time_ms BETWEEN 1 AND 253402300799999 AND i.block_number>o.tron_start_height
  AND ((o.method=$4 AND i.event_kind='trc20_log') OR (o.method=$5 AND i.event_kind='native_transfer' AND i.event_index=0))
LEFT JOIN huetix_m0.tron_receipt_jobs j ON (j.method,j.recipient_hex,j.tx_id)=(i.method,i.recipient_hex,i.tx_id)
  AND j.state IN ('verified','pending') AND pg_catalog.isfinite(j.checked_at)
  AND j.reason='' AND pg_catalog.octet_length(j.result_hash)=32
  AND j.result_hash<>pg_catalog.decode(pg_catalog.repeat('00',32),'hex')
  AND j.check_time_ms=i.block_time_ms AND j.windows @> i.block_time_ms
LEFT JOIN huetix_m0.tron_dispositions r
  ON (r.network,r.tx_id,r.event_kind,r.event_index)=(i.network,i.tx_id,i.event_kind,i.event_index)
  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id) AND r.disposition='booked'
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND ` + legacyCallbackVersion + `
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.tron_typed AND o.method IN ($4,$5)`

// ReadInvoiceDiagnostics requires the mounted stock TRON (V13+) store, not a
// configured source or enabled issuance. The caller authorizes and rechecks
// the exact project. A saved retry/ACK is not a proof of merchant credit.
func (s *TRONStore) ReadInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	if project == "" || trade == "" {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if s == nil || s.DB == nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	var o InvoiceDiagnostics
	var effect, outbox, booked, receipt, incident bool
	var ms, attempts sql.NullInt64
	var due, ack sql.NullTime
	var state, lastError sql.NullString
	query, err := invoiceCallbackV2Query(ctx, s.DB, tronInvoiceDiagnosticsSQL, legacyCallbackVersion)
	if err != nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	err = s.DB.QueryRowContext(ctx, query, project, trade, tronrail.Network, tronrail.USDT, tronrail.TRX).
		Scan(&o.TradeID, &o.Method, &o.PaymentState, &o.IssuedAt, &o.ExpiresAt, &effect, &outbox, &booked,
			&ms, &receipt, &incident, &state, &attempts, &due, &lastError, &ack)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if err != nil || o.TradeID != trade || (o.Method != tronrail.USDT && o.Method != tronrail.TRX) ||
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
		if !effect || !outbox || !booked || !receipt || !ms.Valid {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
	default:
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	included := time.UnixMilli(ms.Int64).UTC()
	if included.Before(o.IssuedAt) || !included.Before(o.ExpiresAt) {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o.BookingRecorded = true
	if !incident {
		o.InclusionAt = &included
	}
	// Stock TRON event IDs contain the transaction ID and log ordinal.
	o.Callback, err = readInvoiceCallbackDiagnostics("", state, attempts, due, lastError, ack)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	return o, nil
}
