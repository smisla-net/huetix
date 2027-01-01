package gateway

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed fixed_fiat_read_drain_schema.sql
var fixedFiatReadDrainSchema string

// Exact historical writer columns verified on real stock hard-OFF storage.
// Future columns must never be granted by a complement-of-denylist expression.
const fixedFiatReadDrainLegacyColumns = "trade_id project_id external_order_id chain_id token_contract recipient payable_raw price_usd rate_usd_per_usdt " +
	"base_usdt adjustment_usdt payable_usdt amount_policy quote_source_version quote_observed_at payment_url start_height callback_version " +
	"created_at expires_at status method ton_owner_raw ton_friendly ton_memo ton_rate_usd_per_asset ton_payable_amount " +
	"ton_payment_contract ton_payment_uri ton_start_lt ton_start_hash ton_jetton_wallet_raw ton_jetton_master_raw ton_receiving_account usdc_watch_recipient usdc_callback_profile " +
	"usdc_rate_usd_per_asset usdc_base_amount usdc_adjustment_amount usdc_payable_amount bnb_callback_profile bnb_recipient bnb_typed bnb_rate_usd_per_asset bnb_base_amount " +
	"bnb_adjustment_amount bnb_payable_amount tron_recipient_hex tron_recipient_base58 tron_start_height tron_rate tron_base tron_adjustment tron_amount " +
	"tron_callback_profile tron_typed eth_recipient_hex eth_recipient_display eth_start_height eth_rate eth_base eth_adjustment eth_amount " +
	"eth_callback_profile eth_typed eth_delegated_enrollment_id eth_legacy_watch_method"

// FixedFiatReadDrainMigration proposes a successor to the full hard-OFF
// installed prefix. Use only an installed-only migration gate with the
// full ordered predecessor. No grants, route admission, worker change or
// new issuance follows from this stored migration definition.
func FixedFiatReadDrainMigration() database.Step {
	return database.Step{
		Name: "fixed-fiat-read-drain-v1",
		DDL:  strings.Replace(fixedFiatReadDrainSchema, "__STOCK_COLUMNS__", fixedFiatReadDrainLegacyColumns, 1),
	}
}

var errFixedFiatAppendWindow = errors.New("fixed fiat OFF migration requires one writable isolated schema owner and inactive issuance")
var errFixedFiatAppendACL = errors.New("fixed fiat OFF migration refuses unexpected prior order privileges")

// FixedFiatOffAppendChecks is only for the explicit installed-tail command.
// All callbacks run in the existing migration lock transaction. A copy
// of the old order grants may be narrowed to the known 67 existing writer
// columns, never to a newly added typed field or to the issuer function.
// The externally held writer-off and start-admission fence must remain held
// through COMMIT, independently of the corroborating backend census.
func FixedFiatOffAppendChecks() database.InstalledTailChecks {
	return database.InstalledTailChecks{
		BeforeLedger: func(ctx context.Context, tx *sql.Tx, role string) error {
			return checkFixedFiatAppendWindow(ctx, tx, role, fixedFiatIssuerUnclassified)
		},
		Preflight: func(ctx context.Context, tx *sql.Tx, role string, current int) error {
			if current < 16 || current > 21 {
				return errFixedFiatAppendWindow
			}
			gate := fixedFiatIssuerAbsent
			if current == 21 {
				gate = fixedFiatIssuerOff
			}
			if err := checkFixedFiatAppendWindow(ctx, tx, role, gate); err != nil {
				return err
			}
			if current < 19 {
				return nil
			}
			return requireFixedFiatAppendACL(ctx, tx, role, current == 19)
		},
		BeforeStep: func(ctx context.Context, tx *sql.Tx, role string, next int) error {
			if next < 17 || next > 21 {
				return errFixedFiatAppendWindow
			}
			if err := checkFixedFiatAppendWindow(ctx, tx, role, fixedFiatIssuerAbsent); err != nil {
				return err
			}
			switch next {
			case 20:
				return narrowFixedFiatLegacyOrderInsert(ctx, tx, role)
			case 21:
				return requireFixedFiatAppendACL(ctx, tx, role, false)
			default:
				return nil
			}
		},
		BeforeCommit: func(ctx context.Context, tx *sql.Tx, role string, target int) error {
			if target != 21 {
				return errFixedFiatAppendWindow
			}
			if err := checkFixedFiatAppendWindow(ctx, tx, role, fixedFiatIssuerOff); err != nil {
				return err
			}
			return requireFixedFiatAppendACL(ctx, tx, role, false)
		},
	}
}

