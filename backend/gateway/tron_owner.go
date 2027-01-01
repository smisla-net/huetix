package gateway

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

func (rt *tronRuntime) ownerConfig() *owner.TRONProjectConfig {
	if rt == nil {
		return nil
	}
	return &owner.TRONProjectConfig{
		Get: func(ctx context.Context, project string) (owner.TRONProjectState, error) {
			p, err := rt.projectState(ctx, project)
			if err != nil {
				return owner.TRONProjectState{}, err
			}
			state := owner.TRONProjectState{ProjectID: project, Address: p.Address.Base58, AddressHex: p.Address.Hex, CallbackCompatible: p.CallbackCompatible}
			if p.Address.Hex == "" {
				return state, nil
			}
			readAt := make(map[string]time.Time, 2)
			err = rt.observeOwnerTRONMethods(ctx, &state,
				func(ctx context.Context, method string) (bool, error) {
					now := time.Now().UTC()
					readAt[method] = now
					return rt.receivingReady(ctx, rt.db, method, p.Address.Hex, now)
				},
				func(ctx context.Context, method string) *owner.TRONScanStatus {
					return rt.ownerTRONScanStatus(ctx, method, p.Address.Hex, readAt[method])
				},
			)
			if err != nil {
				return owner.TRONProjectState{}, err
			}
			return state, nil
		},
		Set: func(ctx context.Context, tx *sql.Tx, project, address string, optIn bool) error {
			err := rt.setProjectTRON(ctx, tx, project, address, optIn)
			switch {
			case errors.Is(err, errTRONRecipientInvalid):
				return owner.ErrTRONAddressInvalid
			case errors.Is(err, errTRONRecipientTaken):
				return owner.ErrTRONAddressTaken
			case errors.Is(err, errTRONCallbackNotReady):
				return owner.ErrTRONNotReady
			default:
				return err
			}
		},
	}
}

const ownerTRONLateCheckBudget = 750 * time.Millisecond

func (rt *tronRuntime) observeOwnerTRONMethods(ctx context.Context, state *owner.TRONProjectState,
	ready func(context.Context, string) (bool, error), scanStatus func(context.Context, string) *owner.TRONScanStatus) error {
	sides := [...]struct {
		method string
		state  *owner.TRONMethodState
	}{
		{tronrail.USDT, &state.USDT}, {tronrail.TRX, &state.TRX},
	}
	for _, side := range sides {
		v := side.state
		v.IssuanceEnabled = rt.issuing(side.method)
		if rt.src == nil {
			v.Scan = &owner.TRONScanStatus{Reason: "source_not_configured"}
			continue
		}
		var err error
		if v.ReceivingReady, err = ready(ctx, side.method); err != nil {
			return err
		}
		if !v.ReceivingReady {
			// Diagnostic classification does not decide whether money can
			// be accepted. Retrying this read never calls the provider.
			v.Scan = scanStatus(ctx, side.method)
		}
		if v.IssuanceEnabled && v.ReceivingReady {
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, qErr := rt.fetchQuote(probe, side.method)
			cancel()
			v.QuoteReady = qErr == nil
		}
	}
	// A later quote can outlive the evidence for either rail. Only withdraw
	// earlier positive verdicts here, within one owner-only read budget.
	late, cancel := context.WithTimeout(ctx, ownerTRONLateCheckBudget)
	defer cancel()
	var revoked [len(sides)]bool
	for i, side := range sides {
		v := side.state
		if !v.ReceivingReady || !v.IssuanceEnabled {
			continue
		}
		current, err := false, late.Err()
		if err == nil {
			current, err = ready(late, side.method)
		}
		if err == nil && late.Err() == nil {
			if current {
				continue
			}
			revoked[i] = true
		}
		v.ReceivingReady, v.QuoteReady = false, false
	}
	// Optional reasons share the remaining budget. Neither a slow
	// diagnostic nor an error on the other rail withdraws a fresh verdict.
	for i, side := range sides {
		if revoked[i] && late.Err() == nil {
			reason := scanStatus(late, side.method)
			if late.Err() == nil {
				side.state.Scan = reason
			}
		}
	}
	return nil
}

const ownerTRONScanStatusSQL = `
SELECT CASE
 WHEN h.held OR coalesce(w.held,false) THEN 'held'
 WHEN h.last_error='provider_backoff' AND current_timestamp<h.retry_at AND isfinite(h.retry_at) THEN 'source_backoff'
 WHEN h.last_error IN ('head_unavailable','invalid_head','regressed_or_conflicting_head') THEN 'source_unavailable'
 WHEN EXISTS (SELECT FROM huetix_m0.tron_scan_tracks t
   WHERE (t.method,t.recipient_hex)=($1,$2) AND t.last_error='history_unavailable') THEN 'history_unavailable'
 WHEN EXISTS (SELECT FROM huetix_m0.tron_receipt_jobs j
   WHERE (j.method,j.recipient_hex)=($1,$2) AND j.state='pending' AND j.last_error IN ('receipt_pending','receipt_unavailable')) THEN 'receipt_pending'
 WHEN EXISTS (SELECT FROM huetix_m0.tron_scan_tracks t
   WHERE (t.method,t.recipient_hex)=($1,$2) AND t.last_error='fingerprint_cycle') THEN 'history_rechecking'
 -- Use the same sample time and strict aging threshold as Ready. A
 -- candidate can be waiting for its first receipt read without an error.
 WHEN EXISTS (SELECT FROM huetix_m0.tron_receipt_jobs j
   WHERE (j.method,j.recipient_hex)=($1,$2) AND j.state='pending'
     AND j.last_error='' AND j.first_seen<$3::timestamptz-interval '90 seconds') THEN 'receipt_pending'
 ELSE 'verification_pending'
 END,
 CASE WHEN NOT h.held AND NOT coalesce(w.held,false) AND h.last_error='provider_backoff'
   AND current_timestamp<h.retry_at AND isfinite(h.retry_at) THEN h.retry_at END
FROM huetix_m0.tron_scan_health h
LEFT JOIN huetix_m0.tron_scan_watch w ON (w.method,w.recipient_hex)=($1,$2)
WHERE h.singleton`

// Only the fixed reason and optional retry floor leave PostgreSQL. A stale
// or racing snapshot must never suggest a successful reconnect. The caller
// has already selected the exact owner's recipient, and only the shared
// singleton state and that method/recipient's own tracks can be read here.
func (rt *tronRuntime) ownerTRONScanStatus(ctx context.Context, method, recipient string, readAt time.Time) *owner.TRONScanStatus {
	var reason string
	var retry sql.NullTime
	if err := rt.db.QueryRowContext(ctx, ownerTRONScanStatusSQL, method, recipient, readAt).Scan(&reason, &retry); err != nil {
		return nil
	}
	status := &owner.TRONScanStatus{Reason: reason}
	if retry.Valid {
		value := retry.Time.UTC()
		if value.Year() < 1 || value.Year() > 9999 {
			return nil
		}
		status.RetryNotBefore = &value
	}
	return status
}
