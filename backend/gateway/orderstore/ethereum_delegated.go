package orderstore

import (
	"context"
	"database/sql"
)

// EthereumNativeRoute is a runtime-produced admission snapshot, never buyer
// input. An empty enrollment ID and an allowed route select the pre-existing
// stock native path. A stale/missing configured delegated route must be denied,
// never silently handed to the ordinary native path.
type EthereumNativeRoute struct {
	EnrollmentID                                             string
	LatestHeight, FinalizedHeight, LatestTime, FinalizedTime int64
	PendingLimit                                             int
}

func (route EthereumNativeRoute) validDelegated() bool {
	return route.EnrollmentID != "" && len(route.EnrollmentID) <= 128 &&
		route.FinalizedHeight > 0 && route.LatestHeight >= route.FinalizedHeight &&
		route.FinalizedTime > 0 && route.LatestTime >= route.FinalizedTime &&
		route.PendingLimit >= 1 && route.PendingLimit <= 4096
}

// Keep the owner hint and locked Create on the same watch and proof backlog
// predicates. Only Create pins the previously locked callback version.
const delegatedWatchSelect = `
SELECT r.recipient_display
FROM huetix_m0.eth_delegated_enrollment e
JOIN huetix_m0.eth_delegated_watch w ON w.enrollment_id=e.enrollment_id
JOIN huetix_m0.eth_recipients r ON (r.project_id,r.recipient_hex)=(e.project_id,e.recipient_hex)
JOIN huetix_m0.projects p ON p.id=e.project_id
JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.eth_callback_version) AND c.eth_profile='epusdt-ethereum-v1'
JOIN huetix_m0.callback_versions live ON (live.project_id,live.version)=(p.id,p.callback_version)
 AND (live.destination,live.signing_key)=(c.destination,c.signing_key)`

const delegatedWatchFresh = `
 AND p.current_eth_recipient=e.recipient_hex AND NOT w.held
 AND w.checked_at BETWEEN clock_timestamp()-interval '60 seconds' AND clock_timestamp()+interval '5 seconds'
 AND $5::bigint-w.cursor_height BETWEEN 0 AND 2
 AND $6::bigint BETWEEN extract(epoch FROM clock_timestamp())-1800 AND extract(epoch FROM clock_timestamp())+5
 AND $7::bigint BETWEEN extract(epoch FROM clock_timestamp())-60 AND extract(epoch FROM clock_timestamp())+5`

const delegatedPendingCount = `SELECT count(*) FROM (
 SELECT 1 FROM huetix_m0.eth_delegated_order d
 JOIN huetix_m0.eth_delegated_fact f USING(trade_id)
 JOIN huetix_m0.eth_delegated_job j USING(tx_id)
 WHERE d.enrollment_id=$1 AND (
  j.state IN ('due','leased') OR (j.state='positive' AND NOT EXISTS(
   SELECT 1 FROM huetix_m0.eth_delegated_disposition x WHERE x.tx_id=j.tx_id))
 )`

// DurableReadyForOwner takes one non-locking snapshot. It cannot reserve funds or
// authorize Create. A failed read only withholds this method's positive hint.
func (route EthereumNativeRoute) DurableReadyForOwner(ctx context.Context, db *sql.DB, project, recipient string) bool {
	if db == nil || !route.validDelegated() {
		return false
	}
	const query = `SELECT EXISTS(` + delegatedWatchSelect + `
WHERE (e.enrollment_id,e.project_id,e.recipient_hex)=($1,$2,$3)` + delegatedWatchFresh + `
 AND (` + delegatedPendingCount + ` LIMIT $4) pending) < $4)`
	var ready bool
	err := db.QueryRowContext(ctx, query, route.EnrollmentID, project, recipient, route.PendingLimit,
		route.FinalizedHeight, route.FinalizedTime, route.LatestTime).Scan(&ready)
	return err == nil && ready
}

func readyDelegatedNativeTerms(ctx context.Context, tx *sql.Tx, project, recipient string, version int64, route EthereumNativeRoute) (string, error) {
	if !route.validDelegated() {
		return "", ErrPaymentNotReady
	}
	var display string
	// Project is already locked. Keeping this exact watch locked through the
	// marker+reservation commit makes the creation boundary race-free with
	// atomic discovery. Existing scanner and issuance scopes are untouched.
	err := tx.QueryRowContext(ctx, delegatedWatchSelect+`
WHERE (e.enrollment_id,e.project_id,e.recipient_hex,c.version)=($1,$2,$3,$4)`+delegatedWatchFresh+`
FOR UPDATE OF w`, route.EnrollmentID, project, recipient, version, route.FinalizedHeight, route.FinalizedTime, route.LatestTime).Scan(&display)
	if err != nil {
		return "", err
	}
	var pending int
	err = tx.QueryRowContext(ctx, delegatedPendingCount+` LIMIT $2) pending`, route.EnrollmentID, route.PendingLimit).Scan(&pending)
	if err != nil {
		return "", err
	}
	if pending >= route.PendingLimit {
		return "", ErrPaymentNotReady
	}
	return display, nil
}