type fixedFiatAppendIssuerGate int16

const (
	fixedFiatIssuerUnclassified fixedFiatAppendIssuerGate = iota
	fixedFiatIssuerAbsent
	fixedFiatIssuerOff
)

const fixedFiatAppendWindowSQL = `
WITH s AS (
 SELECT n.oid AS ns,n.nspowner AS owner,r.oid AS runner,p.oid AS issuer
 FROM pg_catalog.pg_namespace n
 JOIN pg_catalog.pg_roles m ON m.oid=n.nspowner AND m.rolname=current_user
 JOIN pg_catalog.pg_roles r ON r.rolname=$1
 LEFT JOIN pg_catalog.pg_proc p ON p.oid=pg_catalog.to_regprocedure(
   'huetix_m0.issue_manual_rub_v1(text,text,text,text,bigint,bigint,jsonb)')
 WHERE n.nspname='huetix_m0' AND current_user=session_user AND m.oid<>r.oid
  AND m.rolcanlogin AND NOT (m.rolsuper OR m.rolcreaterole OR m.rolcreatedb
      OR m.rolreplication OR m.rolbypassrls)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members x WHERE x.member=m.oid)
  AND r.rolcanlogin AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreaterole OR r.rolcreatedb
      OR r.rolreplication OR r.rolbypassrls)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members x WHERE r.oid IN (x.member,x.roleid))
)
SELECT EXISTS (
 SELECT FROM s
 JOIN pg_catalog.pg_class l ON l.relnamespace=s.ns AND l.relname='schema_migrations'
 WHERE l.relowner=s.owner AND l.relkind='r' AND l.relpersistence='p' AND l.relnatts=4
  AND NOT (l.relispartition OR l.relrowsecurity OR l.relforcerowsecurity OR l.relhasrules OR l.relhastriggers)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits i WHERE l.oid IN (i.inhrelid,i.inhparent))
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger g WHERE g.tgrelid=l.oid)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_rewrite r WHERE r.ev_class=l.oid)
  AND (SELECT pg_catalog.count(*)=4 AND pg_catalog.bool_and(
    a.attnum>0 AND NOT a.attisdropped AND a.attnotnull AND NOT a.atthasdef AND a.attidentity=''
      AND a.attgenerated='' AND a.atttypmod=-1 AND a.attcollation=t.typcollation
      AND COALESCE(pg_catalog.cardinality(a.attacl),0)=0
      AND (a.attnum,a.attname::pg_catalog.text,a.atttypid) IN (
          (1,'version','pg_catalog.int4'::pg_catalog.regtype),
          (2,'name','pg_catalog.text'::pg_catalog.regtype),
          (3,'checksum','pg_catalog.text'::pg_catalog.regtype),
          (4,'runtime_role','pg_catalog.name'::pg_catalog.regtype)))
    FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_type t ON t.oid=a.atttypid
    WHERE a.attrelid=l.oid AND a.attnum>0)
  AND (SELECT pg_catalog.count(*)=1 AND pg_catalog.bool_and(g.grantee=s.runner AND g.grantor=s.owner
                    AND g.privilege_type='SELECT' AND NOT g.is_grantable)
       FROM pg_catalog.aclexplode(COALESCE(l.relacl,pg_catalog.acldefault('r',l.relowner))) g WHERE g.grantee<>s.owner)
  AND NOT pg_catalog.has_table_privilege(s.runner,l.oid,
           'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
  AND ` + database.SupportedPostgreSQL18SQL + `
  AND pg_catalog.getdatabaseencoding()='UTF8'
  AND NOT pg_catalog.pg_is_in_recovery()
  AND pg_catalog.current_setting('default_transaction_read_only')='off'
  AND pg_catalog.current_setting('transaction_read_only')='off'
  AND pg_catalog.current_setting('transaction_isolation')='read committed'
  AND pg_catalog.current_setting('session_replication_role')='origin'
  AND NOT pg_catalog.has_database_privilege(s.runner,pg_catalog.current_database(),'CREATE,CONNECT WITH GRANT OPTION')
  AND NOT pg_catalog.has_schema_privilege(s.runner,s.ns,'CREATE,USAGE WITH GRANT OPTION')
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_activity a
                  WHERE a.datname=pg_catalog.current_database() AND a.pid<>pg_catalog.pg_backend_pid())
  AND (
      $2::pg_catalog.int2=0
   OR ($2::pg_catalog.int2=1 AND s.issuer IS NULL)
   OR ($2::pg_catalog.int2=2 AND s.issuer IS NOT NULL
       AND NOT pg_catalog.has_function_privilege(s.runner,s.issuer,'EXECUTE,EXECUTE WITH GRANT OPTION')
       AND EXISTS (SELECT FROM pg_catalog.pg_proc p WHERE p.oid=s.issuer AND p.pronamespace=s.ns
          AND p.proowner=s.owner AND p.prosecdef AND p.provolatile='v'
          AND p.proconfig=ARRAY['search_path=pg_catalog, pg_temp','TimeZone=UTC','DateStyle=ISO, YMD']::pg_catalog.text[]
          AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc,'UTF8')),'hex')='3ecc9ee32feadec93634822b68db85010ed1725913482a9928aa2593f0fb4466'
          AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
                          WHERE a.grantee<>s.owner))
       AND (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(c.relowner=s.owner AND c.relkind='r'
            AND c.relpersistence='p' AND NOT c.relispartition AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity
            AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
                            WHERE a.grantee<>s.owner)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute at WHERE at.attrelid=c.oid
                            AND at.attnum>0 AND NOT at.attisdropped AND COALESCE(pg_catalog.cardinality(at.attacl),0)<>0))
           FROM pg_catalog.pg_class c WHERE c.relnamespace=s.ns AND c.relname IN (
               'manual_rub_issue_installation_v1','manual_rub_issue_revision_v1','manual_rub_issue_head_v1'))
      )
  )
)
`

