package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/notificationcapture"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

// FixedFiatRuntimeProfile selects the exact installed prefix to attest. It
// does not select a migration, start a worker, or authorize any new invoice.
type FixedFiatRuntimeProfile uint8

const (
	FixedFiatRuntimeReadDrain    FixedFiatRuntimeProfile = 20
	FixedFiatRuntimeManual       FixedFiatRuntimeProfile = 21
	FixedFiatRuntimeManualCommon FixedFiatRuntimeProfile = 22
)

// FixedFiatManualCommonCatalogSHA256 is the pinned catalog measured on fresh
// PostgreSQL 18.6 with the eight-digit TON memo constraint. Runtime checks
// independently validate permissions, the migration ledger and optional hooks.
const FixedFiatManualCommonCatalogSHA256 = "3eb59f8fb196bffcafaa4d6d6ffb160cb5473c1ed4b2b62959bf7e2fa7c0cb2d"

// FixedFiatRuntimePin is supplied by reviewed release code from a separately
// measured catalog witness for the exact profile. Never load it from the
// live database during admission, from a request, or from an environment
// setting. There is intentionally no fallback or accept-on-first-use pin.
type FixedFiatRuntimePin struct {
	Profile       FixedFiatRuntimeProfile
	CatalogSHA256 [sha256.Size]byte
	// RequireProjectInvoiceCreatedHook is a separate explicit installation profile
	// selection. It attests an already installed qualified optional hook.
	// The zero value retains the unmodified transition and query.
	RequireProjectInvoiceCreatedHook bool
	// RequireUTXOHook qualifies the optional shared order identity registry.
	// It does not configure a chain source or authorize new invoices.
	RequireUTXOHook bool
}

type FixedFiatRuntimeState struct {
	Profile FixedFiatRuntimeProfile
	// WriterCapability describes the exact SQL EXECUTE grant only. It is
	// not a policy/source/merchant readiness result or permission to mount
	// POST. The manual RUB profile can start in read-only mode without this grant.
	WriterCapability bool
}

var errFixedFiatRuntimeUnattested = errors.New("fixed fiat runtime profile could not be attested")

const (
	fixedFiatRuntimeOffSHA          = "0360ecd00f9e7b419b60872b758d38842e9479d674d7b12df69654cab267fae1"
	fixedFiatRuntimeDrainSHA        = "1559663262dc44b742e1edf9251ed7494213b40f97f01c45d3faae39a3715315"
	fixedFiatRuntimeManualSHA       = "ec5a47752050fb8c36d712b565b1e105fa2ea0c7c0065b4aebb24c5384a7e031"
	fixedFiatRuntimeManualCommonSHA = "57db21e2a2e971d632151a401f5d06f6f7764b490563e2a12265f53baaace977"
)

// CheckFixedFiatRuntime is a no-write guard for ordinary opt-in startup.
// Ledger, privileges and exact catalog definitions are observed in the same
// bounded read-only snapshot. The checkout/settler must still protect each
// transaction; this does not attest a live policy or provider.
func CheckFixedFiatRuntime(parent context.Context, db *sql.DB, steps []database.Step, want FixedFiatRuntimePin) (FixedFiatRuntimeState, error) {
	if parent == nil || db == nil || want.CatalogSHA256 == ([sha256.Size]byte{}) {
		return FixedFiatRuntimeState{}, errFixedFiatRuntimeUnattested
	}
	ledger, ok := fixedFiatRuntimeLedger(want.Profile, steps)
	if !ok {
		return FixedFiatRuntimeState{}, errFixedFiatRuntimeUnattested
	}
	if (want.RequireProjectInvoiceCreatedHook || want.RequireUTXOHook) && (want.Profile != FixedFiatRuntimeManualCommon ||
		hex.EncodeToString(want.CatalogSHA256[:]) != FixedFiatManualCommonCatalogSHA256) {
		return FixedFiatRuntimeState{}, errFixedFiatRuntimeUnattested
	}
	measured, writer, err := readSelectedFixedFiatRuntimeCatalog(parent, db, want, ledger)
	if err != nil {
		return FixedFiatRuntimeState{}, errFixedFiatRuntimeUnattested
	}
	return qualifyFixedFiatRuntimeSnapshot(want, measured, writer)
}

