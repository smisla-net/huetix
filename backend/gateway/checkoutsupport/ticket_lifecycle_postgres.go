package checkoutsupport

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"time"
)

// LifecycleV1Ready is true only for the separately admitted support profile,
// never on stock NewPostgresStore, nil or an uninitialized store.
func (s *PostgresStore) LifecycleV1Ready() bool {
	return s != nil && s.db != nil && s.lifecycleV1
}

func (s *Service) lifecycleEnabled() bool {
	store, ok := s.store.(*PostgresStore)
	return ok && store.LifecycleV1Ready()
}

const pgLifecycleOpen = `
WITH now AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at)
INSERT INTO huetix_checkout_support.ticket(project_id,trade_id,ticket_id,guest_digest,web_epoch,opened_at,expires_at,lifecycle_profile)
SELECT $1,$2,$3,$4,$6,now.at,now.at+interval '604800 seconds',3 FROM now
WHERE $5=5 AND (SELECT pg_catalog.count(*) FROM huetix_checkout_support.ticket t
    WHERE t.project_id=$1 AND t.trade_id=$2 AND t.expires_at>now.at)<$5
RETURNING opened_at`

// Refuse any stale or odd decision, different epoch or elapsed TTL also at
// the INSERT. Writers which predate this profile omit a required column.
const pgLifecycleAppend = `
INSERT INTO huetix_checkout_support.message(project_id,trade_id,ticket_id,seq,author,request_key,body,created_at,lifecycle_revision)
SELECT t.project_id,t.trade_id,t.ticket_id,$4,$5,$6,$7,$8,$10::pg_catalog.int4
FROM huetix_checkout_support.ticket t
WHERE t.project_id=$1 AND t.trade_id=$2 AND t.ticket_id=$3 AND t.web_epoch=$9
 AND t.lifecycle_profile=3 AND t.opened_at<=pg_catalog.clock_timestamp() AND t.expires_at>pg_catalog.clock_timestamp()
 AND $10::pg_catalog.int4%2=0
 AND COALESCE((SELECT pg_catalog.max(revision) FROM huetix_checkout_support.ticket_lifecycle
      WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3),0)=$10::pg_catalog.int4
RETURNING seq`

const pgLifecycleRead = `
SELECT t.opened_at,t.expires_at,pg_catalog.clock_timestamp(),
       COALESCE(e.revision,0),COALESCE(e.last_seq,0),
       COALESCE(m.seq,0),COALESCE(m.author,''),
       (SELECT pg_catalog.count(*) FROM huetix_checkout_support.message
        WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3)
FROM huetix_checkout_support.ticket t
LEFT JOIN LATERAL (
 SELECT revision,last_seq FROM huetix_checkout_support.ticket_lifecycle
 WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3 ORDER BY revision DESC LIMIT 1
) e ON true
LEFT JOIN LATERAL (
 SELECT seq,author FROM huetix_checkout_support.message
 WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3 ORDER BY seq DESC LIMIT 1
) m ON true
WHERE t.project_id=$1 AND t.trade_id=$2 AND t.ticket_id=$3 AND t.web_epoch=$4 AND t.lifecycle_profile=3
 AND t.opened_at<=pg_catalog.clock_timestamp() AND t.expires_at>pg_catalog.clock_timestamp()
`

const pgLifecycleActive = `
SELECT EXISTS (SELECT FROM huetix_checkout_support.ticket
 WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3 AND web_epoch=$4 AND lifecycle_profile=3
   AND opened_at<=pg_catalog.clock_timestamp() AND expires_at>pg_catalog.clock_timestamp())
`

const pgLifecycleWrite = `
WITH now AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at)
INSERT INTO huetix_checkout_support.ticket_lifecycle(project_id,trade_id,ticket_id,revision,last_seq)
SELECT t.project_id,t.trade_id,t.ticket_id,$5::pg_catalog.int4,$6::pg_catalog.int4
FROM huetix_checkout_support.ticket t CROSS JOIN now
WHERE t.project_id=$1 AND t.trade_id=$2 AND t.ticket_id=$3 AND t.web_epoch=$4 AND t.lifecycle_profile=3
 AND t.opened_at<=now.at AND now.at<t.expires_at AND $6::pg_catalog.int4 BETWEEN 1 AND 63
 AND COALESCE((SELECT pg_catalog.max(revision) FROM huetix_checkout_support.ticket_lifecycle
       WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3),0)=$5::pg_catalog.int4-1
 AND (SELECT pg_catalog.max(seq) FROM huetix_checkout_support.message
       WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3)=$6::pg_catalog.int4
RETURNING revision
`

