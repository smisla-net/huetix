package checkoutsupport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"errors"
	"strconv"
	"strings"
	"time"
)

//go:embed read_receipts.sql
var readReceiptsDDL string

var _ receiptStore = (*PostgresStore)(nil)

// Probe at explicit startup admission and after current ticket access.
// Old web installations still serve their original chat without it.
const pgReadReceiptScope = `
SELECT EXISTS (
 SELECT FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_catalog.pg_roles r ON r.rolname=current_user
 WHERE n.nspname='huetix_checkout_support' AND c.relname='read_receipt'
   AND c.relowner=n.nspowner AND c.relowner<>r.oid AND current_user=session_user
   AND pg_catalog.obj_description(c.oid,'pg_class')='huetix-checkout-support-read-receipt-v1'
   AND c.relkind='r' AND c.relpersistence='p'
   AND NOT(c.relispartition OR c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules OR c.relhassubclass)
   AND NOT EXISTS(SELECT FROM pg_catalog.pg_trigger g WHERE g.tgrelid=c.oid AND NOT g.tgisinternal)
   AND pg_catalog.has_table_privilege(r.oid,c.oid,'SELECT')
   AND pg_catalog.has_table_privilege(r.oid,c.oid,'INSERT')
   AND NOT pg_catalog.has_table_privilege(r.oid,c.oid,'UPDATE,DELETE,TRUNCATE,TRIGGER,MAINTAIN,REFERENCES,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION')
   AND NOT EXISTS(SELECT FROM pg_catalog.aclexplode(c.relacl) acl WHERE acl.grantee NOT IN(c.relowner,r.oid))
   AND (SELECT pg_catalog.count(*)=5 AND pg_catalog.bool_and(
         a.attnotnull AND NOT a.atthasdef AND NOT a.attisdropped AND a.attgenerated='' AND a.attidentity=''
         AND coalesce(pg_catalog.cardinality(a.attacl),0)=0 AND a.atttypmod=-1
         AND a.attname=(ARRAY['project_id','trade_id','ticket_id','seq','read_at'])[a.attnum]
         AND CASE WHEN a.attnum<=3 THEN a.atttypid='pg_catalog.text'::pg_catalog.regtype
                  AND a.attcollation='pg_catalog."C"'::pg_catalog.regcollation
                  WHEN a.attnum=4 THEN a.atttypid='pg_catalog.int4'::pg_catalog.regtype
                  ELSE a.atttypid='pg_catalog.timestamptz'::pg_catalog.regtype END)
       FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0)
   AND EXISTS(SELECT FROM pg_catalog.pg_constraint k
       WHERE k.conrelid=c.oid AND k.contype='p' AND k.convalidated AND NOT k.condeferrable
         AND k.conkey=ARRAY[1,2,3,4]::pg_catalog.int2[])
   AND EXISTS(SELECT FROM pg_catalog.pg_constraint k
       WHERE k.conrelid=c.oid AND k.contype='f' AND k.convalidated AND NOT k.condeferrable
         AND k.confrelid=pg_catalog.to_regclass('huetix_checkout_support.message') AND k.confdeltype='c'
         AND k.conkey=ARRAY[1,2,3,4]::pg_catalog.int2[] AND k.confkey=k.conkey)
)
`

// One statement checks every requested seq before inserting anything.
// Conflicting rows keep the original server timestamp, even on an ACK retry.
const pgMarkReadReceipts = `
WITH stamp AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at),
 wanted AS MATERIALIZED (
   SELECT pg_catalog.unnest(pg_catalog.string_to_array($4::pg_catalog.text,',')::pg_catalog.int4[]) AS seq
 ),
 eligible AS MATERIALIZED (
   SELECT m.project_id,m.trade_id,m.ticket_id,m.seq,stamp.at
   FROM huetix_checkout_support.message m
   JOIN huetix_checkout_support.ticket t USING(project_id,trade_id,ticket_id)
   JOIN wanted w ON w.seq=m.seq CROSS JOIN stamp
   WHERE m.project_id=$1 AND m.trade_id=$2 AND m.ticket_id=$3 AND m.author=$5 AND t.web_epoch=$6
     AND m.created_at>=t.opened_at AND m.created_at<=stamp.at AND stamp.at<t.expires_at
 ),
 added AS (
   INSERT INTO huetix_checkout_support.read_receipt(project_id,trade_id,ticket_id,seq,read_at)
   SELECT * FROM eligible
   WHERE (SELECT pg_catalog.count(*) FROM eligible)=(SELECT pg_catalog.count(*) FROM wanted)
   ON CONFLICT (project_id,trade_id,ticket_id,seq) DO NOTHING RETURNING seq
 )
SELECT (SELECT pg_catalog.count(*) FROM eligible), (SELECT pg_catalog.count(*) FROM added)
`

