package gateway

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed fixed_fiat_off_schema.sql
var fixedFiatOffSchema string

// FixedFiatOffMigration is only the hard-OFF storage successor. It does not
// change the existing order shape/pricing rules, callback pointers or grants.
func FixedFiatOffMigration() database.Step {
	return database.Step{
		Name:   "fixed-fiat-hard-off-v1",
		DDL:    fixedFiatOffSchema,
		Grants: `GRANT SELECT ON huetix_m0.fixed_fiat_callback_versions TO {{runtime}};`,
	}
}

// CheckFixedFiatOffStorage is a read-only post-ledger admission on the normal
// application role. No order-history scan, schema repair, or activation.
func CheckFixedFiatOffStorage(parent context.Context, db *sql.DB) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	const q = `SELECT
	  (SELECT pg_catalog.count(*)=2 AND pg_catalog.bool_and(
	      CASE a.attname WHEN 'fixed_fiat_terms_v1' THEN a.atttypid='pg_catalog.jsonb'::pg_catalog.regtype
	      ELSE a.atttypid='pg_catalog.int8'::pg_catalog.regtype END
	      AND NOT a.attnotnull AND NOT a.atthasdef AND a.attidentity='' AND a.attgenerated=''
	      AND COALESCE(pg_catalog.cardinality(a.attacl),0)=0
	      AND NOT pg_catalog.has_column_privilege(a.attrelid,a.attnum,'UPDATE'))
	   FROM pg_catalog.pg_attribute a WHERE a.attrelid='huetix_m0.orders'::pg_catalog.regclass
	    AND a.attnum>0 AND NOT a.attisdropped
	    AND a.attname IN ('fixed_fiat_terms_v1','fixed_fiat_callback_version'))
	  AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c
	    WHERE c.conrelid='huetix_m0.orders'::pg_catalog.regclass AND c.conname='m0_fixed_fiat_orders_off_v1'
	      AND c.contype='c' AND c.convalidated AND c.conislocal AND NOT c.connoinherit
	      AND COALESCE(pg_catalog.to_jsonb(c)->>'conenforced','true')='true'
	      AND pg_catalog.convert_to(pg_catalog.pg_get_expr(c.conbin,c.conrelid,false),'UTF8')
	        =pg_catalog.convert_to('((fixed_fiat_terms_v1 IS NULL) AND (fixed_fiat_callback_version IS NULL))','UTF8'))
	  AND EXISTS (SELECT 1 FROM pg_catalog.pg_class p
	    WHERE p.oid='huetix_m0.fixed_fiat_callback_versions'::pg_catalog.regclass
	      AND p.relkind='r' AND p.relpersistence='p' AND NOT p.relispartition
	      AND NOT p.relrowsecurity AND NOT p.relforcerowsecurity
	      AND (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(
	          CASE a.attnum
	            WHEN 1 THEN a.attname='project_id' AND a.atttypid='pg_catalog.text'::pg_catalog.regtype
	            WHEN 2 THEN a.attname='version' AND a.atttypid='pg_catalog.int8'::pg_catalog.regtype
	            WHEN 3 THEN a.attname='profile' AND a.atttypid='pg_catalog.text'::pg_catalog.regtype
	            ELSE false END
	          AND a.attnotnull AND NOT a.atthasdef AND a.attidentity='' AND a.attgenerated=''
	          AND a.atttypmod=-1 AND a.attcollation=t.typcollation
	          AND COALESCE(pg_catalog.cardinality(a.attacl),0)=0)
	        FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_type t ON t.oid=a.atttypid
	        WHERE a.attrelid=p.oid AND a.attnum>0 AND NOT a.attisdropped)
	      AND (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and((
	          c.convalidated AND c.conislocal AND c.coninhcount=0 AND c.conparentid=0
	          AND NOT c.condeferrable AND NOT c.condeferred
	          AND COALESCE(pg_catalog.to_jsonb(c)->>'conenforced','true')='true'
	          AND CASE c.contype
	            WHEN 'p' THEN c.conname='fixed_fiat_callback_versions_pkey' AND c.conkey=ARRAY[1,2]::pg_catalog.int2[]
	            WHEN 'f' THEN c.conname='fixed_fiat_callback_versions_project_id_version_fkey'
	              AND c.conkey=ARRAY[1,2]::pg_catalog.int2[]
	              AND c.confrelid='huetix_m0.callback_versions'::pg_catalog.regclass
	              AND c.confkey=ARRAY[
	                (SELECT a.attnum FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.confrelid AND NOT a.attisdropped AND a.attname='project_id'),
	                (SELECT a.attnum FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.confrelid AND NOT a.attisdropped AND a.attname='version')]
	              AND c.confmatchtype='s' AND c.confupdtype='a' AND c.confdeltype='a'
	            WHEN 'c' THEN c.conname='fixed_fiat_callback_versions_profile_check'
	              AND c.conkey=ARRAY[3]::pg_catalog.int2[] AND NOT c.connoinherit
	              AND pg_catalog.convert_to(pg_catalog.pg_get_expr(c.conbin,c.conrelid,false),'UTF8')
	                =pg_catalog.convert_to('(profile = ''huetix-paid-v2''::text)','UTF8')
	            ELSE false END) IS TRUE)
	        FROM pg_catalog.pg_constraint c WHERE c.conrelid=p.oid AND c.contype IN ('p','f','c','u','x'))
	      AND pg_catalog.has_table_privilege(p.oid,'SELECT')
	      AND NOT pg_catalog.has_table_privilege(p.oid,'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES')
	      AND NOT pg_catalog.has_any_column_privilege(p.oid,'INSERT,UPDATE,REFERENCES')
	      AND NOT EXISTS (
	        SELECT 1 FROM pg_catalog.aclexplode(COALESCE(p.relacl,pg_catalog.acldefault('r',p.relowner))) g
	        WHERE g.grantee<>p.relowner
	          AND (g.grantee<>(SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname=current_user)
	            OR g.privilege_type<>'SELECT' OR g.is_grantable)))
	  AND NOT EXISTS (SELECT 1 FROM huetix_m0.fixed_fiat_callback_versions)`
	invalid := errors.New("fixed fiat hard-OFF storage does not match the installed profile")
	if db == nil {
		return invalid
	}
	// These code-owned CHECK expressions have exact deparsed witnesses with a
	// fixed path. Compare bytes, never normalize inside a quoted literal.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return invalid
	}
	defer tx.Rollback()
	var admitted bool
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog"); err != nil ||
		tx.QueryRowContext(ctx, q).Scan(&admitted) != nil || !admitted {
		return invalid
	}
	return nil
}
