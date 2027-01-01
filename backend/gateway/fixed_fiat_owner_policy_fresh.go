package gateway

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

// This policy is installed only on a fresh database. Its SQL body is checked
// byte for byte by the owner policy catalog.
//
//go:embed fixed_fiat_owner_policy_fresh.sql
var manualFiatOwnerPolicyFreshDDL string

// FreshManualFiatOwnerPolicyAppendChecks is used only by the explicit fresh
// installer. The ordinary Installed append and its catalog identity are unchanged.
func FreshManualFiatOwnerPolicyAppendChecks() database.InstalledTailChecks {
	checks := FixedFiatManualCommonAppendChecks()
	stockCommit := checks.BeforeCommit
	checks.BeforeCommit = func(ctx context.Context, tx *sql.Tx, role string, target int) error {
		// This fresh self-host profile provisions exactly the existing two roles.
		if role != "huetix_runtime" {
			return errFreshManualFiatOwnerPolicy
		}
		if err := stockCommit(ctx, tx, role, target); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, manualFiatOwnerPolicyFreshDDL); err != nil {
			return errFreshManualFiatOwnerPolicy
		}
		// A single new direct EXECUTE, not a role grant or a table grant.
		// The DO block above rejects any unexpected default grant.
		if _, err := tx.ExecContext(ctx, `GRANT EXECUTE ON FUNCTION huetix_m0.read_manual_fiat_owner_policy_v1(
			pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text) TO huetix_runtime`); err != nil {
			return errFreshManualFiatOwnerPolicy
		}
		var exact bool
		if tx.QueryRowContext(ctx, freshManualFiatOwnerPolicyACL).Scan(&exact) != nil || !exact {
			return errFreshManualFiatOwnerPolicy
		}
		return nil
	}
	return checks
}

var errFreshManualFiatOwnerPolicy = errors.New("fresh manual fiat policy read projection refused")

const freshManualFiatOwnerPolicyACL = `
SELECT EXISTS (
 SELECT FROM pg_catalog.pg_proc p
 JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
 JOIN pg_catalog.pg_roles o ON o.oid=n.nspowner AND o.rolname=current_user
 JOIN pg_catalog.pg_roles r ON r.rolname='huetix_runtime'
 WHERE p.oid=pg_catalog.to_regprocedure('huetix_m0.read_manual_fiat_owner_policy_v1(text,text,text,text)')
   AND p.proowner=o.oid AND p.proowner<>r.oid AND p.prosecdef AND p.provolatile='s' AND p.proretset
   AND (SELECT pg_catalog.count(*)=2
            AND pg_catalog.count(*) FILTER (WHERE a.grantee=o.oid)=1
            AND pg_catalog.count(*) FILTER (WHERE a.grantee=r.oid AND NOT a.is_grantable)=1
            AND pg_catalog.bool_and(a.grantor=o.oid AND a.privilege_type='EXECUTE')
        FROM pg_catalog.aclexplode(p.proacl) a)
   AND pg_catalog.has_function_privilege(r.oid,p.oid,'EXECUTE')
   AND NOT pg_catalog.has_function_privilege(r.oid,p.oid,'EXECUTE WITH GRANT OPTION')
) IS TRUE`
