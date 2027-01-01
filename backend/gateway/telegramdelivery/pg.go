package telegramdelivery

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// Apply only after the source/route migration created project_intents and
// project_bindings. No trigger or write is added to money or webhook tables.
const SchemaSQL = `
CREATE TABLE huetix_notify.telegram_bot_gate(
 bot_id bigint PRIMARY KEY CHECK (bot_id>0),not_before timestamptz NOT NULL, active_nonce text UNIQUE
);
CREATE TABLE huetix_notify.project_delivery (
 project_id text NOT NULL, event_ref text NOT NULL, destination_id text NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','leased','sending','retry','unknown','delivered','failed','revoked')),
 attempt integer NOT NULL DEFAULT 0 CHECK (attempt BETWEEN 0 AND 5),
 due_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP, lease text, lease_until timestamptz,
 reason text NOT NULL DEFAULT '', telegram_message_id bigint,
 PRIMARY KEY(project_id,event_ref,destination_id),
 FOREIGN KEY(project_id,event_ref,destination_id) REFERENCES huetix_notify.project_intents(project_id,event_ref,destination_id),
 CHECK ((state IN ('leased','sending'))=(lease IS NOT NULL) AND (lease IS NULL)=(lease_until IS NULL)),
 CHECK ((state='delivered')=(telegram_message_id IS NOT NULL) AND (telegram_message_id IS NULL OR telegram_message_id>0))
);
CREATE INDEX project_delivery_due ON huetix_notify.project_delivery(due_at,project_id,event_ref,destination_id) WHERE state IN ('pending','retry');
CREATE INDEX project_delivery_lease ON huetix_notify.project_delivery(lease_until) WHERE state IN ('leased','sending');`

const Grants = `GRANT SELECT ON huetix_notify.project_intents,huetix_notify.project_bindings TO {{runtime}};
GRANT SELECT,INSERT ON huetix_notify.project_delivery,huetix_notify.telegram_bot_gate TO {{runtime}};
GRANT UPDATE(not_before,active_nonce) ON huetix_notify.telegram_bot_gate TO {{runtime}};
GRANT UPDATE(state,attempt,due_at,lease,lease_until,reason,telegram_message_id) ON huetix_notify.project_delivery TO {{runtime}};`

type PGStore struct{ DB *sql.DB }

// Enrol by anti-join, not a numeric high-water: transactions can commit out
// of allocation order. No history is manufactured: only source-captured intents.
const enrol = `INSERT INTO huetix_notify.project_delivery(project_id,event_ref,destination_id)
 SELECT i.project_id,i.event_ref,i.destination_id FROM huetix_notify.project_intents i
 WHERE NOT EXISTS(SELECT FROM huetix_notify.project_delivery d WHERE (d.project_id,d.event_ref,d.destination_id)=(i.project_id,i.event_ref,i.destination_id))
 ORDER BY i.project_id,i.event_ref,i.destination_id LIMIT 32 ON CONFLICT DO NOTHING`

// A crashed claimed-but-not-sending lease may be retried; a sending lease
// that outlived its fence may already have delivered and must never be resent.
const recoverExpired = `WITH expired AS (
 SELECT project_id,event_ref,destination_id FROM huetix_notify.project_delivery
 WHERE state IN ('leased','sending') AND lease_until<=clock_timestamp() ORDER BY lease_until LIMIT 32 FOR UPDATE SKIP LOCKED)
 UPDATE huetix_notify.project_delivery d
 SET state=CASE WHEN state='sending' THEN 'unknown' WHEN attempt>=5 THEN 'failed' ELSE 'retry' END,
 reason=CASE WHEN state='sending' THEN 'ack_unknown' WHEN attempt>=5 THEN 'budget_exhausted' ELSE 'lease_expired' END,
 due_at=clock_timestamp(), lease=NULL,lease_until=NULL FROM expired e
 WHERE (d.project_id,d.event_ref,d.destination_id)=(e.project_id,e.event_ref,e.destination_id)`

