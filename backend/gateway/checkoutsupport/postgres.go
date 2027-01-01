package checkoutsupport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"errors"
	"regexp"
	"time"
)

//go:embed schema.sql
var storageDDL string

//go:embed notification.sql
var notificationDDL string

var roleName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// PostgresStorageDDL is the independent support-only installation contract.
// It is deliberately not an entry in the ordinary payment migration list.
func PostgresStorageDDL() string { return storageDDL + "\n" + notificationDDL }

// PostgresRuntimeGrants returns only the new support schema/table grants.
// The authorizing installer must separately verify exact target roles. No
// secret, project record or command from a request is accepted here.
func PostgresRuntimeGrants(role string) (string, error) {
	if !roleName.MatchString(role) {
		return "", ErrInvalid
	}
	quoted := `"` + role + `"`
	return "GRANT USAGE ON SCHEMA huetix_checkout_support TO " + quoted + "; " +
		"GRANT SELECT ON TABLE huetix_checkout_support.project_web_policy TO " + quoted + "; " +
		"GRANT SELECT, INSERT ON TABLE huetix_checkout_support.ticket,huetix_checkout_support.message TO " + quoted + "; " +
		"GRANT SELECT, INSERT, UPDATE (state,message_id,attempt,next_at) ON TABLE huetix_checkout_support.notification TO " + quoted + ";", nil
}

// PostgresStore writes only support records. Use a dedicated,
// bounded *sql.DB not the ordinary payment writer's pool.
type PostgresStore struct {
	db          *sql.DB
	lifecycleV1 bool // set only by the separately admitted v3 profile
}

var _ Store = (*PostgresStore)(nil)

const supportRuntimeScope = `
WITH scope AS (
  SELECT n.oid AS ns,n.nspowner AS own,r.oid AS actor
  FROM pg_catalog.pg_namespace n,pg_catalog.pg_roles r
  WHERE n.nspname='huetix_checkout_support' AND r.rolname=current_user AND current_user=session_user
    AND r.oid<>n.nspowner AND r.rolcanlogin
    AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members m WHERE r.oid IN (m.roleid,m.member))
    AND pg_catalog.obj_description(n.oid,'pg_namespace')='huetix-checkout-support-storage-v2'
    AND pg_catalog.has_schema_privilege(r.oid,n.oid,'USAGE')
    AND NOT pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE,USAGE WITH GRANT OPTION')
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_namespace other WHERE other.nspname='huetix_m0'
      AND pg_catalog.has_schema_privilege(r.oid,other.oid,'USAGE,CREATE'))
 )
SELECT EXISTS (
 SELECT FROM scope s
 WHERE (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(c.relowner=s.own AND c.relkind='r'
     AND c.relpersistence='p' AND NOT(c.relispartition OR c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules)
     AND pg_catalog.has_table_privilege(s.actor,c.oid,'SELECT')
     AND pg_catalog.has_table_privilege(s.actor,c.oid,'INSERT')=(c.relname<>'project_web_policy')
     AND NOT pg_catalog.has_table_privilege(s.actor,c.oid,'UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION')
     AND NOT EXISTS(SELECT FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND
          COALESCE(pg_catalog.cardinality(a.attacl),0)<>0)
     AND NOT EXISTS(SELECT FROM pg_catalog.pg_rewrite rw WHERE rw.ev_class=c.oid)
     AND (c.relname='project_web_policy' OR NOT EXISTS(
         SELECT FROM pg_catalog.pg_trigger g WHERE g.tgrelid=c.oid AND NOT g.tgisinternal)))
   FROM pg_catalog.pg_class c WHERE c.relnamespace=s.ns AND c.relname IN ('ticket','message','project_web_policy'))
 AND (SELECT pg_catalog.count(*)=1 AND pg_catalog.bool_and(g.tgname='support_web_policy_epoch_fence'
        AND g.tgenabled='O' AND g.tgtype=31 AND g.tgnargs=0 AND g.tgqual IS NULL
        AND g.tgfoid=pg_catalog.to_regprocedure('huetix_checkout_support.web_policy_epoch_fence_v1()')
        AND p.proowner=s.own AND NOT p.prosecdef
        AND NOT pg_catalog.has_function_privilege(s.actor,p.oid,'EXECUTE,EXECUTE WITH GRANT OPTION'))
      FROM pg_catalog.pg_trigger g JOIN pg_catalog.pg_proc p ON p.oid=g.tgfoid
      WHERE g.tgrelid=pg_catalog.to_regclass('huetix_checkout_support.project_web_policy') AND NOT g.tgisinternal)
 AND NOT pg_catalog.pg_is_in_recovery()
 AND pg_catalog.current_setting('default_transaction_read_only')='off'
 AND pg_catalog.current_setting('session_replication_role')='origin'
)
`

