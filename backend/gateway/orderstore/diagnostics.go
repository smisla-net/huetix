package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"
)

// InvoiceDiagnostics is an exact supported invoice snapshot, not an
// attempt log. InclusionAt is the chain's inclusion time, not when Huetix
// observed, finalized or credited the payment.
type InvoiceDiagnostics struct {
	TradeID, Method, PaymentState string
	IssuedAt, ExpiresAt           time.Time
	BookingRecorded               bool
	NetworkConfirmed              bool // Exact delegated proof awaiting booking, not a payment effect.
	InclusionAt                   *time.Time
	Callback                      *InvoiceCallbackDiagnostics
}

// ClaimCount counts durable worker claims, not network sends. A claim can be
// interrupted, and a retained failure may precede the current sending lease.
type InvoiceCallbackDiagnostics struct {
	EventID, State, LastRecordedFailure string
	ClaimCount                          *int64
	RetryDueAt, AcknowledgedAt          *time.Time
}

var invoiceDiagnosticEventID = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Each join is a primary key/unique lookup. Never search for an invoice by
// address, amount or tx hash, nor read signed payloads, keys or destinations.
const invoiceDiagnosticsSQL = `
SELECT o.trade_id, CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp()
                        THEN 'expired' ELSE o.status END,
       o.created_at,o.expires_at,e.event_id,b.event_id,r.paid_event_id,
       i.block_time,i.incident,d.state,d.attempts,d.due_at,d.last_error,d.delivered_at
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(o.project_id,o.trade_id)
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
LEFT JOIN huetix_m0.settlement_results r ON (r.chain_id,r.tx_hash,r.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND r.disposition='booked'
LEFT JOIN huetix_m0.inbox i ON (i.chain_id,i.tx_hash,i.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
  AND i.chain_id=o.chain_id AND (i.contract,i.recipient,i.raw_amount)=(o.token_contract,o.recipient,o.payable_raw)
  AND i.state='settled' AND i.block_height>=o.start_height AND i.block_time BETWEEN 1 AND 253402300798
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.method='usdt.bep20' AND o.chain_id=$3 AND o.token_contract=$4`

// ReadInvoiceDiagnostics does not call an RPC, infer a pending payment or
// authorize a project. The caller must authorize and recheck the exact project.
func (s *Store) ReadInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	return s.readInvoiceDiagnostics(ctx, project, trade, false)
}

func (s *Store) readInvoiceDiagnostics(ctx context.Context, project, trade string, usdcSchema bool) (InvoiceDiagnostics, error) {
	if project == "" || trade == "" {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if s == nil || s.DB == nil {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o := InvoiceDiagnostics{Method: "usdt.bep20"}
	var effect, outbox, booked, state, lastError sql.NullString
	var blockTime, attempts sql.NullInt64
	var incident sql.NullBool
	var due, ack sql.NullTime
	query, args := invoiceDiagnosticsSQL, []any{project, trade, ChainID, TokenContract}
	fields := []any{&o.TradeID, &o.PaymentState, &o.IssuedAt, &o.ExpiresAt, &effect, &outbox, &booked,
		&blockTime, &incident, &state, &attempts, &due, &lastError, &ack}
	if usdcSchema {
		query = bscInvoiceDiagnosticsSQL
		args = append(args, invoiceDiagnosticsUSDCContract)
		fields = append(fields, &o.Method)
	}
	err := s.DB.QueryRowContext(ctx, query, args...).Scan(fields...)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDiagnostics{}, ErrMissing
	}
	if err != nil || o.TradeID != trade || o.IssuedAt.IsZero() || !o.IssuedAt.Before(o.ExpiresAt) ||
		(o.Method != "usdt.bep20" && (!usdcSchema || o.Method != "usdc.bep20")) {
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	o.IssuedAt, o.ExpiresAt = o.IssuedAt.UTC(), o.ExpiresAt.UTC()
	switch o.PaymentState {
	case "waiting", "expired", "cancelled":
		if effect.Valid || outbox.Valid || booked.Valid {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
		return o, nil
	case "paid":
		if !effect.Valid || !invoiceDiagnosticEventID.MatchString(effect.String) ||
			!outbox.Valid || outbox.String != effect.String || !booked.Valid || booked.String != effect.String ||
			!blockTime.Valid || !incident.Valid {
			return InvoiceDiagnostics{}, ErrUnavailable
		}
	default:
		return InvoiceDiagnostics{}, ErrUnavailable
	}
	included := time.Unix(blockTime.Int64, 0).UTC()
	o.InclusionAt, err = diagnosticBSCInclusion(o.Method, o.IssuedAt, o.ExpiresAt, included, incident.Bool)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	o.BookingRecorded = true
	o.Callback, err = readInvoiceCallbackDiagnostics(effect.String, state, attempts, due, lastError, ack)
	if err != nil {
		return InvoiceDiagnostics{}, err
	}
	return o, nil
}

// eventID is the report-safe BSC identifier. TON storage uses a compound
// address and transaction key; it is deliberately not selected for the wire.
func readInvoiceCallbackDiagnostics(eventID string, state sql.NullString, attempts sql.NullInt64, due sql.NullTime, lastError sql.NullString, ack sql.NullTime) (*InvoiceCallbackDiagnostics, error) {
	callback := &InvoiceCallbackDiagnostics{EventID: eventID, State: "queued"}
	if !state.Valid {
		// The queue row may not yet have been discovered after booking.
		return callback, nil
	}
	if !attempts.Valid || attempts.Int64 < 0 || !due.Valid {
		return nil, ErrUnavailable
	}
	if lastError.Valid {
		switch lastError.String {
		case "http_rejected", "transport_error", "destination_denied":
			callback.LastRecordedFailure = lastError.String
		default:
			return nil, ErrUnavailable
		}
	}
	callback.State, callback.ClaimCount = state.String, &attempts.Int64
	switch state.String {
	case "pending":
		if attempts.Int64 != 0 || ack.Valid || lastError.Valid {
			return nil, ErrUnavailable
		}
	case "sending":
		if attempts.Int64 < 1 || ack.Valid {
			return nil, ErrUnavailable
		}
	case "retry":
		if attempts.Int64 < 1 || ack.Valid || !lastError.Valid {
			return nil, ErrUnavailable
		}
		t := due.Time.UTC()
		callback.RetryDueAt = &t
	case "delivered":
		if attempts.Int64 < 1 || !ack.Valid || ack.Time.IsZero() || lastError.Valid {
			return nil, ErrUnavailable
		}
		t := ack.Time.UTC()
		callback.State, callback.AcknowledgedAt = "acknowledged", &t
	default:
		return nil, ErrUnavailable
	}
	return callback, nil
}

// USDC must have booked inside the saved window before an incident can
// change its presentation. Exact but invalid copies cannot present Paid.
// The existing USDT incident behavior remains unchanged.
func diagnosticBSCInclusion(method string, issued, expires, included time.Time, incident bool) (*time.Time, error) {
	if (method == "usdc.bep20" || !incident) && (included.Before(issued) || !included.Before(expires)) {
		return nil, ErrUnavailable
	}
	if incident {
		return nil, nil
	}
	return &included, nil
}