func checkFixedFiatAppendWindow(ctx context.Context, tx *sql.Tx, role string, issuer fixedFiatAppendIssuerGate) error {
	// PG caches backend status across successive reads in the same
	// transaction, even at READ COMMITTED. Clear that cached observation
	// in a separate statement before each independent census.
	if _, err := tx.ExecContext(ctx, "SELECT pg_catalog.pg_stat_clear_snapshot()"); err != nil {
		return errFixedFiatAppendWindow
	}
	var ok bool
	if tx.QueryRowContext(ctx, fixedFiatAppendWindowSQL, role, int16(issuer)).Scan(&ok) != nil || !ok {
		return errFixedFiatAppendWindow
	}
	return nil
}

// The old stock form has only table SELECT/INSERT, plus column UPDATE(status).
// The equivalent new form has the same SELECT and UPDATE(status), and the
// explicit 67 column INSERTs. Any extra/missing direct or effective authority
// refuses. Migration 20 then independently verifies the narrowed posture.
const fixedFiatLegacyOrderACLSQL = `
WITH s AS (
 SELECT r.oid AS role,o.oid AS orders,b.oid AS binding,n.nspowner AS owner,
        pg_catalog.string_to_array($2::pg_catalog.text,' ') AS legacy,
        pg_catalog.has_table_privilege(r.oid,o.oid,'INSERT') AS broad
 FROM pg_catalog.pg_namespace n
 JOIN pg_catalog.pg_class o ON o.relnamespace=n.oid AND o.relname='orders'
 JOIN pg_catalog.pg_class b ON b.relnamespace=n.oid AND b.relname='fixed_fiat_callback_versions'
 JOIN pg_catalog.pg_roles r ON r.rolname=$1
 WHERE n.nspname='huetix_m0'
  AND o.relowner=n.nspowner AND b.relowner=n.nspowner
  AND o.relkind='r' AND b.relkind='r' AND o.relpersistence='p' AND b.relpersistence='p'
  AND NOT (o.relispartition OR b.relispartition OR o.relrowsecurity OR b.relrowsecurity
           OR o.relforcerowsecurity OR b.relforcerowsecurity OR o.relhasrules OR b.relhasrules)
)
SELECT s.broad, (
  (SELECT count(*)=CASE WHEN s.broad THEN 3 ELSE 2 END
      AND count(*) FILTER (WHERE a.privilege_type='SELECT')=2
      AND count(DISTINCT c.oid) FILTER (WHERE a.privilege_type='SELECT')=2
      AND bool_and(a.grantor=s.owner AND a.grantee=s.role AND NOT a.is_grantable
              AND (a.privilege_type='SELECT' OR (s.broad AND c.oid=s.orders AND a.privilege_type='INSERT')))
   FROM pg_catalog.pg_class c
   CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
   WHERE c.oid IN (s.orders,s.binding) AND a.grantee<>s.owner)
  AND NOT pg_catalog.has_table_privilege(s.role,s.orders,'UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION')
  AND NOT pg_catalog.has_table_privilege(s.role,s.binding,'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
  AND NOT pg_catalog.has_any_column_privilege(s.role,s.binding,'INSERT,UPDATE,REFERENCES')
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute a WHERE a.attrelid=s.binding
      AND a.attnum>0 AND NOT a.attisdropped AND COALESCE(pg_catalog.cardinality(a.attacl),0)<>0)
  AND (SELECT count(*)=69 AND count(*) FILTER (WHERE a.attname::pg_catalog.text=ANY(s.legacy))=67
      AND count(*) FILTER (WHERE a.attname IN ('fixed_fiat_terms_v1','fixed_fiat_callback_version')
           AND NOT a.attnotnull AND NOT a.atthasdef AND a.attidentity='' AND a.attgenerated=''
           AND COALESCE(pg_catalog.cardinality(a.attacl),0)=0)=2
      AND bool_and(pg_catalog.has_column_privilege(s.role,s.orders,a.attnum,'SELECT')
           AND pg_catalog.has_column_privilege(s.role,s.orders,a.attnum,'INSERT')=(s.broad OR a.attname::pg_catalog.text=ANY(s.legacy))
           AND pg_catalog.has_column_privilege(s.role,s.orders,a.attnum,'UPDATE')=(a.attname='status')
           AND NOT pg_catalog.has_column_privilege(s.role,s.orders,a.attnum,
                'REFERENCES,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION,UPDATE WITH GRANT OPTION'))
     FROM pg_catalog.pg_attribute a WHERE a.attrelid=s.orders AND a.attnum>0 AND NOT a.attisdropped)
  AND (SELECT count(*)=CASE WHEN s.broad THEN 1 ELSE 68 END
     AND count(*) FILTER (WHERE g.privilege_type='UPDATE' AND a.attname='status')=1
     AND count(*) FILTER (WHERE g.privilege_type='INSERT')=CASE WHEN s.broad THEN 0 ELSE 67 END
     AND bool_and(a.attname::pg_catalog.text=ANY(s.legacy) AND g.grantee=s.role AND g.grantor=s.owner
             AND NOT g.is_grantable)
    FROM pg_catalog.pg_attribute a
    CROSS JOIN LATERAL pg_catalog.aclexplode(CASE WHEN pg_catalog.cardinality(a.attacl)>0 THEN a.attacl END) g
    WHERE a.attrelid=s.orders AND a.attnum>0 AND NOT a.attisdropped)
 ) IS TRUE
FROM s
`

