package checkoutsupport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// NotificationTarget is an opaque, versioned verified destination. The web
// support database neither stores a Telegram address nor handles bot tokens.
type NotificationTarget struct {
	Project  string
	RouteKey [32]byte
	Since    time.Time
}

type Notification struct {
	Reference    string
	At           time.Time
	EditID       int64
	target       NotificationTarget
	scope        Scope
	ticket       TicketID
	seq, attempt int
}

// NotificationsAvailable is optional on pre-upgrade web chat databases.
func (s *PostgresStore) NotificationsAvailable(ctx context.Context) bool {
	if s == nil || s.db == nil {
		return false
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT c.relowner=n.nspowner
      AND c.relkind='r' AND c.relpersistence='p' AND NOT (c.relispartition OR c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules)
      AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger g WHERE g.tgrelid=c.oid AND NOT g.tgisinternal)
      AND has_table_privilege(c.oid,'SELECT') AND has_table_privilege(c.oid,'INSERT')
      AND NOT has_table_privilege(c.oid,'UPDATE,DELETE,TRUNCATE,TRIGGER,MAINTAIN,REFERENCES,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION')
      AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) acl
          WHERE acl.grantee NOT IN(c.relowner,current_user::regrole))
      AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute a, LATERAL pg_catalog.aclexplode(a.attacl) acl
          WHERE a.attrelid=c.oid AND acl.grantee<>c.relowner
          AND (acl.grantee<>current_user::regrole OR acl.privilege_type<>'UPDATE' OR acl.is_grantable))
      AND (SELECT count(*)=4 AND bool_and(a.attname IN ('state','message_id','attempt','next_at'))
           FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
           AND has_column_privilege(c.oid,a.attnum,'UPDATE'))
      FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON c.relnamespace=n.oid
      WHERE n.nspname='huetix_checkout_support' AND c.relname='notification'`).Scan(&ok)
	return err == nil && ok
}

// The transcript itself is the durable source. Select only the first buyer
// message after activation or each staff reply. A burst has one open card.
// A reply before pickup needs no stale "waiting" alert. A reply after a
// successful send edits the exact acknowledged card, even after restart.
// Neither this projection nor its readback selects body, guest or order data
// for transmission to Telegram.
const notificationQuery = `
SELECT t.trade_id,t.ticket_id,m.seq,coalesce(n.message_id,0),coalesce(r.created_at,m.created_at)
 FROM huetix_checkout_support.ticket t
 JOIN huetix_checkout_support.project_web_policy p ON p.project_id=t.project_id AND p.enabled AND p.epoch=t.web_epoch
 JOIN huetix_checkout_support.message m USING (trade_id,ticket_id)
 LEFT JOIN huetix_checkout_support.notification n ON n.ticket_id=t.ticket_id AND n.seq=m.seq AND n.route_key=$2
 LEFT JOIN LATERAL (
    SELECT a.created_at FROM huetix_checkout_support.message a
    WHERE a.project_id=t.project_id AND a.trade_id=t.trade_id AND a.ticket_id=t.ticket_id
      AND a.seq>m.seq AND a.author='support' ORDER BY a.seq LIMIT 1
 ) r ON true
 WHERE t.project_id=$1 AND m.project_id=t.project_id AND m.author='buyer'
   AND t.expires_at>statement_timestamp() AND m.created_at>$3 AND m.created_at<=statement_timestamp()
   AND NOT EXISTS (SELECT FROM huetix_checkout_support.message prev
       WHERE prev.project_id=t.project_id AND prev.trade_id=t.trade_id AND prev.ticket_id=t.ticket_id
       AND prev.seq=m.seq-1 AND prev.author='buyer' AND prev.created_at>$3)
   AND ((r.created_at IS NULL AND n.ticket_id IS NULL) OR
        (r.created_at IS NOT NULL AND n.state='sent') OR
        (n.state='retry' AND n.attempt<5 AND n.next_at<=statement_timestamp()
          AND (n.message_id>0)=(r.created_at IS NOT NULL)))
   AND ($4='' OR t.ticket_id=$4 AND m.seq=$5)
 ORDER BY coalesce(r.created_at,m.created_at),t.ticket_id,m.seq LIMIT 1`

type notificationReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func pending(ctx context.Context, db notificationReader, dest NotificationTarget, ticket string, seq int) (Notification, bool, error) {
	n := Notification{target: dest}
	var trade, id string
	if dest.RouteKey == [32]byte{} || dest.Since.IsZero() || dest.Project == "" {
		return n, false, ErrInvalid
	}
	err := db.QueryRowContext(ctx, notificationQuery, dest.Project, dest.RouteKey[:], dest.Since, ticket, seq).Scan(&trade, &id, &n.seq, &n.EditID, &n.At)
	if errors.Is(err, sql.ErrNoRows) {
		return n, false, nil
	}
	if err != nil {
		return n, false, ErrUnavailable
	}
	n.scope, err = CheckoutScope(dest.Project, trade)
	if err != nil {
		return n, false, ErrInvalid
	}
	n.ticket, err = ParseTicketID(id)
	if err != nil || n.At.IsZero() || n.seq < 1 || n.seq > 64 || n.EditID < 0 {
		return n, false, ErrInvalid
	}
	sum := sha256.Sum256([]byte(id))
	ref := fmt.Sprintf("%X", sum[:5])
	n.Reference = ref[:5] + "-" + ref[5:]
	return n, true, nil
}

// PendingNotification is a hint. BeginNotification rechecks under both
// policy and ticket locks, after the caller has fenced the verified target.
func (s *PostgresStore) PendingNotification(ctx context.Context, dest NotificationTarget) (Notification, bool, error) {
	return pending(ctx, s.db, dest, "", 0)
}

func (s *PostgresStore) BeginNotification(ctx context.Context, n Notification) (Notification, bool, error) {
	tx, err := s.openTx(ctx)
	if err != nil {
		return n, false, err
	}
	defer tx.Rollback()
	if _, err = activeWebPolicyEpoch(ctx, tx, n.scope); errors.Is(err, ErrAccess) {
		return n, false, nil
	} else if err != nil {
		return n, false, err
	}
	if err = lockSupportKey(ctx, tx, "ticket", n.scope, n.ticket); err != nil {
		return n, false, ErrUnavailable
	}
	fresh, ok, err := pending(ctx, tx, n.target, n.ticket.value, n.seq)
	if err != nil || !ok || fresh.EditID != n.EditID || fresh.scope != n.scope || fresh.Reference != n.Reference {
		return n, false, err
	}
	// A committed in-flight marker is never leased again. A missing network
	// receipt cannot distinguish a dropped response from a dropped request.
	err = tx.QueryRowContext(ctx, `INSERT INTO huetix_checkout_support.notification AS q
        (ticket_id,seq,route_key,state,attempt) VALUES ($1,$2,$3,'sending',1)
        ON CONFLICT(ticket_id,seq,route_key) DO UPDATE SET
          state=CASE WHEN q.message_id=0 THEN 'sending' ELSE 'editing' END,
          attempt=CASE WHEN q.state='sent' THEN 1 ELSE q.attempt+1 END
        WHERE q.state='sent' OR (q.state='retry' AND q.attempt<5)
        RETURNING attempt`, n.ticket.value, n.seq, n.target.RouteKey[:]).Scan(&fresh.attempt)
	if err != nil || tx.Commit() != nil {
		return n, false, ErrUnavailable
	}
	return fresh, true, nil
}

// FinishNotification permits another POST only for a definite, bounded
// provider refusal. An ambiguous outcome, interrupted process or stale claim
// must never turn into another send.
func (s *PostgresStore) FinishNotification(ctx context.Context, n Notification, state string, messageID int64, after time.Duration) error {
	from := "sending"
	if n.EditID != 0 {
		from = "editing"
	}
	switch state {
	case "delivered":
		if messageID <= 0 || (n.EditID != 0 && messageID != n.EditID) {
			return ErrInvalid
		}
		state = "sent"
		if n.EditID != 0 {
			state = "answered"
		}
	case "retry":
		if after < time.Second || after > 24*time.Hour || n.attempt >= 5 {
			state = "failed"
			after = 0
		}
		messageID = n.EditID
	case "failed", "unknown":
		messageID = n.EditID
	default:
		return ErrInvalid
	}
	result, err := s.db.ExecContext(ctx, `UPDATE huetix_checkout_support.notification
      SET state=$1,message_id=$2,next_at=clock_timestamp()+$3::bigint*interval '1 millisecond'
      WHERE ticket_id=$4 AND seq=$5 AND route_key=$6 AND state=$7 AND attempt=$8 AND message_id=$9`,
		state, messageID, after.Milliseconds(), n.ticket.value, n.seq, n.target.RouteKey[:], from, n.attempt, n.EditID)
	if err != nil {
		return ErrUnavailable
	}
	if count, e := result.RowsAffected(); e != nil || count != 1 {
		return ErrUnavailable
	}
	return nil
}
