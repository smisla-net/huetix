package tonworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

// SharedRetryProvision pins an independently selected database and one
// provider budget, using the existing separate migration-owner connection.
type SharedRetryProvision struct {
	Database    string
	DatabaseOID uint32
	RuntimeRole string
	Budget      [16]byte
	Anchor      [16]byte
	CoreHistory []database.Step
	Initialize  bool // explicit first enrollment only; default is verification
}

var ErrSharedRetryProvision = errors.New("TON shared Retry-After preparation refused")

const pgSharedRetryDisallowedRole = `(e.rolsuper OR e.rolcreatedb OR e.rolcreaterole OR e.rolreplication OR e.rolbypassrls
	           OR e.rolname IN ('pg_write_all_data','pg_maintain','pg_read_server_files',
	                            'pg_write_server_files','pg_execute_server_program'))`

const provisionRetrySchema = `
	CREATE SCHEMA huetix_ton_ops;
	REVOKE ALL ON SCHEMA huetix_ton_ops FROM PUBLIC;
	CREATE TABLE huetix_ton_ops.shared_retry_v1 (
		budget_id bytea PRIMARY KEY CHECK (pg_catalog.octet_length(budget_id)=16),
		deployment_anchor bytea NOT NULL CHECK (pg_catalog.octet_length(deployment_anchor)=16),
		retry_until timestamptz NOT NULL CHECK (pg_catalog.isfinite(retry_until)));
	REVOKE ALL ON TABLE huetix_ton_ops.shared_retry_v1 FROM PUBLIC;`