const claim = `WITH c AS (
 SELECT project_id,event_ref,destination_id FROM huetix_notify.project_delivery
 WHERE state IN ('pending','retry') AND due_at<=clock_timestamp() AND attempt<5
 ORDER BY due_at,project_id,event_ref,destination_id LIMIT 1 FOR UPDATE SKIP LOCKED
), won AS (
 UPDATE huetix_notify.project_delivery d SET state='leased',attempt=attempt+1,lease=$1,
 lease_until=clock_timestamp()+interval '30 seconds' FROM c
 WHERE (d.project_id,d.event_ref,d.destination_id)=(c.project_id,c.event_ref,c.destination_id)
 RETURNING d.project_id,d.event_ref,d.destination_id,d.attempt)
 SELECT w.project_id,w.destination_id,i.event_kind,i.revision,i.order_ref,i.event_ref,i.method,i.amount_raw::text,i.occurred_at,w.attempt
 FROM won w JOIN huetix_notify.project_intents i USING(project_id,event_ref,destination_id)`

func (s PGStore) Claim(ctx context.Context) (Job, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var j Job
	if s.DB == nil {
		return j, false, ErrStore
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return j, false, ErrStore
	}
	nonce := hex.EncodeToString(b[:])
	// Each phase owns a short transaction. The bounded enrollment/upkeep path
	// never holds a lease during configuration lookup or Telegram I/O.
	if _, err := s.DB.ExecContext(ctx, recoverExpired); err != nil {
		return j, false, ErrStore
	}
	if _, err := s.DB.ExecContext(ctx, enrol); err != nil {
		return j, false, ErrStore
	}
	err := s.DB.QueryRowContext(ctx, claim, nonce).Scan(&j.ProjectID, &j.DestinationID, &j.Kind, &j.Revision, &j.OrderRef, &j.EventRef, &j.Method, &j.AmountRaw, &j.OccurredAt, &j.Attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, ErrStore
	}
	j.Lease = nonce
	return j, true, nil
}

const begin = `WITH valid AS (
 SELECT 1 FROM huetix_notify.project_bindings b JOIN huetix_notify.project_intents i
 ON (i.project_id,i.destination_id,i.revision,i.event_kind)=(b.project_id,b.destination_id,b.revision,b.event_kind)
 WHERE (i.project_id,i.event_ref,i.destination_id,i.event_kind,i.revision)=($1,$2,$3,$5,$6)
), verdict AS (SELECT EXISTS(SELECT FROM valid) AS ok)
 UPDATE huetix_notify.project_delivery d
 SET state=CASE WHEN v.ok THEN 'sending' ELSE 'revoked' END,
 reason=CASE WHEN v.ok THEN '' ELSE 'route_revoked' END,
 lease=CASE WHEN v.ok THEN lease ELSE NULL END,
 lease_until=CASE WHEN v.ok THEN clock_timestamp()+interval '60 seconds' ELSE NULL END
 FROM verdict v WHERE (d.project_id,d.event_ref,d.destination_id,d.lease)=($1,$2,$3,$4)
 AND d.state='leased' AND d.lease_until>clock_timestamp()
 RETURNING state='sending'`