func fixedFiatKnownAppendACL(ctx context.Context, tx *sql.Tx, role string) (broad bool, err error) {
	var known bool
	if tx.QueryRowContext(ctx, fixedFiatLegacyOrderACLSQL, role, fixedFiatReadDrainLegacyColumns).
		Scan(&broad, &known) != nil || !known {
		return false, errFixedFiatAppendACL
	}
	return broad, nil
}

func requireFixedFiatAppendACL(ctx context.Context, tx *sql.Tx, role string, permitBroad bool) error {
	broad, err := fixedFiatKnownAppendACL(ctx, tx, role)
	if err != nil || (broad && !permitBroad) {
		return errFixedFiatAppendACL
	}
	return nil
}

func narrowFixedFiatLegacyOrderInsert(ctx context.Context, tx *sql.Tx, role string) error {
	// The read-drain migration takes these same locks. The owner never
	// revokes or re-grants privileges against an unproven predecessor.
	if _, err := tx.ExecContext(ctx, "LOCK TABLE huetix_m0.orders, huetix_m0.fixed_fiat_callback_versions IN ACCESS EXCLUSIVE MODE NOWAIT"); err != nil {
		return errFixedFiatAppendWindow
	}
	broad, err := fixedFiatKnownAppendACL(ctx, tx, role)
	if err != nil || !broad {
		return err
	}
	id := pgx.Identifier{role}.Sanitize()
	if _, err := tx.ExecContext(ctx, "REVOKE INSERT ON TABLE huetix_m0.orders FROM "+id+" RESTRICT"); err != nil {
		return errFixedFiatAppendACL
	}
	legacy := strings.Join(strings.Fields(fixedFiatReadDrainLegacyColumns), ",")
	if _, err := tx.ExecContext(ctx, "GRANT INSERT ("+legacy+") ON TABLE huetix_m0.orders TO "+id); err != nil {
		return errFixedFiatAppendACL
	}
	return requireFixedFiatAppendACL(ctx, tx, role, false)
}