// ProvisionSharedRetry serves only an explicit offline command. A rerun can
// verify the original enrollment, never replace it, add a row, reset a hold
// or repair missing storage.
func ProvisionSharedRetry(ctx context.Context, db *sql.DB, p SharedRetryProvision) error {
	refuse := func(stage string) error { return fmt.Errorf("%w: %s", ErrSharedRetryProvision, stage) }
	zero := [16]byte{}
	if db == nil || p.Database == "" || p.DatabaseOID == 0 || p.RuntimeRole == "" ||
		p.Budget == zero || p.Anchor == zero || p.Budget == p.Anchor || len(p.CoreHistory) < 7 {
		return refuse("required target, role and distinct enrollment pins")
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(bounded, &sql.TxOptions{ReadOnly: !p.Initialize})
	if err != nil {
		return refuse("transaction")
	}
	defer tx.Rollback()
	// Same advisory lock as database.Migrate; no optional ledger entry.
	if _, err := tx.ExecContext(bounded, `SET LOCAL lock_timeout='1s'; SET LOCAL synchronous_commit=on; `+
		pgSharedRetrySearchPath+`; SELECT pg_catalog.pg_advisory_xact_lock(79544089313281)`); err != nil {
		return refuse("preparation lock")
	}
	var safe, exists bool
	err = tx.QueryRowContext(bounded, `
	SELECT d.oid::pg_catalog.int8=$2::pg_catalog.int8 AND session_user=current_user AND o.rolname=current_user
	  AND NOT (o.rolsuper OR o.rolcreatedb OR o.rolcreaterole OR o.rolreplication OR o.rolbypassrls)
	  AND r.rolcanlogin AND r.oid<>o.oid AND NOT pg_catalog.pg_has_role(r.oid,o.oid,'MEMBER')
	  AND NOT pg_catalog.pg_is_in_recovery() AND pg_catalog.current_setting('default_transaction_read_only')='off'
	  AND pg_catalog.current_setting('fsync')='on'
	  AND NOT pg_catalog.has_database_privilege(r.oid,d.oid,'CREATE')
	  AND NOT EXISTS (SELECT FROM pg_catalog.pg_namespace n WHERE pg_catalog.left(n.nspname::pg_catalog.text,3)<>'pg_'
	        AND n.nspname<>'information_schema' AND pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE'))
	  AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles e WHERE
	        `+pgSharedRetryDisallowedRole+`
	        AND pg_catalog.pg_has_role(r.oid,e.oid,'MEMBER'))
	  AND EXISTS (SELECT FROM pg_catalog.pg_namespace n WHERE n.nspname='huetix_m0' AND n.nspowner=o.oid),
	  pg_catalog.to_regnamespace('huetix_ton_ops') IS NOT NULL
	FROM pg_catalog.pg_database d JOIN pg_catalog.pg_roles o ON o.oid=d.datdba JOIN pg_catalog.pg_roles r ON r.rolname::pg_catalog.text=$3
	WHERE d.datname=pg_catalog.current_database() AND d.datname::pg_catalog.text=$1`, p.Database, int64(p.DatabaseOID), p.RuntimeRole).
		Scan(&safe, &exists)
	if err != nil || !safe {
		return refuse("database or migration/runtime authority")
	}
	if !exactRetryCoreHistory(bounded, tx, p.RuntimeRole, p.CoreHistory) {
		return refuse("installed core history")
	}
	if p.Initialize == exists {
		return refuse("initialization requires an absent table; verification requires existing enrollment")
	}
	if p.Initialize {
		if _, err = tx.ExecContext(bounded, provisionRetrySchema); err != nil {
			return refuse("create optional table")
		}
		if _, err = tx.ExecContext(bounded, `INSERT INTO huetix_ton_ops.shared_retry_v1
			VALUES($1,$2,pg_catalog.clock_timestamp())`, p.Budget[:], p.Anchor[:]); err != nil {
			return refuse("initial enrollment")
		}
		role := pgx.Identifier{p.RuntimeRole}.Sanitize()
		if _, err = tx.ExecContext(bounded, `GRANT USAGE ON SCHEMA huetix_ton_ops TO `+role+
			`; GRANT SELECT,UPDATE(retry_until) ON TABLE huetix_ton_ops.shared_retry_v1 TO `+role); err != nil {
			return refuse("restricted runtime grants")
		}
	}
	if !validRetryProvision(bounded, tx, p.RuntimeRole) {
		return refuse("optional table ownership, shape or grants")
	}
	err = tx.QueryRowContext(bounded, `SELECT pg_catalog.count(*)=1 AND coalesce(pg_catalog.bool_and(budget_id=$1 AND deployment_anchor=$2
		AND pg_catalog.isfinite(retry_until) AND retry_until<=pg_catalog.clock_timestamp()+interval '24 hours'),false)
		FROM huetix_ton_ops.shared_retry_v1`, p.Budget[:], p.Anchor[:]).Scan(&safe)
	if err != nil || !safe {
		return refuse("persisted enrollment")
	}
	if err := tx.Commit(); err != nil || bounded.Err() != nil {
		return refuse("commit unconfirmed; verify using the same pins before use")
	}
	return nil
}

func exactRetryCoreHistory(ctx context.Context, tx *sql.Tx, runtime string, steps []database.Step) bool {
	rows, err := tx.QueryContext(ctx, `SELECT version,name,checksum,runtime_role::pg_catalog.text FROM huetix_m0.schema_migrations ORDER BY version`)
	if err != nil {
		return false
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var version int
		var name, sum, role string
		if err := rows.Scan(&version, &name, &sum, &role); err != nil || n >= len(steps) {
			return false
		}
		want := steps[n]
		if version != n+1 || name != want.Name || sum != fmt.Sprintf("%x", sha256.Sum256([]byte(want.DDL+"\x00"+want.Grants))) || runtime != role {
			return false
		}
		n++
	}
	return rows.Err() == nil && n == len(steps)
}

const pgSharedRetryCatalog = `
	SELECT n.nspowner=(SELECT datdba FROM pg_catalog.pg_database WHERE datname=pg_catalog.current_database()) AND c.relowner=n.nspowner
	  AND c.relkind='r' AND c.relpersistence='p' AND NOT (c.relrowsecurity OR c.relispartition OR c.relhasrules)
	  AND (SELECT pg_catalog.array_agg(attname::pg_catalog.text||':'||atttypid::pg_catalog.regtype::pg_catalog.text ORDER BY attnum)
	       FROM pg_catalog.pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped AND attnotnull
	       AND attgenerated='' AND attidentity='' AND NOT atthasdef)
	        = ARRAY['budget_id:bytea','deployment_anchor:bytea','retry_until:timestamp with time zone']
	  AND (SELECT pg_catalog.count(*)=3 FROM pg_catalog.pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped)
	  AND (SELECT pg_catalog.array_agg(pg_catalog.pg_get_constraintdef(oid) ORDER BY conname) FROM pg_catalog.pg_constraint
	       WHERE conrelid=c.oid AND convalidated AND contype IN ('c','p'))
	        = ARRAY['CHECK ((octet_length(budget_id) = 16))','CHECK ((octet_length(deployment_anchor) = 16))','PRIMARY KEY (budget_id)','CHECK (isfinite(retry_until))']
	  AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint WHERE conrelid=c.oid AND (NOT convalidated OR contype NOT IN ('c','n','p')))
	  AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger WHERE tgrelid=c.oid)
	  AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits WHERE inhrelid=c.oid OR inhparent=c.oid)
	  AND pg_catalog.has_schema_privilege(r.oid,n.oid,'USAGE')
	  AND pg_catalog.has_table_privilege(r.oid,c.oid,'SELECT') AND pg_catalog.has_column_privilege(r.oid,c.oid,'retry_until','UPDATE')
	  AND NOT pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE,USAGE WITH GRANT OPTION')
	  AND NOT pg_catalog.has_table_privilege(r.oid,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,SELECT WITH GRANT OPTION')
	  AND NOT pg_catalog.has_any_column_privilege(r.oid,c.oid,'INSERT,REFERENCES,SELECT WITH GRANT OPTION,UPDATE WITH GRANT OPTION')
	  AND NOT pg_catalog.has_column_privilege(r.oid,c.oid,'budget_id','UPDATE')
	  AND NOT pg_catalog.has_column_privilege(r.oid,c.oid,'deployment_anchor','UPDATE')
	  AND NOT CASE WHEN pg_catalog.current_setting('server_version_num')::pg_catalog.int4>=170000
	      THEN pg_catalog.has_table_privilege(r.oid,c.oid,'MAINTAIN') ELSE false END
	  AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(n.nspacl) a WHERE a.grantee<>n.nspowner
	      AND ROW(a.grantee,a.privilege_type,a.is_grantable) IS DISTINCT FROM ROW(r.oid,'USAGE'::pg_catalog.text,false))
	  AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) a WHERE a.grantee<>c.relowner
	      AND ROW(a.grantee,a.privilege_type,a.is_grantable) IS DISTINCT FROM ROW(r.oid,'SELECT'::pg_catalog.text,false))
	  AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute col CROSS JOIN LATERAL pg_catalog.aclexplode(col.attacl) a
	      WHERE col.attrelid=c.oid AND a.grantee<>c.relowner
	      AND ROW(col.attname::pg_catalog.text,a.grantee,a.privilege_type,a.is_grantable)
	          IS DISTINCT FROM ROW('retry_until'::pg_catalog.text,r.oid,'UPDATE'::pg_catalog.text,false))
	FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid JOIN pg_catalog.pg_roles r ON r.rolname::pg_catalog.text=`

const pgSharedRetryCatalogObject = ` WHERE n.nspname='huetix_ton_ops' AND c.relname='shared_retry_v1'`

func validRetryProvision(ctx context.Context, tx *sql.Tx, role string) bool {
	var ok bool
	err := tx.QueryRowContext(ctx, pgSharedRetryCatalog+"$1"+pgSharedRetryCatalogObject, role).Scan(&ok)
	return err == nil && ok
}