// Grant at most one active send per bot across all projects and processes.
// Other bots have independent deadlines. No database transaction crosses HTTP.
func (s PGStore) BeginSend(ctx context.Context, j Job, botID int64) (bool, error) {
	if s.DB == nil || botID <= 0 {
		return false, ErrStore
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, ErrStore
	}
	defer tx.Rollback()
	var ok bool
	err = tx.QueryRowContext(ctx, begin, j.ProjectID, j.EventRef, j.DestinationID, j.Lease, j.Kind, j.Revision).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrLease
	}
	if err != nil {
		return false, ErrStore
	}
	if ok {
		res, err := tx.ExecContext(ctx, acquireBot, botID, j.Lease)
		if err != nil {
			return false, ErrStore
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, ErrStore
		}
		// Other notification holds this bot, or a known Telegram flood pause is
		// in force. Don't consume the current job's attempt budget without a POST.
		if n == 0 {
			ok = false
			res, err = tx.ExecContext(ctx, `UPDATE huetix_notify.project_delivery d SET
    state='retry',reason='bot_paused',attempt=attempt-1,lease=NULL,lease_until=NULL,
    due_at=CASE WHEN g.active_nonce IS NOT NULL THEN LEAST(g.not_before,clock_timestamp()+interval '2 seconds') ELSE LEAST(g.not_before,clock_timestamp()+interval '10 minutes') END
    FROM huetix_notify.telegram_bot_gate g WHERE g.bot_id=$5 AND
    (d.project_id,d.event_ref,d.destination_id,d.lease)=($1,$2,$3,$4) AND d.state='sending'`,
				j.ProjectID, j.EventRef, j.DestinationID, j.Lease, botID)
			if err != nil {
				return false, ErrStore
			}
			n, err = res.RowsAffected()
			if err != nil || n != 1 {
				return false, ErrStore
			}
		}
	}
	if ok {
		// READ COMMITTED fresh snapshot after any wait on the per-bot gate:
		// revalidate the exact binding, without extending settings or financial locks
		// across a Telegram POST. A route edit after this boundary is in-flight.
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_notify.project_bindings
    WHERE (project_id,event_kind,destination_id,revision)=($1,$2,$3,$4))`, j.ProjectID, j.Kind, j.DestinationID, j.Revision).Scan(&ok)
		if err != nil {
			return false, ErrStore
		}
		if !ok {
			if _, err = tx.ExecContext(ctx, `UPDATE huetix_notify.project_delivery SET state='revoked',reason='route_revoked',lease=NULL,lease_until=NULL
     WHERE (project_id,event_ref,destination_id,lease)=($1,$2,$3,$4)`, j.ProjectID, j.EventRef, j.DestinationID, j.Lease); err != nil {
				return false, ErrStore
			}
			if _, err = tx.ExecContext(ctx, finishBot, j.Lease, "route_revoked", int64(0)); err != nil {
				return false, ErrStore
			}
		}
	}
	if tx.Commit() != nil {
		return false, ErrStore
	}
	return ok, nil
}
func validOutcome(o Outcome) (bool, string) {
	if (o.State == Delivered) != (o.MessageID > 0) || o.MessageID < 0 {
		return false, ""
	}
	if o.State != Retry && o.Code != "rate_limit_exhausted" && o.RetryAfter != 0 {
		return false, ""
	}
	switch o.Code {
	case "binding_invalid", "event_invalid":
		return o.State == Failed, "leased"
	case "route_revoked":
		return o.State == Revoked, "leased"
	case "config_unavailable":
		return o.State == Retry && o.RetryAfter == time.Minute, "leased"
	case "budget_exhausted":
		return o.State == Failed, "either"
	case "rate_limit_exhausted":
		return o.State == Failed && o.RetryAfter >= time.Second && o.RetryAfter <= 24*time.Hour, "sending"
	case "rate_limited":
		return o.State == Retry && o.RetryAfter >= time.Second && o.RetryAfter <= 24*time.Hour, "sending"
	case "telegram_rejected", "rate_limit_unusable", "destination_changed":
		return o.State == Failed, "sending"
	case "ack_unknown", "ack_mismatch", "rate_limit_unknown":
		return o.State == Unknown, "sending"
	case "telegram_ack":
		return o.State == Delivered, "sending"
	default:
		return false, ""
	}
}

func (s PGStore) Finish(ctx context.Context, j Job, o Outcome) error {
	ok, phase := validOutcome(o)
	if !ok || s.DB == nil {
		return ErrStore
	}
	var mid any
	if o.MessageID > 0 {
		mid = o.MessageID
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ErrStore
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE huetix_notify.project_delivery SET
 state=$5,reason=$6,due_at=clock_timestamp()+$7::bigint*interval '1 millisecond',lease=NULL,lease_until=NULL,telegram_message_id=$10
 WHERE (project_id,event_ref,destination_id,lease)=($1,$2,$3,$4)
 AND (state=$8 OR ($8='either' AND state IN ('leased','sending'))) AND lease_until>clock_timestamp()
 AND (state<>'sending' OR $5<>'revoked') AND attempt=$9 AND (attempt<5 OR $5<>'retry')`,
		j.ProjectID, j.EventRef, j.DestinationID, j.Lease, o.State, o.Code, o.RetryAfter.Milliseconds(), phase, j.Attempt, mid)
	if err != nil {
		return ErrStore
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ErrStore
	}
	if n != 1 {
		return ErrLease
	}

	if phase == "sending" {
		// Active nonce is unique per attempt and avoids persisting token material.
		// Longer/unusable flood deadlines fail closed for that bot pending an
		// operator-reviewed reset; never silently clamp and resume it early.
		res, err = tx.ExecContext(ctx, finishBot, j.Lease, o.Code, o.RetryAfter.Milliseconds())
		if err != nil {
			return ErrStore
		}
		n, err = res.RowsAffected()
		if err != nil || n != 1 {
			return ErrLease
		}
	}
	if tx.Commit() != nil {
		return ErrStore
	}
	return nil
}

