package gateway

import (
	"context"
	"database/sql"
	_ "embed"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed fixed_fiat_manual_common_schema.sql
var fixedFiatManualCommonSchema string

// FixedFiatManualCommonMigration adds currency rules without seeding rates,
// callbacks or runtime permissions.
func FixedFiatManualCommonMigration() database.Step {
	return (database.Step{
		Name: "fixed-fiat-manual-common-v2",
		DDL:  fixedFiatManualCommonSchema,
	}).WithPostgreSQL18Admission()
}

// FixedFiatManualCommonAppendChecks admits only the exact already-installed
// RUB schema with issuance disabled, or its verified successor on replay. The normal
// migrator owns the advisory Tx lock. An externally held writer-off/start
// fence remains required: the independent refreshed census isn't a fence.
func FixedFiatManualCommonAppendChecks() database.InstalledTailChecks {
	prior := FixedFiatOffAppendChecks()
	check := func(ctx context.Context, tx *sql.Tx, role string, installed bool) error {
		// Verify schema owner/ledger shape, exact 67 legacy write columns,
		// current server/recovery state, prior capability OFF and no peers.
		if err := prior.Preflight(ctx, tx, role, int(FixedFiatRuntimeManual)); err != nil {
			return err
		}
		var ok bool
		if tx.QueryRowContext(ctx, fixedFiatCommonAppendAdmissionSQL, role, installed).Scan(&ok) != nil || !ok {
			return errFixedFiatAppendWindow
		}
		return nil
	}
	return database.InstalledTailChecks{
		BeforeLedger: prior.BeforeLedger,
		Preflight: func(ctx context.Context, tx *sql.Tx, role string, current int) error {
			if current != int(FixedFiatRuntimeManual) && current != int(FixedFiatRuntimeManualCommon) {
				return errFixedFiatAppendWindow
			}
			return check(ctx, tx, role, current == int(FixedFiatRuntimeManualCommon))
		},
		BeforeStep: func(ctx context.Context, tx *sql.Tx, role string, next int) error {
			if next != int(FixedFiatRuntimeManualCommon) {
				return errFixedFiatAppendWindow
			}
			return check(ctx, tx, role, false)
		},
		BeforeCommit: func(ctx context.Context, tx *sql.Tx, role string, target int) error {
			if target != int(FixedFiatRuntimeManualCommon) {
				return errFixedFiatAppendWindow
			}
			return check(ctx, tx, role, true)
		},
	}
}

const fixedFiatCommonAppendAdmissionSQL = `
WITH scope AS (
 SELECT n.oid AS ns,n.nspowner AS own,r.oid AS runner
 FROM pg_catalog.pg_namespace n,pg_catalog.pg_roles r
 WHERE n.nspname='huetix_m0' AND r.rolname=$1
),
 relations AS (
 SELECT c.*,s.own,s.runner FROM pg_catalog.pg_class c JOIN scope s ON s.ns=c.relnamespace
 WHERE c.relname IN ('manual_fiat_installation_v2','manual_fiat_rule_revision_v2','manual_fiat_rule_head_v2')
 ),
 functions AS (
 SELECT p.*,s.own,s.runner FROM pg_catalog.pg_proc p JOIN scope s ON s.ns=p.pronamespace
 WHERE p.proname IN ('manual_fiat_minor_scale_v2','manual_fiat_utc_v2','manual_fiat_rule_fence_v2',
   'manual_fiat_role_v2','manual_fiat_select_v2','read_manual_fiat_rule_v2','issue_manual_fiat_v2')
 )
SELECT CASE WHEN NOT $2::pg_catalog.bool THEN
 (SELECT pg_catalog.count(*)=0 FROM relations) AND (SELECT pg_catalog.count(*)=0 FROM functions)
 ELSE (
 (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(relowner=own AND relkind='r' AND relpersistence='p'
   AND NOT(relispartition OR relrowsecurity OR relforcerowsecurity OR relhasrules)
   AND NOT pg_catalog.has_table_privilege(runner,oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
   AND NOT pg_catalog.has_any_column_privilege(runner,oid,'SELECT,INSERT,UPDATE,REFERENCES')
   AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(CASE WHEN relacl IS NULL THEN pg_catalog.acldefault('r',relowner)
      WHEN pg_catalog.cardinality(relacl)>0 THEN relacl END) a WHERE a.grantee<>own)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute y WHERE y.attrelid=relations.oid AND y.attnum>0
     AND NOT y.attisdropped AND COALESCE(pg_catalog.cardinality(y.attacl),0)<>0))
 FROM relations)
 AND (SELECT pg_catalog.count(*)=7 AND pg_catalog.count(DISTINCT proname)=7 AND pg_catalog.bool_and(
   proowner=own AND NOT pg_catalog.has_function_privilege(runner,oid,'EXECUTE,EXECUTE WITH GRANT OPTION')
   AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(CASE WHEN proacl IS NULL THEN pg_catalog.acldefault('f',proowner)
      WHEN pg_catalog.cardinality(proacl)>0 THEN proacl END) a WHERE a.grantee<>own))
 FROM functions)
 AND EXISTS (SELECT FROM huetix_m0.schema_migrations WHERE version=22 AND name='fixed-fiat-manual-common-v2'
   AND checksum='` + fixedFiatRuntimeManualCommonSHA + `' AND runtime_role=$1)
 ) IS TRUE END
`