func qualifyFixedFiatRuntimeSnapshot(want FixedFiatRuntimePin, measured [sha256.Size]byte, writer bool) (FixedFiatRuntimeState, error) {
	if (want.Profile != FixedFiatRuntimeReadDrain && want.Profile != FixedFiatRuntimeManual && want.Profile != FixedFiatRuntimeManualCommon) ||
		want.CatalogSHA256 == ([sha256.Size]byte{}) || want.CatalogSHA256 != measured ||
		(writer && want.Profile != FixedFiatRuntimeManual && want.Profile != FixedFiatRuntimeManualCommon) {
		return FixedFiatRuntimeState{}, errFixedFiatRuntimeUnattested
	}
	return FixedFiatRuntimeState{Profile: want.Profile, WriterCapability: writer}, nil
}

type fixedFiatRuntimeLedgerStep struct {
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

func fixedFiatRuntimeLedger(profile FixedFiatRuntimeProfile, steps []database.Step) (string, bool) {
	if (profile != FixedFiatRuntimeReadDrain && profile != FixedFiatRuntimeManual && profile != FixedFiatRuntimeManualCommon) || len(steps) != int(profile) {
		return "", false
	}
	want := []fixedFiatRuntimeLedgerStep{
		{"fixed-fiat-hard-off-v1", fixedFiatRuntimeOffSHA},
		{"fixed-fiat-read-drain-v1", fixedFiatRuntimeDrainSHA},
		{"fixed-fiat-manual-rub-issuer-v1", fixedFiatRuntimeManualSHA},
		{"fixed-fiat-manual-common-v2", fixedFiatRuntimeManualCommonSHA},
	}
	ledger := make([]fixedFiatRuntimeLedgerStep, len(steps))
	for i, step := range steps {
		if step.Name == "" || len(step.Name) > 128 || step.DDL == "" {
			return "", false
		}
		digest := sha256.Sum256([]byte(step.DDL + "\x00" + step.Grants))
		ledger[i] = fixedFiatRuntimeLedgerStep{step.Name, hex.EncodeToString(digest[:])}
		if i >= 18 && ledger[i] != want[i-18] {
			return "", false
		}
	}
	raw, err := json.Marshal(ledger)
	return string(raw), err == nil
}

type fixedFiatRuntimeReadTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// This unexported measurement seam can also be used by a separately marked
// disposable catalog witness. It returns a digest, never schema bodies,
// credentials, policy rows, callback secrets or order data.
type fixedFiatRuntimeBeginTx interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

func readFixedFiatRuntimeCatalog(parent context.Context, db fixedFiatRuntimeBeginTx, profile FixedFiatRuntimeProfile, ledger string) ([sha256.Size]byte, bool, error) {
	return readSelectedFixedFiatRuntimeCatalog(parent, db, FixedFiatRuntimePin{Profile: profile}, ledger)
}

func readSelectedFixedFiatRuntimeCatalog(parent context.Context, db fixedFiatRuntimeBeginTx, pin FixedFiatRuntimePin, ledger string) ([sha256.Size]byte, bool, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return [sha256.Size]byte{}, false, errFixedFiatRuntimeUnattested
	}
	defer tx.Rollback()
	digest, writer, err := fixedFiatRuntimeSelectedCatalogInTx(ctx, tx, pin, ledger)
	if err == nil && pin.RequireUTXOHook && digest == pin.CatalogSHA256 && utxo.CheckIdentityBackfill(ctx, tx) != nil {
		return [sha256.Size]byte{}, false, errFixedFiatRuntimeUnattested
	}
	return digest, writer, err
}

func fixedFiatRuntimeCatalogInTx(ctx context.Context, tx fixedFiatRuntimeReadTx, profile FixedFiatRuntimeProfile, ledger string) ([sha256.Size]byte, bool, error) {
	var zero [sha256.Size]byte
	if _, err := tx.ExecContext(ctx, fixedFiatRuntimeCatalogPath); err != nil {
		return zero, false, errFixedFiatRuntimeUnattested
	}
	return fixedFiatRuntimeCatalogResult(ctx, tx, profile, fixedFiatRuntimeCatalogSQL, int(profile), ledger)
}

func fixedFiatRuntimeCatalogResult(ctx context.Context, tx fixedFiatRuntimeReadTx, profile FixedFiatRuntimeProfile, query string, args ...any) ([sha256.Size]byte, bool, error) {
	var zero [sha256.Size]byte
	var ok, writer bool
	var hash sql.NullString
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&ok, &writer, &hash); err != nil ||
		!ok || !hash.Valid || len(hash.String) != 2*sha256.Size || hash.String != strings.ToLower(hash.String) ||
		(profile != FixedFiatRuntimeManual && profile != FixedFiatRuntimeManualCommon && writer) {
		return zero, false, errFixedFiatRuntimeUnattested
	}
	var digest [sha256.Size]byte
	if n, err := hex.Decode(digest[:], []byte(hash.String)); err != nil || n != len(digest) || digest == zero {
		return zero, false, errFixedFiatRuntimeUnattested
	}
	return digest, writer, nil
}