const acquireBot = `INSERT INTO huetix_notify.telegram_bot_gate as g(bot_id,not_before,active_nonce)
    VALUES ($1,clock_timestamp()+interval '60 seconds',$2)
    ON CONFLICT(bot_id) DO UPDATE SET not_before=EXCLUDED.not_before,active_nonce=EXCLUDED.active_nonce
     WHERE g.not_before<=clock_timestamp()`
const finishBot = `UPDATE huetix_notify.telegram_bot_gate SET active_nonce=NULL,
  not_before=CASE WHEN $2 IN ('rate_limit_unusable','rate_limit_unknown') THEN 'infinity'::timestamptz
  WHEN $2 IN ('rate_limited','rate_limit_exhausted') THEN clock_timestamp()+$3::bigint*interval '1 millisecond'
  WHEN $2='gate_unused' THEN clock_timestamp()
  ELSE clock_timestamp()+interval '1 second' END WHERE active_nonce=$1`

// Test is the delivery-layer entry point for a separately authorized,
// rate-limited owner proof. Synthetic/real sends share one durable bot gate.
func (s PGStore) Test(ctx context.Context, tr *Transport, r Route, token Token, code string) (Outcome, error) {
	return s.test(ctx, tr, r, token, code, nil)
}

// TestGuarded rechecks the exact committed proof after acquiring the physical
// bot gate, immediately before any Telegram request. The guard must not hold a
// project lock across the network. A failed guard sends nothing.
func (s PGStore) TestGuarded(ctx context.Context, tr *Transport, r Route, token Token, code string, guard func(context.Context) error) (Outcome, error) {
	if guard == nil {
		return Outcome{State: Failed, Code: "binding_invalid"}, ErrConfig
	}
	return s.test(ctx, tr, r, token, code, guard)
}

func (s PGStore) test(ctx context.Context, tr *Transport, r Route, token Token, code string, guard func(context.Context) error) (Outcome, error) {
	if s.DB == nil || tr == nil || !validRoute(r) || !token.matches(r.BotID) || !challengeOK(code) {
		return Outcome{State: Failed, Code: "binding_invalid"}, nil
	}
	reservation, acquired, err := reserveBotSend(ctx, s.DB, r.BotID)
	if err != nil {
		return Outcome{}, ErrStore
	}
	if !acquired {
		return Outcome{State: Failed, Code: "bot_paused"}, nil
	}
	out := Outcome{State: Failed, Code: "binding_invalid"}
	if guard == nil || guard(ctx) == nil {
		out = tr.test(ctx, r, token, code)
	}
	if err := reservation.finish(ctx, out.Code, out.RetryAfter); err != nil {
		return Outcome{State: Unknown, Code: "ack_unknown"}, ErrStore
	}
	return out, nil
}