func NewPostgresStore(ctx context.Context, db *sql.DB) (*PostgresStore, error) {
	if ctx == nil || db == nil {
		return nil, ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var ok bool
	if err := db.QueryRowContext(bounded, supportRuntimeScope).Scan(&ok); err != nil || !ok {
		return nil, ErrUnavailable
	}
	return &PostgresStore{db: db}, nil
}

const pgWebPolicyReadLock = "SELECT pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtextextended($1::pg_catalog.text,5177219826130906401::pg_catalog.int8))"
const pgWebPolicyRead = "SELECT epoch FROM huetix_checkout_support.project_web_policy WHERE project_id=$1 AND enabled"

// WebAvailable is a bounded display hint only. Reads and writes recheck the
// current policy and ticket epoch in their own transaction.
func (s *PostgresStore) WebAvailable(parent context.Context, scope Scope) bool {
	if s == nil || s.db == nil || parent == nil || !scope.valid() {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, 500*time.Millisecond)
	defer cancel()
	var epoch int64
	return s.db.QueryRowContext(ctx, pgWebPolicyRead, scope.Project()).Scan(&epoch) == nil && epoch > 0
}

// OperatorWebPolicy reads only the project policy from the admitted support
// pool. It is neither a ticket/checkout check nor a grant to access chat.
// Call only after owner/project authorization. Do not collapse errors to OFF.
func (s *PostgresStore) OperatorWebPolicy(parent context.Context, project string) (bool, error) {
	if s == nil || s.db == nil || parent == nil || !projectPattern.MatchString(project) {
		return false, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 500*time.Millisecond)
	defer cancel()
	var epoch int64
	err := s.db.QueryRowContext(ctx, pgWebPolicyRead, project).Scan(&epoch)
	if ctx.Err() != nil {
		return false, ErrUnavailable
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || epoch <= 0 {
		return false, ErrUnavailable
	}
	return true, nil
}

const (
	pgTicketLock = "SELECT pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended($1::pg_catalog.text,5177219826130906401::pg_catalog.int8))"
	pgOpenTicket = `
WITH now AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at)
INSERT INTO huetix_checkout_support.ticket(project_id,trade_id,ticket_id,guest_digest,web_epoch,opened_at,expires_at)
SELECT $1,$2,$3,$4,$6,now.at,now.at+interval '604800 seconds' FROM now
WHERE $5=5 AND (SELECT pg_catalog.count(*) FROM huetix_checkout_support.ticket t
    WHERE t.project_id=$1 AND t.trade_id=$2 AND t.expires_at>now.at)<$5
RETURNING opened_at`
	pgReadTicket = `
SELECT guest_digest,opened_at,expires_at,pg_catalog.clock_timestamp()
FROM huetix_checkout_support.ticket
WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3 AND web_epoch=$4
`
	pgReadMessages = `
SELECT seq,author,request_key,body,created_at
FROM huetix_checkout_support.message WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3
ORDER BY seq LIMIT 65
`
	pgAppendMessage = `
INSERT INTO huetix_checkout_support.message(project_id,trade_id,ticket_id,seq,author,request_key,body,created_at)
SELECT t.project_id,t.trade_id,t.ticket_id,$4,$5,$6,$7,$8
FROM huetix_checkout_support.ticket t
WHERE t.project_id=$1 AND t.trade_id=$2 AND t.ticket_id=$3 AND t.web_epoch=$9 AND t.expires_at>pg_catalog.clock_timestamp()
RETURNING seq
`
)

// A reserved kind prefix, with validated ASCII components separated by ':',
// prevents confusing the checkout quota lock with the message append lock.
// An advisory hash collision can only add contention, never change scope.
func lockSupportKey(ctx context.Context, tx *sql.Tx, kind string, scope Scope, id TicketID) error {
	k := "huetix-support-v1:" + kind + ":" + scope.project + ":" + scope.trade + ":" + id.value
	_, err := tx.ExecContext(ctx, pgTicketLock, k)
	return err
}

// Read the epoch only after acquiring the shared project lock. The owner
// trigger takes its exclusive counterpart before publishing changes.
// READ COMMITTED sees the new policy after a wait without requiring UPDATE
// privilege. Call before quota/ticket locks and hold through commit.
func activeWebPolicyEpoch(ctx context.Context, tx *sql.Tx, scope Scope) (int64, error) {
	if !scope.valid() {
		return 0, ErrAccess
	}
	if _, err := tx.ExecContext(ctx, pgWebPolicyReadLock, "huetix-support-web-policy-v1:"+scope.project); err != nil {
		return 0, ErrUnavailable
	}
	var epoch int64
	err := tx.QueryRowContext(ctx, pgWebPolicyRead, scope.project).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrAccess
	}
	if err != nil || epoch <= 0 {
		return 0, ErrUnavailable
	}
	return epoch, nil
}

func (s *PostgresStore) openTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, ErrUnavailable
	}
	if _, err = tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog, pg_temp"); err != nil {
		_ = tx.Rollback()
		return nil, ErrUnavailable
	}
	return tx, nil
}

