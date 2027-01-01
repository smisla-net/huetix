package orderstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

// This query needs the stock TON v7 catalog, including the generated receiving
// account. No amount/memo search or RPC is performed. Each evidence join uses
// the unique order ID or exact receiving transaction identity; column values
// containing payment or callback secrets are not selected. The globally
// unique effect lookup detects a mismatched project as inconsistent; its
// data cannot reach the projection without the authorized project match.
const tonInvoiceDiagnosticsSQL = `
SELECT o.trade_id,o.method,
       CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp() THEN 'expired' ELSE o.status END,
       o.created_at,o.expires_at,e.trade_id IS NOT NULL,b.event_id IS NOT NULL,r.paid_event_id IS NOT NULL,
       i.tx_at,i.incident,d.state,d.attempts,d.due_at,d.last_error,d.delivered_at
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
LEFT JOIN huetix_m0.ton_inbox i ON (i.network,i.account_raw,i.tx_hash)=(e.ton_network,e.ton_account_raw,e.ton_tx_hash)
  AND (e.project_id,i.network,i.account_raw,i.method)=(o.project_id,$3,o.ton_receiving_account,o.method)
  AND e.event_id=i.network||':'||i.account_raw||':'||pg_catalog.encode(i.tx_hash,'hex')
  AND o.amount_policy='ton-invoice-exact-v1'
  AND i.review='' AND i.memo=pg_catalog.convert_to(o.ton_memo,'UTF8')
  AND i.raw_amount=o.payable_raw AND i.raw_amount>0 AND i.lt>o.ton_start_lt
  AND pg_catalog.isfinite(i.tx_at) AND i.tx_at>=o.created_at AND i.tx_at<o.expires_at
  AND ((o.method=$4 AND i.account_raw=o.ton_owner_raw AND i.mode IN ($6,$7))
    OR (o.method=$5 AND i.mode='jetton_internal_transfer'
        AND (i.jetton_owner_raw,i.jetton_master_raw)=(o.ton_owner_raw,o.ton_jetton_master_raw)
        AND i.jetton_master_raw='0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe'
        AND pg_catalog.octet_length(i.jetton_code_hash)=32 AND i.jetton_verified_mc IS NOT NULL))
LEFT JOIN huetix_m0.ton_dispositions r ON (r.network,r.account_raw,r.tx_hash)=(i.network,i.account_raw,i.tx_hash)
  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id) AND r.disposition='booked'
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND ` + legacyCallbackVersion + `
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.method IN ($4,$5)`

// ReadTONInvoiceDiagnostics shows durable facts already attributed to this
// invoice; a pending chain transfer is not inferred. Current watcher
// readiness is unrelated to historical booking and delivery. Callers must
// authorize and recheck the exact project before returning the result.
func (s *Store) ReadTONInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	if project == "" || trade == "" {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if s == nil || s.DB == nil || !s.TONCatalog {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	var o InvoiceDiagnostics
	var effect, outbox, booked bool
	var included, due, ack sql.NullTime
	var incident sql.NullBool
	var state, lastError sql.NullString
	var attempts sql.NullInt64
	query, err := invoiceCallbackV2Query(ctx, s.DB, tonInvoiceDiagnosticsSQL, legacyCallbackVersion)
	if err != nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	err = s.DB.QueryRowContext(ctx, query, project, trade, TONNetwork,
		TONNativeMethod, TONUSDTMethod, tonsource.NativeActive, tonsource.NativeUninit).
		Scan(&o.TradeID, &o.Method, &o.PaymentState, &o.IssuedAt, &o.ExpiresAt, &effect, &outbox, &booked,
			&included, &incident, &state, &attempts, &due, &lastError, &ack)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if err != nil || o.TradeID != trade || (o.Method != TONNativeMethod && o.Method != TONUSDTMethod) ||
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
		if !effect || !outbox || !booked || !included.Valid || !incident.Valid {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
	default:
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o.BookingRecorded = true
	if !incident.Bool {
		t := included.Time.UTC()
		o.InclusionAt = &t
	}
	o.Callback, err = readInvoiceCallbackDiagnostics("", state, attempts, due, lastError, ack)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	return o, nil
}