// Exclude only the explicitly selected hooks that qualify within this
// snapshot. No hook OID comes from a caller or persists across transactions.
func fixedFiatRuntimeSelectedCatalogInTx(ctx context.Context, tx *sql.Tx, pin FixedFiatRuntimePin, ledger string) ([sha256.Size]byte, bool, error) {
	if !pin.RequireProjectInvoiceCreatedHook && !pin.RequireUTXOHook {
		return fixedFiatRuntimeCatalogInTx(ctx, tx, pin.Profile, ledger)
	}
	var zero [sha256.Size]byte
	if pin.Profile != FixedFiatRuntimeManualCommon || strings.Count(fixedFiatRuntimeCatalogSQL, fixedFiatRuntimeTriggerRows) != 1 {
		return zero, false, errFixedFiatRuntimeUnattested
	}
	if _, err := tx.ExecContext(ctx, fixedFiatRuntimeCatalogPath); err != nil {
		return zero, false, errFixedFiatRuntimeUnattested
	}
	args := []any{int(pin.Profile), ledger}
	var exclude []string
	if pin.RequireProjectInvoiceCreatedHook {
		var role string
		if err := tx.QueryRowContext(ctx, fixedFiatRuntimeCurrentRoleSQL).Scan(&role); err != nil {
			return zero, false, errFixedFiatRuntimeUnattested
		}
		oid, err := notificationcapture.CheckInvoiceCreatedHookInstalled(ctx, tx, role)
		if err != nil || oid == 0 {
			return zero, false, errFixedFiatRuntimeUnattested
		}
		args = append(args, int64(oid))
		exclude = append(exclude, fixedFiatRuntimeExactExcludedInvoiceHook)
	}
	var prefix, suffix string
	if pin.RequireUTXOHook {
		// The grant writer has a READ COMMITTED transaction. Qualify the
		// extension and measure the core in one statement so both see the
		// same catalogs even there.
		query, body, ok := utxo.IdentityHookCatalog(pin.RequireProjectInvoiceCreatedHook)
		if !ok {
			return zero, false, errFixedFiatRuntimeUnattested
		}
		args = append(args, body)
		prefix = "WITH utxo_identity_hook AS MATERIALIZED (" + query + ") SELECT measured.* FROM ("
		suffix = ") measured WHERE EXISTS (SELECT FROM utxo_identity_hook)"
		exclude = append(exclude, fixedFiatRuntimeExactExcludedUTXOHook)
	}
	q := strings.Replace(fixedFiatRuntimeCatalogSQL, fixedFiatRuntimeTriggerRows,
		fixedFiatRuntimeTriggerRows+strings.Join(exclude, ""), 1)
	return fixedFiatRuntimeCatalogResult(ctx, tx, pin.Profile, prefix+q+suffix, args...)
}

const fixedFiatRuntimeCurrentRoleSQL = "SELECT current_user::pg_catalog.text"
const fixedFiatRuntimeTriggerRows = "FROM tracked_tables t JOIN pg_catalog.pg_trigger g ON t.oid=g.tgrelid WHERE NOT g.tgisinternal"
const fixedFiatRuntimeExactExcludedInvoiceHook = " AND g.oid::pg_catalog.int8 <> $3::pg_catalog.int8"
const fixedFiatRuntimeExactExcludedUTXOHook = " AND g.oid::pg_catalog.int8 <> (SELECT oid FROM utxo_identity_hook)"

const fixedFiatRuntimeCatalogPath = "SET LOCAL search_path TO pg_catalog, pg_temp"

