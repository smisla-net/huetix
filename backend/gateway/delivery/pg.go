package delivery

import (
	"github.com/smisla-net/huetix/backend/paymentcontract"

	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// SchemaSQL belongs to the migration runner, never to the HTTP worker. Apply
// AFTER settlement's immutable huetix_m0.callback_outbox exists. Dispatch only
// requires SELECT on that outbox. No second copy of signed data or key material.
const SchemaSQL = `
CREATE TABLE IF NOT EXISTS huetix_m0.callback_delivery (
 event_id text PRIMARY KEY REFERENCES huetix_m0.callback_outbox(event_id),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','sending','retry','delivered')),
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0),
 due_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 lease_token text, lease_until timestamptz,
 last_error text CHECK(last_error IN ('http_rejected','transport_error','destination_denied')),
 delivered_at timestamptz,
 CHECK ((state='sending')=(lease_token IS NOT NULL) AND (state='sending')=(lease_until IS NOT NULL)),
 CHECK ((state='delivered')=(delivered_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS callback_delivery_due_idx ON huetix_m0.callback_delivery(due_at,event_id)
 WHERE state IN ('pending','retry');
CREATE INDEX IF NOT EXISTS callback_delivery_lease_idx ON huetix_m0.callback_delivery(lease_until,event_id)
 WHERE state='sending';`

type PGQueue struct{ DB *sql.DB }

var errQueue = errors.New("callback_queue_unavailable")

// The optional UTXO outbox uses exactly the same lease/ACK semantics.
// The namespace is selected by the Go receiver, never request data.
type UTXOQueue struct{ DB *sql.DB }
type queueTables struct {
	DB   *sql.DB
	utxo bool
}

func (q queueTables) sql(stmt string) string {
	if q.utxo {
		return strings.ReplaceAll(stmt, "huetix_m0.callback_", "huetix_utxo.callback_")
	}
	return stmt
}
func (q PGQueue) ClaimDue(ctx context.Context, ttl time.Duration) (Lease, bool, error) {
	return queueTables{q.DB, false}.claim(ctx, ttl)
}
func (q UTXOQueue) ClaimDue(ctx context.Context, ttl time.Duration) (Lease, bool, error) {
	return queueTables{q.DB, true}.claim(ctx, ttl)
}
func (q PGQueue) Finish(ctx context.Context, l Lease, out Result, d time.Duration) error {
	return queueTables{q.DB, false}.finish(ctx, l, out, d)
}
func (q UTXOQueue) Finish(ctx context.Context, l Lease, out Result, d time.Duration) error {
	return queueTables{q.DB, true}.finish(ctx, l, out, d)
}
func (q queueTables) claim(ctx context.Context, ttl time.Duration) (Lease, bool, error) {
	var l Lease
	if q.DB == nil || ttl < 15*time.Second || ttl > time.Minute {
		return l, false, ErrLease
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return l, false, errQueue
	}
	tx, err := q.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return l, false, errQueue
	}
	defer tx.Rollback()
	// Settlement commits immutable data without waiting for delivery. Discover rows
	// missed through outage/restart; an existing delivery is never reset.
	_, err = tx.ExecContext(ctx, q.sql(`INSERT INTO huetix_m0.callback_delivery(event_id)
 SELECT o.event_id FROM huetix_m0.callback_outbox o
 WHERE NOT EXISTS(SELECT FROM huetix_m0.callback_delivery d WHERE d.event_id=o.event_id)
 ORDER BY o.event_id LIMIT 32 ON CONFLICT(event_id) DO NOTHING`))
	if err != nil {
		return l, false, errQueue
	}
	var eligible string
	if q.utxo {
		eligible = `EXISTS(SELECT FROM huetix_utxo.callback_outbox ob JOIN huetix_utxo.cursor c USING(network)
 WHERE ob.event_id=callback_delivery.event_id AND NOT c.incident AND c.checked_at BETWEEN clock_timestamp()-interval '145 seconds' AND clock_timestamp()) AND `
	}
	err = tx.QueryRowContext(ctx, q.sql(`WITH candidate AS (
 SELECT event_id FROM huetix_m0.callback_delivery WHERE
  `+eligible+`((state IN ('pending','retry') AND due_at<=clock_timestamp()) OR (state='sending' AND lease_until<=clock_timestamp()))
 ORDER BY CASE WHEN state='sending' THEN lease_until ELSE due_at END,event_id
 LIMIT 1 FOR UPDATE SKIP LOCKED
 ), claimed AS (
 UPDATE huetix_m0.callback_delivery d SET state='sending',attempts=d.attempts+1,lease_token=$1,
 lease_until=clock_timestamp()+$2::bigint*interval '1 millisecond'
 FROM candidate c WHERE c.event_id=d.event_id RETURNING d.event_id,d.lease_token,d.attempts
 ) SELECT c.event_id,c.lease_token,c.attempts,o.project_id,o.trade_id,o.destination,o.key_ref,o.key_version,o.signed_body
 FROM claimed c JOIN huetix_m0.callback_outbox o ON o.event_id=c.event_id`), hex.EncodeToString(token[:]), ttl.Milliseconds()).Scan(
		&l.EventID, &l.Token, &l.Attempt, &l.Message.ProjectID, &l.Message.TradeID, &l.Message.Destination, &l.Message.KeyRef, &l.Message.KeyVersion, &l.Message.Body)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Lease{}, false, errQueue
	}
	// A URL alone cannot opt a merchant out of delivery. Validate the frozen
	// version against the immutable, server-created demo binding, including
	// rail-specific copies. Never consult the current callback or live policy.
	if found && paymentcontract.ReservedLocalCallback(l.Message.Destination, l.Message.ProjectID) {
		var installed bool
		if tx.QueryRowContext(ctx, `SELECT to_regclass('huetix_coss.demo_local_projects') IS NOT NULL`).Scan(&installed) != nil {
			return Lease{}, false, errQueue
		}
		if installed {
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT FROM huetix_coss.demo_local_projects d
 JOIN huetix_m0.callback_versions a ON (a.project_id,a.version)=(d.project_id,d.initial_version)
 JOIN huetix_m0.callback_versions v ON v.project_id=d.project_id AND v.version::text=$2
 WHERE d.project_id=$1 AND a.destination=$3 AND (a.destination,a.signing_key)=(v.destination,v.signing_key))`, l.Message.ProjectID, l.Message.KeyVersion, l.Message.Destination).Scan(&l.local)
			if err != nil {
				return Lease{}, false, errQueue
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return Lease{}, false, errQueue
	}
	return l, found, nil
}

func (q queueTables) finish(ctx context.Context, l Lease, out Result, delay time.Duration) error {
	if q.DB == nil || l.Token == "" || l.EventID == "" || l.Message.ProjectID == "" || delay < 0 || delay > 5*time.Minute {
		return ErrLease
	}
	switch out {
	case ACK:
		if delay != 0 {
			return ErrLease
		}
	case TransportFailure, Rejected, PolicyFailure:
		if delay == 0 {
			return ErrLease
		}
	default:
		return ErrLease
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	r, err := q.DB.ExecContext(ctx, q.sql(`UPDATE huetix_m0.callback_delivery d SET
 state=CASE WHEN $4::text='acked' THEN 'delivered' ELSE 'retry' END,
 delivered_at=CASE WHEN $4::text='acked' THEN clock_timestamp() ELSE NULL END,
 last_error=NULLIF($4::text,'acked'), due_at=clock_timestamp()+$5::bigint*interval '1 millisecond',
 lease_token=NULL,lease_until=NULL
 FROM huetix_m0.callback_outbox o WHERE o.event_id=d.event_id AND d.event_id=$1 AND o.project_id=$2
 AND state='sending' AND lease_token=$3 AND lease_until>clock_timestamp()`), l.EventID, l.Message.ProjectID, l.Token, string(out), delay.Milliseconds())
	if err != nil {
		return errQueue
	}
	n, err := r.RowsAffected()
	if err != nil {
		return errQueue
	}
	if n != 1 {
		return ErrLease
	}
	return nil
}

// Retry advances only the authenticated project's RETRY row. It cannot replay
// acknowledged work, re-route a historical message or steal an active lease.
func (q PGQueue) Retry(ctx context.Context, project, event string) (bool, error) {
	if q.DB == nil || project == "" || event == "" {
		return false, ErrLease
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	r, err := q.DB.ExecContext(ctx, `UPDATE huetix_m0.callback_delivery d SET due_at=clock_timestamp()
 FROM huetix_m0.callback_outbox o WHERE d.event_id=$1 AND o.event_id=d.event_id AND o.project_id=$2 AND d.state='retry'`, event, project)
	if err != nil {
		return false, errQueue
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, errQueue
	}
	return n == 1, nil
}