const pgReadReceipts = `
SELECT r.seq,r.read_at,m.created_at
FROM huetix_checkout_support.read_receipt r
JOIN huetix_checkout_support.message m USING (project_id,trade_id,ticket_id,seq)
WHERE r.project_id=$1 AND r.trade_id=$2 AND r.ticket_id=$3
ORDER BY r.seq LIMIT 65
`

const pgReadReceiptActive = `
SELECT EXISTS (SELECT FROM huetix_checkout_support.ticket
 WHERE project_id=$1 AND trade_id=$2 AND ticket_id=$3 AND web_epoch=$4
   AND opened_at<=pg_catalog.clock_timestamp() AND expires_at>pg_catalog.clock_timestamp())
`

func (s *PostgresStore) readReceipts(parent context.Context, a receiptAccess, visible []uint64) ([]readReceipt, error) {
	if s == nil || s.db == nil || parent == nil || a.check == nil || !a.scope.valid() || !validKey16(a.id.value) ||
		(a.incoming != Buyer && a.incoming != Support) {
		return nil, ErrAccess
	}
	var requested strings.Builder
	for i, seq := range visible {
		if seq == 0 || seq > MaxMessagesPerTicket || i > 0 && seq <= visible[i-1] {
			return nil, ErrAccess
		}
		if i > 0 {
			requested.WriteByte(',')
		}
		requested.WriteString(strconv.FormatUint(seq, 10))
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	tx, err := s.openTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if len(visible) == 0 {
		if _, err = tx.ExecContext(ctx, "SET TRANSACTION READ ONLY"); err != nil {
			return nil, ErrUnavailable
		}
	}
	// Use the same order as appends: hold the policy epoch through commit,
	// then serialize the ticket. Never fetch the message body or request key.
	epoch, err := activeWebPolicyEpoch(ctx, tx, a.scope)
	if err != nil {
		return nil, err
	}
	if err = lockSupportKey(ctx, tx, "ticket", a.scope, a.id); err != nil {
		return nil, ErrUnavailable
	}
	project, trade, id := a.scope.project, a.scope.trade, a.id.value
	var digest []byte
	var opened, expires, now time.Time
	err = tx.QueryRowContext(ctx, pgReadTicket, project, trade, id, epoch).Scan(&digest, &opened, &expires, &now)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAccess
	}
	if err != nil || len(digest) != sha256.Size || now.IsZero() || opened.IsZero() || !expires.Equal(opened.Add(TicketTTL)) {
		return nil, ErrUnavailable
	}
	if now.Before(opened) || !now.Before(expires) || a.check(ctx, digest) != nil ||
		a.proof.verify(epoch, now, expires, a.incoming, visible) != nil {
		return nil, ErrAccess
	}
	var admitted bool
	if tx.QueryRowContext(ctx, pgReceiptOnlyV2).Scan(&admitted) != nil || !admitted {
		return nil, ErrUnavailable
	}
	if len(visible) > 0 {
		var eligible, added int
		err = tx.QueryRowContext(ctx, pgMarkReadReceipts, project, trade, id, requested.String(),
			string(a.incoming), epoch).Scan(&eligible, &added)
		if err != nil || added < 0 || added > eligible {
			return nil, ErrUnavailable
		}
		if eligible != len(visible) {
			return nil, ErrAccess
		}
	}
	rows, err := tx.QueryContext(ctx, pgReadReceipts, project, trade, id)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	out := make([]readReceipt, 0, MaxMessagesPerTicket)
	var last uint64
	matched := 0
	for rows.Next() {
		var row readReceipt
		var created time.Time
		if rows.Scan(&row.Seq, &row.ReadAt, &created) != nil || row.Seq <= last || row.Seq > MaxMessagesPerTicket ||
			created.Before(opened) || row.ReadAt.Before(created) || !row.ReadAt.Before(expires) {
			return nil, ErrUnavailable
		}
		if matched < len(visible) && visible[matched] == row.Seq {
			matched++
		}
		last = row.Seq
		row.ReadAt = row.ReadAt.UTC()
		out = append(out, row)
	}
	if errors.Join(rows.Err(), rows.Close()) != nil || matched != len(visible) {
		return nil, ErrUnavailable
	}
	// Recheck authority after any waits and before committing a receipt.
	if a.check(ctx, digest) != nil {
		return nil, ErrAccess
	}
	var active bool
	if tx.QueryRowContext(ctx, pgReadReceiptActive, project, trade, id, epoch).Scan(&active) != nil {
		return nil, ErrUnavailable
	}
	if !active {
		return nil, ErrAccess
	}
	if a.incoming == Support {
		// An expired proof after a wait must roll back the entire batch.
		var finished time.Time
		if tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&finished) != nil {
			return nil, ErrUnavailable
		}
		if a.proof.verify(epoch, finished, expires, a.incoming, visible) != nil {
			return nil, ErrAccess
		}
	}
	if tx.Commit() != nil {
		return nil, ErrUnavailable
	}
	return out, nil
}