func (s *PostgresStore) Insert(parent context.Context, t Ticket, ttl time.Duration, limit int) (time.Time, error) {
	var zero time.Time
	if !t.scope.valid() || !validKey16(t.id.value) || t.digest == ([sha256.Size]byte{}) || ttl != TicketTTL || limit != MaxTicketsPerCheckout {
		return zero, ErrAccess
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	tx, err := s.openTx(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	epoch, err := activeWebPolicyEpoch(ctx, tx, t.scope)
	if err != nil {
		return zero, err
	}
	if err = lockSupportKey(ctx, tx, "quota", t.scope, TicketID{}); err != nil {
		return zero, ErrUnavailable
	}
	var at time.Time
	statement := pgOpenTicket
	if s.lifecycleV1 {
		statement = pgLifecycleOpen
	}
	err = tx.QueryRowContext(ctx, statement, t.scope.project, t.scope.trade, t.id.value, t.digest[:], limit, epoch).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrCapacity
	}
	if err != nil || at.IsZero() || tx.Commit() != nil {
		return zero, ErrUnavailable
	}
	return at.UTC(), nil
}

func (s *PostgresStore) Within(parent context.Context, scope Scope, id TicketID, fn func(*Ticket, time.Time) error) error {
	if !scope.valid() || !validKey16(id.value) || fn == nil {
		return ErrAccess
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	tx, err := s.openTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	epoch, err := activeWebPolicyEpoch(ctx, tx, scope)
	if err != nil {
		return err
	}
	if err = lockSupportKey(ctx, tx, "ticket", scope, id); err != nil {
		return ErrUnavailable
	}
	t := Ticket{scope: scope, id: id, webEpoch: epoch}
	var digest []byte
	var now time.Time
	args := []any{scope.project, scope.trade, id.value}
	err = tx.QueryRowContext(ctx, pgReadTicket, scope.project, scope.trade, id.value, epoch).Scan(&digest, &t.opened, &t.expires, &now)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAccess
	}
	if err != nil || len(digest) != sha256.Size || now.IsZero() || t.opened.IsZero() || !t.expires.Equal(t.opened.Add(TicketTTL)) {
		return ErrUnavailable
	}
	if now.Before(t.opened) || !now.Before(t.expires) {
		return ErrAccess
	}
	copy(t.digest[:], digest)
	t.opened = t.opened.UTC()
	t.expires = t.expires.UTC()
	if err = readPGMessages(ctx, tx, &t, args); err != nil {
		return err
	}
	snapshot := t
	snapshot.messages = append([]savedMessage(nil), t.messages...)
	if err = fn(&t, now.UTC()); err != nil {
		return err
	}
	if pair, _ := ctx.Value(receiptSnapshotKey{}).(*GuestReadReceiptPair); pair != nil {
		// Only for an opted-in snapshot. Recheck while the ordinary policy
		// and ticket locks are still held. Never issue a proof on drift.
		var admitted, active bool
		if pair.base == nil || pair.base.s == nil || pair.base.s.store != s || pair.read == nil ||
			tx.QueryRowContext(ctx, pgReceiptOnlyV2).Scan(&admitted) != nil || !admitted ||
			tx.QueryRowContext(ctx, pgReadReceiptActive, scope.project, scope.trade, id.value, epoch).Scan(&active) != nil {
			return ErrUnavailable
		}
		if !active {
			return ErrAccess
		}
	}
	n := len(snapshot.messages)
	if t.scope != snapshot.scope || t.id != snapshot.id || t.digest != snapshot.digest || t.webEpoch != snapshot.webEpoch ||
		t.opened != snapshot.opened || t.expires != snapshot.expires || (len(t.messages) != n && len(t.messages) != n+1) {
		return ErrUnavailable
	}
	for i := 0; i < n; i++ {
		if snapshot.messages[i] != t.messages[i] {
			return ErrUnavailable
		}
	}
	if len(t.messages) == n+1 {
		m := t.messages[n]
		if m.message.Sequence != uint64(n+1) || n >= MaxMessagesPerTicket || !validSavedMessage(m) ||
			!m.message.At.Equal(now.UTC().Truncate(time.Microsecond)) {
			return ErrUnavailable
		}
		var written int
		statement := pgAppendMessage
		params := []any{scope.project, scope.trade, id.value, m.message.Sequence,
			string(m.message.Author), m.requestKey, m.message.Content, m.message.At, epoch}
		if s.lifecycleV1 {
			// An exact idempotent replay did not append and never enters
			// this branch; all fresh sends share the decision's locks.
			view, _, e := readLifecycleLocked(ctx, tx, scope, id, epoch, lifecycleCommand{action: "inspect"})
			if e != nil {
				return e
			}
			if view.Closed {
				return ErrAccess
			}
			if view.LastSeq != n {
				return ErrUnavailable
			}
			statement = pgLifecycleAppend
			params = append(params, view.Revision)
		}
		err = tx.QueryRowContext(ctx, statement, params...).Scan(&written)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAccess
		}
		if err != nil || written != n+1 {
			return ErrUnavailable
		}
	}
	if tx.Commit() != nil {
		return ErrUnavailable
	}
	return nil
}

func readPGMessages(ctx context.Context, tx *sql.Tx, t *Ticket, args []any) error {
	rows, err := tx.QueryContext(ctx, pgReadMessages, args...)
	if err != nil {
		return ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var m savedMessage
		if rows.Scan(&m.message.Sequence, &m.message.Author, &m.requestKey, &m.message.Content, &m.message.At) != nil ||
			len(t.messages) >= MaxMessagesPerTicket || m.message.Sequence != uint64(len(t.messages))+1 ||
			!validSavedMessage(m) || m.message.At.Before(t.opened) || !m.message.At.Before(t.expires) {
			return ErrUnavailable
		}
		m.message.At = m.message.At.UTC()
		t.messages = append(t.messages, m)
	}
	if errors.Join(rows.Err(), rows.Close()) != nil {
		return ErrUnavailable
	}
	return nil
}

func validSavedMessage(m savedMessage) bool {
	text, ok := plainText(m.message.Content)
	return (m.message.Author == Buyer || m.message.Author == Support) && validKey16(m.requestKey) && ok && text == m.message.Content && !m.message.At.IsZero()
}
