package owner

import (
	"context"
	"database/sql"
)

// This is a second, separate attestation from the current schema catalog check:
// that check covers the original seven routines, not this read capability.
// The hash is SHA-256 of the exact authored SQL body between the dollar quotes
// in fixed_fiat_owner_policy_fresh.sql including whitespace (3,923 bytes).
const manualFiatOwnerProjectionBodySHA256 = "153c8b68d7d396aff6d86e39d0c3018572fe9b1632c3eeba7f0662ec2ed0b189"

const manualFiatOwnerPolicyCatalogSQL = `
SELECT (current_user=session_user
  AND pg_catalog.current_setting('transaction_read_only')='on'
  AND pg_catalog.current_setting('transaction_isolation')='repeatable read'
  AND EXISTS (
    SELECT FROM pg_catalog.pg_proc p
    JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
    JOIN pg_catalog.pg_database d ON d.datname=pg_catalog.current_database() AND d.datdba=n.nspowner
    JOIN pg_catalog.pg_language l ON l.oid=p.prolang
    JOIN pg_catalog.pg_roles owner_role ON owner_role.oid=n.nspowner
    JOIN pg_catalog.pg_roles runtime_role ON runtime_role.rolname=session_user
    WHERE p.oid=pg_catalog.to_regprocedure('huetix_m0.read_manual_fiat_owner_policy_v1(text,text,text,text)')
      AND n.nspname='huetix_m0' AND p.proowner=owner_role.oid AND p.proowner<>runtime_role.oid
      AND owner_role.rolcanlogin AND runtime_role.rolcanlogin AND NOT runtime_role.rolinherit
      AND NOT (owner_role.rolsuper OR owner_role.rolcreaterole OR owner_role.rolcreatedb
               OR owner_role.rolreplication OR owner_role.rolbypassrls)
      AND NOT (runtime_role.rolsuper OR runtime_role.rolcreaterole OR runtime_role.rolcreatedb
               OR runtime_role.rolreplication OR runtime_role.rolbypassrls)
      AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members m
                      WHERE m.member IN (runtime_role.oid,owner_role.oid)
                         OR m.roleid IN (runtime_role.oid,owner_role.oid))
      AND l.lanname='sql' AND p.prokind='f' AND p.provolatile='s' AND p.prosecdef AND p.proretset
      AND p.prorettype='pg_catalog.record'::pg_catalog.regtype AND NOT (p.proleakproof OR p.proisstrict)
      AND p.proparallel='u' AND p.pronargs=4 AND p.pronargdefaults=0 AND p.provariadic=0
      AND p.prosupport=0::pg_catalog.regproc AND p.prosqlbody IS NULL
      AND p.proargnames=ARRAY[
        'p_project','p_owner','p_fiat','p_checkout_origin',
        'state','fiat','minor_units','fiat_per_usdt','recorded_at','starts_at','expires_at',
        'min_fiat_minor','max_fiat_minor','min_fiat_per_usdt','max_fiat_per_usdt','max_adjustment_cents'
      ]::pg_catalog.text[]
      AND p.proargmodes=ARRAY['i','i','i','i','t','t','t','t','t','t','t','t','t','t','t','t']::pg_catalog."char"[]
      AND p.proallargtypes=ARRAY[
        'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.int2'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.timestamptz'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.timestamptz'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.timestamptz'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,
        'pg_catalog.text'::pg_catalog.regtype::pg_catalog.oid,'pg_catalog.int2'::pg_catalog.regtype::pg_catalog.oid
      ]
      AND (SELECT pg_catalog.count(*)=3
             AND pg_catalog.count(*) FILTER (WHERE pg_catalog.lower(pg_catalog.replace(c,' ',''))='search_path=pg_catalog,pg_temp')=1
             AND pg_catalog.count(*) FILTER (WHERE pg_catalog.lower(c)='timezone=utc')=1
             AND pg_catalog.count(*) FILTER (WHERE pg_catalog.lower(pg_catalog.replace(c,' ',''))='datestyle=iso,ymd')=1
           FROM pg_catalog.unnest(p.proconfig) AS config(c))
      AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc,'UTF8')),'hex')=$1::pg_catalog.text
      AND pg_catalog.has_function_privilege(runtime_role.oid,p.oid,'EXECUTE')
      AND NOT pg_catalog.has_function_privilege(runtime_role.oid,p.oid,'EXECUTE WITH GRANT OPTION')
      AND (SELECT pg_catalog.count(*)=2
             AND pg_catalog.count(*) FILTER (WHERE a.grantee=owner_role.oid)=1
             AND pg_catalog.count(*) FILTER (WHERE a.grantee=runtime_role.oid AND NOT a.is_grantable)=1
             AND pg_catalog.bool_and(a.grantor=owner_role.oid AND a.privilege_type='EXECUTE')
           FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a)
  )) IS TRUE`

// Attest metadata without executing the function or acquiring application-row
// locks. A schema owner must still serialize administration against serving;
// a catalogue check is not protection against a concurrently hostile owner.
func attestManualFiatOwnerPolicyProjection(ctx context.Context, tx *sql.Tx) error {
	if ctx == nil || tx == nil || ctx.Err() != nil {
		return errManualFiatOwnerPolicyUnavailable
	}
	var admitted bool
	if err := tx.QueryRowContext(ctx, manualFiatOwnerPolicyCatalogSQL, manualFiatOwnerProjectionBodySHA256).Scan(&admitted); err != nil || !admitted {
		return errManualFiatOwnerPolicyUnavailable
	}
	return nil
}