// Called only with the shared policy lock, enabled epoch and exclusive
// ticket advisory key already held. No UPDATE grants or FOR UPDATE locks.
func readLifecycleLocked(ctx context.Context, tx *sql.Tx, scope Scope, ticket TicketID, epoch int64,
	c lifecycleCommand) (lifecycleView, bool, error) {
	args := []any{scope.project, scope.trade, ticket.value, epoch}
	var opened, expires, now time.Time
	var revision, eventSeq, last, count int
	var author string
	err := tx.QueryRowContext(ctx, pgLifecycleRead, args...).Scan(&opened, &expires, &now, &revision, &eventSeq, &last, &author, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return lifecycleView{}, false, ErrAccess
	}
	if err != nil || opened.IsZero() || now.IsZero() || !expires.Equal(opened.Add(TicketTTL)) || count != last {
		return lifecycleView{}, false, ErrUnavailable
	}
	if now.Before(opened) || !now.Before(expires) {
		return lifecycleView{}, false, ErrAccess
	}
	return planLifecycle(c, revision, eventSeq, last, Author(author))
}

// Only the new, explicitly mounted owner route supplies auth. The guest
// route is inspect-only and has no authority to change a ticket.
func (s *PostgresStore) ticketLifecycle(parent context.Context, scope Scope, ticket TicketID, auth StaffAuthorization,
	guest GuestKey, c lifecycleCommand) (lifecycleView, error) {
	var zero lifecycleView
	if !s.LifecycleV1Ready() || parent == nil || !scope.valid() || !validKey16(ticket.value) || !c.valid() ||
		auth == nil && (guest == (GuestKey{}) || c.action != "inspect") || auth != nil && guest != (GuestKey{}) {
		return zero, ErrAccess
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	tx, err := s.openTx(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	if c.action == "inspect" {
		if _, err = tx.ExecContext(ctx, "SET TRANSACTION READ ONLY"); err != nil {
			return zero, ErrUnavailable
		}
	}
	epoch, err := activeWebPolicyEpoch(ctx, tx, scope)
	if err != nil {
		return zero, err
	}
	if err = lockSupportKey(ctx, tx, "ticket", scope, ticket); err != nil {
		return zero, ErrUnavailable
	}
	args := []any{scope.project, scope.trade, ticket.value, epoch}
	if auth != nil {
		if auth(ctx, scope) != nil {
			return zero, ErrAccess
		}
	} else {
		var stored []byte
		err = tx.QueryRowContext(ctx, `SELECT guest_digest FROM huetix_checkout_support.ticket
WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3 AND web_epoch=$4`, args...).Scan(&stored)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return zero, ErrUnavailable
		}
		digest := guest.digest()
		if err != nil || subtle.ConstantTimeCompare(stored, digest[:]) != 1 {
			return zero, ErrAccess
		}
	}
	view, write, err := readLifecycleLocked(ctx, tx, scope, ticket, epoch, c)
	if err != nil {
		return zero, err
	}
	if write {
		if auth == nil || auth(ctx, scope) != nil {
			return zero, ErrAccess
		}
		var actual int
		err = tx.QueryRowContext(ctx, pgLifecycleWrite, append(args, view.Revision, view.LastSeq)...).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			return zero, ErrAccess
		}
		if err != nil || actual != view.Revision {
			return zero, ErrUnavailable
		}
	}
	if auth != nil && auth(ctx, scope) != nil {
		return zero, ErrAccess
	}
	var active bool
	if tx.QueryRowContext(ctx, pgLifecycleActive, args...).Scan(&active) != nil {
		return zero, ErrUnavailable
	}
	if !active {
		return zero, ErrAccess
	}
	if tx.Commit() != nil {
		return zero, ErrUnavailable
	}
	return view, nil
}