// Local and referencing foreign-key trigger rows are measured by semantic
// relation/constraint/function identities, never generated trigger names
// or allocated OIDs. Even a missing/disabled trigger and any rewrite rule
// forbid attestation; matching DDL names are not enough.
// The release fingerprint is deliberately insensitive to allocated OIDs,
// role *names* that differ between installations, and the allowed absence
// of the single writer EXECUTE grant. Exact ownership and effective grants
// are checked separately within this same snapshot. The canonical catalog
// encoding remains subject to runtime fingerprint verification on every
// supported PostgreSQL release, independently of the migration ledger.
const fixedFiatRuntimeCatalogSQL = `
WITH
 target AS (SELECT $1::pg_catalog.int4 AS profile),
 scope AS (
  SELECT n.oid AS nsp,n.nspowner AS own,r.oid AS actor
  FROM pg_catalog.pg_namespace n,pg_catalog.pg_roles r
  WHERE n.nspname='huetix_m0' AND r.rolname=current_user AND current_user=session_user
   AND r.oid<>n.nspowner AND r.rolcanlogin
   AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members m WHERE r.oid IN (m.roleid,m.member))
   AND EXISTS (SELECT FROM pg_catalog.pg_roles o WHERE o.oid=n.nspowner AND o.rolcanlogin
     AND NOT(o.rolsuper OR o.rolcreatedb OR o.rolcreaterole OR o.rolreplication OR o.rolbypassrls))
   AND pg_catalog.has_schema_privilege(r.oid,n.oid,'USAGE')
   AND NOT pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE,USAGE WITH GRANT OPTION')
   AND NOT pg_catalog.has_database_privilege(r.oid,pg_catalog.current_database(),'CREATE,CONNECT WITH GRANT OPTION')
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_namespace nn WHERE nn.nspname NOT LIKE 'pg_%'
      AND nn.nspname<>'information_schema' AND pg_catalog.has_schema_privilege(r.oid,nn.oid,'CREATE'))
 ),
 expected_ledger AS (
  SELECT n::pg_catalog.int4 AS version,j->>'name' AS name,j->>'checksum' AS checksum
  FROM pg_catalog.jsonb_array_elements($2::pg_catalog.jsonb) WITH ORDINALITY e(j,n)
 ),
 tracked_tables AS (
  SELECT o.*,s.own,s.actor,(o.relname IN ('orders','fixed_fiat_callback_versions')) AS shared
  FROM pg_catalog.pg_class o JOIN scope s ON s.nsp=o.relnamespace
  WHERE o.relname IN ('orders','fixed_fiat_callback_versions','manual_rub_issue_installation_v1',
     'manual_rub_issue_head_v1','manual_rub_issue_revision_v1')
   OR ($1=22 AND o.relname IN ('manual_fiat_installation_v2','manual_fiat_rule_head_v2','manual_fiat_rule_revision_v2'))
 ),
 cols AS (
  SELECT a.*,t.relname,t.actor,t.own,t.shared
  FROM tracked_tables t JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid
  WHERE a.attnum>0 AND NOT a.attisdropped
 ),
 col_acl AS (
  SELECT c.attname,c.relname,c.actor,c.own,g.*
  FROM cols c CROSS JOIN LATERAL pg_catalog.aclexplode(CASE WHEN pg_catalog.cardinality(c.attacl)>0 THEN c.attacl END) g
 ),
 rel_acl AS (
  SELECT t.relname,t.actor,t.own,t.shared,g.*
  FROM tracked_tables t CROSS JOIN LATERAL
    pg_catalog.aclexplode(CASE WHEN t.relacl IS NULL THEN pg_catalog.acldefault('r',t.relowner)
      WHEN pg_catalog.cardinality(t.relacl)>0 THEN t.relacl END) g
 ),
 fk_scope AS (
  SELECT k.oid,k.conname,k.conrelid,k.confrelid,
     src_ns.nspname AS src_schema,src.relname AS src_table,
     dst_ns.nspname AS dst_schema,dst.relname AS dst_table
  FROM pg_catalog.pg_constraint k
  JOIN pg_catalog.pg_class src ON src.oid=k.conrelid JOIN pg_catalog.pg_namespace src_ns ON src_ns.oid=src.relnamespace
  JOIN pg_catalog.pg_class dst ON dst.oid=k.confrelid JOIN pg_catalog.pg_namespace dst_ns ON dst_ns.oid=dst.relnamespace
  WHERE k.contype='f' AND EXISTS (SELECT FROM tracked_tables t WHERE t.oid IN (k.conrelid,k.confrelid))
 ),
 fk_internal AS (
  SELECT k.oid AS constraint_oid,k.src_schema,k.src_table,k.dst_schema,k.dst_table,k.conname,
     rel_ns.nspname AS trigger_schema,rel.relname AS trigger_table,
     proc_ns.nspname AS func_schema,proc.proname AS func_name,
     g.tgtype,g.tgenabled AS enabled,g.tgdeferrable,g.tginitdeferred,
     CASE WHEN g.tgconstrrelid=k.conrelid THEN 'source'
          WHEN g.tgconstrrelid=k.confrelid THEN 'target'
          ELSE '' END AS constr_rel
  FROM fk_scope k JOIN pg_catalog.pg_trigger g ON g.tgconstraint=k.oid
  JOIN pg_catalog.pg_class rel ON rel.oid=g.tgrelid JOIN pg_catalog.pg_namespace rel_ns ON rel_ns.oid=rel.relnamespace
  JOIN pg_catalog.pg_proc proc ON proc.oid=g.tgfoid JOIN pg_catalog.pg_namespace proc_ns ON proc_ns.oid=proc.pronamespace
  WHERE g.tgisinternal
 ),
 routines AS (
  SELECT p.*,s.own,s.actor,l.lanname
  FROM pg_catalog.pg_proc p JOIN scope s ON s.nsp=p.pronamespace JOIN pg_catalog.pg_language l ON l.oid=p.prolang
  WHERE p.proname IN ('issue_manual_rub_v1','manual_rub_issue_rule_guard_v1')
 ),
 func_acl AS (
  SELECT p.proname,p.own,p.actor,g.*
  FROM routines p CROSS JOIN LATERAL
   pg_catalog.aclexplode(CASE WHEN p.proacl IS NULL THEN pg_catalog.acldefault('f',p.proowner)
     WHEN pg_catalog.cardinality(p.proacl)>0 THEN p.proacl END) g
 ),
 common_routine_names AS (
  SELECT n.name,n.signature,n.owner_only
  FROM (VALUES
   ('manual_fiat_minor_scale_v2','huetix_m0.manual_fiat_minor_scale_v2(pg_catalog.text)',true),
   ('manual_fiat_utc_v2','huetix_m0.manual_fiat_utc_v2(pg_catalog.timestamptz)',true),
   ('manual_fiat_rule_fence_v2','huetix_m0.manual_fiat_rule_fence_v2()',true),
   ('manual_fiat_role_v2','huetix_m0.manual_fiat_role_v2()',true),
   ('manual_fiat_select_v2','huetix_m0.manual_fiat_select_v2(pg_catalog.text,pg_catalog.text,pg_catalog.text)',true),
   ('read_manual_fiat_rule_v2','huetix_m0.read_manual_fiat_rule_v2(pg_catalog.text,pg_catalog.text,pg_catalog.text)',false),
   ('issue_manual_fiat_v2','huetix_m0.issue_manual_fiat_v2(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int8,pg_catalog.int8,pg_catalog.jsonb)',false)
  ) n(name,signature,owner_only) WHERE $1=22
 ),
 common_routines AS (
  SELECT p.*,s.own,s.actor,l.lanname,q.owner_only,
     p.oid=pg_catalog.to_regprocedure(q.signature) AS exact_identity
  FROM pg_catalog.pg_proc p JOIN common_routine_names q ON p.proname=q.name
   JOIN scope s ON s.nsp=p.pronamespace JOIN pg_catalog.pg_language l ON l.oid=p.prolang
 ),
 common_func_acl AS (
  SELECT p.oid,p.own,p.actor,p.owner_only,a.*
  FROM common_routines p CROSS JOIN LATERAL pg_catalog.aclexplode(
   CASE WHEN p.proacl IS NULL THEN pg_catalog.acldefault('f',p.proowner)
    WHEN pg_catalog.cardinality(p.proacl)>0 THEN p.proacl END) a
 ),
 insert_acls AS (
  SELECT pg_catalog.count(*) AS count,
   pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(COALESCE(pg_catalog.string_agg(attname::pg_catalog.text,E'\n' ORDER BY attname::pg_catalog.text COLLATE pg_catalog."C"),''),'UTF8')),'hex') AS name_digest
  FROM col_acl WHERE relname='orders' AND privilege_type='INSERT'
 ),
 guards AS (
  SELECT (
    ` + database.SupportedPostgreSQL18SQL + ` AND pg_catalog.getdatabaseencoding()='UTF8'
    AND (SELECT pg_catalog.count(*)=1 FROM scope)
    AND (SELECT pg_catalog.count(*)=$1 FROM expected_ledger)
    AND NOT EXISTS (SELECT FROM expected_ledger e FULL JOIN huetix_m0.schema_migrations i USING(version)
      WHERE i.version IS NULL OR e.version IS NULL OR i.name IS DISTINCT FROM e.name OR i.checksum IS DISTINCT FROM e.checksum
       OR i.runtime_role IS DISTINCT FROM current_user)
    AND (SELECT pg_catalog.count(*)=CASE $1 WHEN 20 THEN 2 WHEN 21 THEN 5 WHEN 22 THEN 8 ELSE -1 END AND pg_catalog.bool_and(relowner=own
     AND relkind='r' AND relpersistence='p' AND NOT relispartition AND NOT relrowsecurity AND NOT relforcerowsecurity
     AND NOT relhasrules)
      FROM tracked_tables)
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_rewrite rw JOIN tracked_tables t ON t.oid=rw.ev_class)
    AND NOT EXISTS (SELECT FROM fk_scope k WHERE
      (SELECT pg_catalog.count(*) FROM fk_internal g WHERE g.constraint_oid=k.oid)<>4
      OR EXISTS (SELECT FROM fk_internal g WHERE g.constraint_oid=k.oid
        AND (g.enabled<>'O' OR g.func_schema<>'pg_catalog')))
    AND (SELECT pg_catalog.count(*)=69 FROM cols WHERE relname='orders')
    AND (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(attnotnull AND NOT atthasdef AND attidentity='' AND attgenerated=''
      AND atttypmod=-1 AND t.typcollation=attcollation AND COALESCE(pg_catalog.cardinality(attacl),0)=0)
      FROM cols c JOIN pg_catalog.pg_type t ON t.oid=c.atttypid WHERE relname='fixed_fiat_callback_versions')
    AND (SELECT pg_catalog.count(*)=2 AND pg_catalog.bool_and(NOT attnotnull AND NOT atthasdef AND attidentity='' AND attgenerated=''
      AND atttypmod=-1 AND COALESCE(pg_catalog.cardinality(attacl),0)=0 AND atttypid=CASE attname
        WHEN 'fixed_fiat_terms_v1' THEN 'pg_catalog.jsonb'::pg_catalog.regtype ELSE 'pg_catalog.int8'::pg_catalog.regtype END)
      FROM cols WHERE relname='orders' AND attname IN ('fixed_fiat_terms_v1','fixed_fiat_callback_version'))
    AND (SELECT count=67 AND name_digest='5eab44396006c5628777363def046d8951c79b5bd8f598628d9ab4e02f44a836' FROM insert_acls)
    AND (SELECT pg_catalog.count(*)=68 AND pg_catalog.count(*) FILTER (WHERE privilege_type='UPDATE' AND attname='status')=1
      AND pg_catalog.bool_and(relname='orders' AND grantee=actor AND grantor=own AND NOT is_grantable) FROM col_acl)
    AND (SELECT pg_catalog.count(*)=2 AND pg_catalog.count(DISTINCT relname)=2
      AND pg_catalog.bool_and(shared AND grantee=actor AND grantor=own AND privilege_type='SELECT' AND NOT is_grantable)
      FROM rel_acl WHERE grantee<>own)
    AND (SELECT pg_catalog.bool_and(CASE WHEN shared THEN
       pg_catalog.has_table_privilege(actor,oid,'SELECT') AND NOT pg_catalog.has_table_privilege(actor,oid,
          'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
      ELSE NOT pg_catalog.has_table_privilege(actor,oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
         AND NOT pg_catalog.has_any_column_privilege(actor,oid,'SELECT,INSERT,UPDATE,REFERENCES') END)
      FROM tracked_tables)
    AND (SELECT pg_catalog.bool_and(pg_catalog.has_column_privilege(actor,attrelid,attnum,'SELECT')
      AND pg_catalog.has_column_privilege(actor,attrelid,attnum,'UPDATE')=(attname='status')
      AND pg_catalog.has_column_privilege(actor,attrelid,attnum,'INSERT')=EXISTS (
        SELECT FROM col_acl g WHERE g.relname='orders' AND g.attname=c.attname AND g.privilege_type='INSERT')
      AND NOT pg_catalog.has_column_privilege(actor,attrelid,attnum,'REFERENCES,INSERT WITH GRANT OPTION,UPDATE WITH GRANT OPTION,SELECT WITH GRANT OPTION'))
      FROM cols c WHERE relname='orders')
    AND EXISTS (SELECT FROM cols WHERE relname='orders' AND attname='price_usd' AND NOT attnotnull)
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint c JOIN tracked_tables t ON t.oid=c.conrelid
      WHERE t.relname='orders' AND c.conname IN ('m0_order_rail_shape_eth','m0_fixed_fiat_orders_off_v1',
                                                'm0_fixed_fiat_rd_predecessor_literal'))
    AND (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(convalidated AND conenforced AND conislocal AND conparentid=0 AND coninhcount=0)
      FROM pg_catalog.pg_constraint c JOIN tracked_tables t ON t.oid=c.conrelid
      WHERE t.relname='orders' AND c.conname IN ('m0_order_rail_shape_eth_fixed_fiat_read_drain',
                   'm0_fixed_fiat_read_drain_order_shape','m0_fixed_fiat_read_drain_order_callback'))
    AND CASE WHEN $1=20 THEN (SELECT pg_catalog.count(*)=0 FROM routines)
      ELSE (
       (SELECT pg_catalog.count(*)=2 AND pg_catalog.bool_and(proowner=own AND lanname='plpgsql' AND prokind='f' AND NOT proretset
        AND provolatile='v' AND provariadic=0 AND proargdefaults IS NULL AND proallargtypes IS NULL
        AND proparallel='u' AND NOT proleakproof AND NOT proisstrict
        AND CASE proname WHEN 'issue_manual_rub_v1' THEN
          oid=pg_catalog.to_regprocedure('huetix_m0.issue_manual_rub_v1(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int8,pg_catalog.int8,pg_catalog.jsonb)')
          AND prosecdef AND prorettype='pg_catalog.bool'::pg_catalog.regtype AND pg_catalog.cardinality(proconfig)=3
          AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(prosrc,'UTF8')),'hex')='3ecc9ee32feadec93634822b68db85010ed1725913482a9928aa2593f0fb4466'
         ELSE oid=pg_catalog.to_regprocedure('huetix_m0.manual_rub_issue_rule_guard_v1()') AND NOT prosecdef
          AND prorettype='pg_catalog.trigger'::pg_catalog.regtype AND pg_catalog.cardinality(proconfig)=1
          AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(prosrc,'UTF8')),'hex')='51a97578794083745b96a9da3d76db2dce4d97a9e14504c68fcc8893f7ca8f6c'
         END) FROM routines)
       AND (SELECT pg_catalog.count(*) FILTER (WHERE grantee=own AND grantor=own AND privilege_type='EXECUTE')=2
             AND pg_catalog.count(*) FILTER (WHERE grantee=actor)<=1
             AND pg_catalog.bool_and(grantor=own AND privilege_type='EXECUTE' AND
               (grantee=own OR (grantee=actor AND NOT is_grantable AND proname='issue_manual_rub_v1')))
             FROM func_acl)
       AND ($1<>22 OR NOT EXISTS (SELECT FROM func_acl a WHERE a.grantee=a.actor))
       AND (SELECT pg_catalog.bool_and(NOT pg_catalog.has_function_privilege(actor,oid,'EXECUTE WITH GRANT OPTION')
          AND pg_catalog.has_function_privilege(actor,oid,'EXECUTE')=EXISTS (
             SELECT FROM func_acl f WHERE f.grantee=f.actor AND f.proname=p.proname))
          FROM routines p)
      ) END
    AND CASE WHEN $1=22 THEN
      (SELECT pg_catalog.count(*)=7 AND pg_catalog.bool_and(exact_identity AND proowner=own AND prokind='f'
        AND provariadic=0 AND proargdefaults IS NULL AND NOT proleakproof AND prosecdef=(NOT owner_only))
       FROM common_routines)
      AND (SELECT pg_catalog.count(*) FILTER (WHERE grantee=own)=7
        AND pg_catalog.count(*) FILTER (WHERE grantee=actor) IN (0,2)
        AND pg_catalog.bool_and(grantor=own AND privilege_type='EXECUTE'
            AND (grantee=own OR (grantee=actor AND NOT owner_only AND NOT is_grantable)))
        FROM common_func_acl)
      AND (SELECT pg_catalog.bool_and(NOT pg_catalog.has_function_privilege(p.actor,p.oid,'EXECUTE WITH GRANT OPTION')
        AND pg_catalog.has_function_privilege(p.actor,p.oid,'EXECUTE')=EXISTS
            (SELECT FROM common_func_acl a WHERE a.oid=p.oid AND a.grantee=p.actor))
        FROM common_routines p)
     ELSE true END
   ) IS TRUE AS ok
 ),
 shape AS (
  SELECT pg_catalog.jsonb_build_object(
    'encoding','huetix-fixed-fiat-runtime-catalog-v2','profile',$1,
    'tables',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(relname,relkind,relpersistence,relispartition,relrowsecurity,relforcerowsecurity,
          relreplident,reloptions,relhasrules) ORDER BY relname::pg_catalog.text COLLATE pg_catalog."C") FROM tracked_tables),
    'columns',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(c.relname,c.attnum,c.attname,pg_catalog.format_type(c.atttypid,c.atttypmod),
          n.nspname,cl.collname,c.attnotnull,c.attislocal,c.attinhcount,c.attidentity,c.attgenerated,c.attstorage,c.attcompression,
          pg_catalog.pg_get_expr(d.adbin,d.adrelid,false)) ORDER BY c.relname::pg_catalog.text COLLATE pg_catalog."C",c.attnum)
         FROM cols c LEFT JOIN pg_catalog.pg_attrdef d ON (d.adrelid,d.adnum)=(c.attrelid,c.attnum)
         LEFT JOIN pg_catalog.pg_collation cl ON cl.oid=c.attcollation LEFT JOIN pg_catalog.pg_namespace n ON n.oid=cl.collnamespace),
    'constraints',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(t.relname,c.conname,c.contype,c.convalidated,c.conenforced,
          c.conislocal,c.connoinherit,c.coninhcount,c.conparentid<>0,c.condeferrable,c.condeferred,
          pg_catalog.pg_get_constraintdef(c.oid,false)) ORDER BY t.relname::pg_catalog.text COLLATE pg_catalog."C",c.conname::pg_catalog.text COLLATE pg_catalog."C")
         FROM tracked_tables t JOIN pg_catalog.pg_constraint c ON t.oid=c.conrelid),
    'foreign_keys',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(k.src_schema,k.src_table,k.dst_schema,k.dst_table,k.conname,
          c.convalidated,c.conenforced,c.condeferrable,c.condeferred,pg_catalog.pg_get_constraintdef(k.oid,false))
         ORDER BY k.src_schema::pg_catalog.text COLLATE pg_catalog."C",k.src_table::pg_catalog.text COLLATE pg_catalog."C",
            k.conname::pg_catalog.text COLLATE pg_catalog."C")
         FROM fk_scope k JOIN pg_catalog.pg_constraint c ON c.oid=k.oid),
    'fk_internal_triggers',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(src_schema,src_table,dst_schema,dst_table,conname,
          trigger_schema,trigger_table,func_schema,func_name,tgtype,enabled,tgdeferrable,tginitdeferred,constr_rel)
         ORDER BY src_schema::pg_catalog.text COLLATE pg_catalog."C",src_table::pg_catalog.text COLLATE pg_catalog."C",
            conname::pg_catalog.text COLLATE pg_catalog."C",trigger_schema::pg_catalog.text COLLATE pg_catalog."C",
            trigger_table::pg_catalog.text COLLATE pg_catalog."C",func_schema::pg_catalog.text COLLATE pg_catalog."C",
            func_name::pg_catalog.text COLLATE pg_catalog."C",tgtype,enabled,tgdeferrable,tginitdeferred,constr_rel COLLATE pg_catalog."C")
         FROM fk_internal),
    'indexes',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(t.relname,i.relname,x.indisvalid,x.indisready,x.indislive,
          pg_catalog.pg_get_indexdef(x.indexrelid,0,false)) ORDER BY t.relname::pg_catalog.text COLLATE pg_catalog."C",i.relname::pg_catalog.text COLLATE pg_catalog."C")
         FROM tracked_tables t JOIN pg_catalog.pg_index x ON t.oid=x.indrelid JOIN pg_catalog.pg_class i ON i.oid=x.indexrelid),
    'triggers',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(t.relname,g.tgname,g.tgenabled,pg_catalog.pg_get_triggerdef(g.oid,false))
         ORDER BY t.relname::pg_catalog.text COLLATE pg_catalog."C",g.tgname::pg_catalog.text COLLATE pg_catalog."C")
         FROM tracked_tables t JOIN pg_catalog.pg_trigger g ON t.oid=g.tgrelid WHERE NOT g.tgisinternal),
    'routines',(SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(proname,lanname,prosecdef,provolatile,proisstrict,
          proparallel,pg_catalog.pg_get_function_identity_arguments(oid),pg_catalog.format_type(prorettype,NULL),
          proconfig,pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(prosrc,'UTF8')),'hex'))
         ORDER BY proname::pg_catalog.text COLLATE pg_catalog."C") FROM routines)
  ) || CASE WHEN $1=22 THEN pg_catalog.jsonb_build_object('common_routines',
    (SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(proname,lanname,prokind,prosecdef,provolatile,proisstrict,
      proparallel,proretset,pg_catalog.pg_get_function_arguments(oid),pg_catalog.pg_get_function_result(oid),proconfig,
      pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(prosrc,'UTF8')),'hex'))
      ORDER BY proname::pg_catalog.text COLLATE pg_catalog."C") FROM common_routines))
    ELSE '{}'::pg_catalog.jsonb END AS digest_shape FROM target
 ),
 canonical AS (SELECT digest_shape::pg_catalog.text AS wire FROM shape
 )
SELECT ok,
 CASE WHEN $1=22 THEN (SELECT pg_catalog.count(*)=2 FROM common_func_acl WHERE grantee=actor)
 ELSE (SELECT pg_catalog.count(*)=1 FROM func_acl WHERE grantee=actor AND proname='issue_manual_rub_v1') END,
 CASE WHEN ok AND pg_catalog.octet_length(wire) BETWEEN 1 AND 262144 THEN pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(wire,'UTF8')),'hex') END
 FROM guards CROSS JOIN canonical
`
