package checkoutsupport

import (
	"context"
	"database/sql"
	_ "embed"
	"strings"
	"time"
)

//go:embed ticket-lifecycle-v3-fresh.sql
var lifecycleFreshDDL string

// PostgresFreshLifecycleStorageDDL starts with CREATE SCHEMA and is only
// for the same transaction as the separately authorized native fresh
// provisioner. It cannot upgrade, repair or replace an existing schema.
func PostgresFreshLifecycleStorageDDL() string {
	return PostgresStorageDDL() + "\n" + lifecycleFreshDDL
}

func PostgresLifecycleGrants(role string) (string, error) {
	if !roleName.MatchString(role) {
		return "", ErrInvalid
	}
	return `GRANT SELECT, INSERT ON TABLE huetix_checkout_support.ticket_lifecycle TO "` + role + `";`, nil
}

// This check supplements, never replaces, NewPostgresStore's runtime probe.
// A missing, drifted or partially installed relation is not an open ticket.
const pgLifecycleAdmission = `
SELECT EXISTS (
 SELECT FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname='huetix_checkout_support' AND c.relname='ticket_lifecycle'
  AND pg_catalog.obj_description(n.oid,'pg_namespace')='huetix-checkout-support-storage-v3'
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_class r
                  WHERE r.relnamespace=n.oid AND r.relname='read_receipt')
  AND (SELECT pg_catalog.count(*)=2 AND pg_catalog.bool_and(
           guard.attnotnull AND NOT guard.attisdropped AND NOT guard.atthasdef
           AND guard.attidentity='' AND guard.attgenerated='' AND guard.atttypid='pg_catalog.int4'::pg_catalog.regtype
           AND NOT EXISTS(SELECT FROM pg_catalog.pg_attrdef d WHERE d.adrelid=guard.attrelid AND d.adnum=guard.attnum)
           AND NOT EXISTS(SELECT FROM pg_catalog.aclexplode(base.relacl) a
              WHERE a.grantee NOT IN (base.relowner,current_user::pg_catalog.regrole)))
       FROM pg_catalog.pg_class base JOIN pg_catalog.pg_attribute guard ON guard.attrelid=base.oid
       WHERE base.relnamespace=n.oid AND (
           (base.relname='ticket' AND guard.attname='lifecycle_profile' AND guard.attnum=8) OR
           (base.relname='message' AND guard.attname='lifecycle_revision' AND guard.attnum=9)))
  AND c.relowner=n.nspowner AND current_user=session_user AND c.relowner<>current_user::pg_catalog.regrole
  AND c.relkind='r' AND c.relpersistence='p'
  AND NOT (c.relispartition OR c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules OR c.relhassubclass)
  AND pg_catalog.obj_description(c.oid,'pg_class')='huetix-ticket-lifecycle-v1'
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger g WHERE g.tgrelid=c.oid AND NOT g.tgisinternal)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_rewrite rw WHERE rw.ev_class=c.oid)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits i WHERE i.inhrelid=c.oid)
  AND pg_catalog.has_table_privilege(c.oid,'SELECT') AND pg_catalog.has_table_privilege(c.oid,'INSERT')
  AND NOT pg_catalog.has_table_privilege(c.oid,'UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION')
  AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) a
       WHERE a.grantee NOT IN (c.relowner,current_user::pg_catalog.regrole))
  AND (SELECT pg_catalog.count(*)=5 AND pg_catalog.bool_and(a.attnotnull AND NOT a.attisdropped
       AND a.atttypmod=-1 AND NOT a.atthasdef AND a.attidentity='' AND a.attgenerated=''
       AND COALESCE(pg_catalog.cardinality(a.attacl),0)=0
       AND a.attname::text=(ARRAY['project_id','trade_id','ticket_id','revision','last_seq'])[a.attnum]
       AND CASE WHEN a.attnum<=3 THEN a.atttypid='pg_catalog.text'::pg_catalog.regtype
              AND a.attcollation='pg_catalog."C"'::pg_catalog.regcollation
            ELSE a.atttypid='pg_catalog.int4'::pg_catalog.regtype END)
       FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0)
  AND EXISTS (SELECT FROM pg_catalog.pg_constraint k WHERE k.conrelid=c.oid
       AND k.contype='p' AND k.convalidated AND k.conenforced AND k.conkey=ARRAY[1,2,3,4]::pg_catalog.int2[] AND NOT k.condeferrable)
  AND EXISTS (SELECT FROM pg_catalog.pg_constraint k WHERE k.conrelid=c.oid AND k.contype='f'
       AND k.confrelid=pg_catalog.to_regclass('huetix_checkout_support.message')
       AND k.conkey=ARRAY[1,2,3,5]::pg_catalog.int2[] AND k.confkey=ARRAY[1,2,3,4]::pg_catalog.int2[]
       AND k.confdeltype='c' AND k.convalidated AND k.conenforced AND NOT k.condeferrable)
)
`

// NewLifecycleV1Store selects the separately installed, lifecycle-only
// support profile. Normal construction still admits only web storage v2.
// Reuse the stock role and ACL checks in the same PostgreSQL snapshot.
func NewLifecycleV1Store(parent context.Context, db *sql.DB) (*PostgresStore, error) {
	const old = "'huetix-checkout-support-storage-v2'"
	const next = "'huetix-checkout-support-storage-v3'"
	if parent == nil || db == nil || strings.Count(supportRuntimeScope, old) != 1 {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	probe := strings.Replace(supportRuntimeScope, old, next, 1)
	// One statement, one PostgreSQL snapshot, one actor for both checks.
	var ok bool
	query := "SELECT (" + probe + ") AND (" + pgLifecycleAdmission + ")"
	if err := db.QueryRowContext(ctx, query).Scan(&ok); err != nil || !ok {
		return nil, ErrUnavailable
	}
	return &PostgresStore{db: db, lifecycleV1: true}, nil
}
