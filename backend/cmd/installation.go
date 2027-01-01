package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

const (
	installFresh         = "fresh"
	installVerify        = "verify"
	installProbe         = "check-empty"
	installOfflineFresh  = "fresh-offline"
	installOfflineVerify = "verify-offline"
	installOID           = "HUETIX_M0_INSTALL_OID"
	installBuild         = "HUETIX_M0_INSTALL_BUILD"
)

var (
	errInstallation = errors.New("Database setup refused: check build, schema flags, TLS database target and dedicated roles")
	installURI      = regexp.MustCompile(`^postgresql://huetix_(migrate|runtime):([a-zA-Z0-9._~-]|%[a-fA-F0-9]{2})+@[a-zA-Z0-9.-]+(:[1-9][0-9]{0,4})?/[a-zA-Z0-9_-]+\?sslmode=verify-full&sslrootcert=/run/huetix-pg/ca.pem$`)
)

func installSelected() bool {
	_, oid := os.LookupEnv(installOID)
	_, build := os.LookupEnv(installBuild)
	return oid || build
}

// This is a distinct, closed first-install profile. Neither the old fresh
// command nor the named-peer policy projection can select it implicitly.
func checkInstallationInputs(dsn, build string, fresh bool) error {
	return validateInstallationInputs(dsn, build, fresh, false)
}

// Only the USDT serving command can request the extra presentation input.
// Probe, migration, verification, activation check and OFF keep the closed set.
func validateInstallationInputs(dsn, build string, fresh, usdtBuyerUI bool) error {
	oid := os.Getenv(installOID)
	n, err := strconv.ParseUint(oid, 10, 32)
	u, parseErr := url.Parse(dsn)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != oid || len(build) != 40 || os.Getenv(installBuild) != build ||
		os.Getenv("HUETIX_RUNTIME_MODE") != gatewayMode || parseErr != nil || !installURI.MatchString(dsn) || u.Hostname() == "" {
		return errInstallation
	}
	role := "huetix_runtime"
	if fresh {
		role = "huetix_migrate"
	}
	if u.User.Username() != role {
		return errInstallation
	}
	required := map[string]string{
		installOID: oid, installBuild: build,
		"HUETIX_M0_USDC_SCHEMA": "1", "HUETIX_M0_BNB_SCHEMA": "1", "HUETIX_M0_TRON_SCHEMA": "1",
		"HUETIX_M0_ETH_SCHEMA": "1", "HUETIX_M0_ETH_USDC_SCHEMA": "1", "HUETIX_M0_ETH_NATIVE_SCHEMA": "1",
		ethDelegatedSchemaEnv: "1", usdcPreviewDebtSchemaEnv: "1",
	}
	if fresh {
		required["HUETIX_M0_DATABASE_ROLE"] = "huetix_runtime"
		if os.Getenv("POSTGRESQL_MIGRATION_DSN") != dsn || os.Getenv("POSTGRESQL_DSN") != "" {
			return errInstallation
		}
	} else {
		required[gatewayFixedFiatRuntimeProfileEnv] = gatewayManualCommonProfileSelection
		if usdtBuyerUI {
			required[buyerCheckoutEnv] = "1"
		}
		if os.Getenv("POSTGRESQL_DSN") != dsn || os.Getenv("POSTGRESQL_MIGRATION_DSN") != "" {
			return errInstallation
		}
	}
	for k, v := range required {
		if os.Getenv(k) != v {
			return errInstallation
		}
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PG") {
			return errInstallation
		}
		if !strings.HasPrefix(name, "HUETIX_M0_") {
			continue
		}
		if _, ok := required[name]; ok {
			continue
		}
		if !fresh {
			switch name {
			case "HUETIX_M0_OWNER_USERNAME", "HUETIX_M0_OWNER_PASSWORD_HASH", "HUETIX_M0_OWNER_ORIGIN", "HUETIX_M0_CHECKOUT_ORIGIN", "HUETIX_M0_PROXY_CIDRS", "HUETIX_M0_RELEASE_IDENTITY":
				continue
			}
		}
		return errInstallation
	}
	return nil
}

// Check each physical connection, including reconnects, before handing it
// to the pool. No grants or privileged extensions are needed for this probe.
const installTargetSQL = `
SELECT ` + database.SupportedPostgreSQL18SQL + `
 AND pg_catalog.getdatabaseencoding()='UTF8'
 AND current_user=session_user AND session_user::text=$1
 AND SYSTEM_USER='scram-sha-256:'||session_user::text
 AND pg_catalog.inet_client_addr() IS NOT NULL
 AND EXISTS(SELECT FROM pg_catalog.pg_stat_ssl WHERE pid=pg_catalog.pg_backend_pid() AND ssl)
 AND EXISTS(SELECT FROM pg_catalog.pg_database d JOIN pg_catalog.pg_roles m ON m.oid=d.datdba
   WHERE d.datname=pg_catalog.current_database() AND d.oid::text=$2 AND m.rolname='huetix_migrate'
    AND NOT d.datistemplate AND d.datallowconn AND d.datname NOT IN ('postgres','template0','template1')
    AND NOT EXISTS(SELECT FROM pg_catalog.aclexplode(coalesce(d.datacl,pg_catalog.acldefault('d',d.datdba))) a
      WHERE a.grantee<>d.datdba AND a.grantee<>'huetix_runtime'::regrole)
    AND pg_catalog.has_database_privilege('huetix_runtime',d.oid,'CONNECT')
    AND NOT pg_catalog.has_database_privilege('huetix_runtime',d.oid,'CREATE,TEMPORARY,CONNECT WITH GRANT OPTION'))
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
    WHERE n.nspname='huetix_m0' AND p.proname='read_manual_fiat_owner_policy_v1')
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_namespace WHERE nspname='huetix_notify')
 AND (EXISTS(SELECT FROM pg_catalog.pg_namespace WHERE nspname='huetix_utxo'))=$3::boolean
 AND (NOT $3::boolean OR ($1='huetix_runtime' AND EXISTS(SELECT FROM pg_catalog.pg_namespace
   WHERE nspname='huetix_utxo' AND nspowner='huetix_migrate'::regrole)))
 AND (SELECT count(*)=2 AND bool_and(r.rolcanlogin AND NOT
   (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
   AND NOT EXISTS(SELECT FROM pg_catalog.pg_auth_members x WHERE r.oid IN (x.member,x.roleid)))
   FROM pg_catalog.pg_roles r WHERE r.rolname IN ('huetix_migrate','huetix_runtime')) IS TRUE`

func installTarget(role, oid string, workspace bool) pgconn.ValidateConnectFunc {
	return func(parent context.Context, conn *pgconn.PgConn) error {
		ctx, cancel := context.WithTimeout(parent, 4*time.Second)
		defer cancel()
		res := conn.ExecParams(ctx, installTargetSQL, [][]byte{[]byte(role), []byte(oid), []byte(strconv.FormatBool(workspace))}, nil, nil, nil).Read()
		if conn.TxStatus() != 'I' || checkGatewayFixedFiatPrimaryResult(res) != nil {
			return errInstallation
		}
		return nil
	}
}

// An external writer/start fence is still required until all three stock
// commits complete. Refuse even empty foreign schemas and existing prefixes.
const installEmptySQL = `SELECT
 NOT EXISTS(SELECT FROM pg_catalog.pg_stat_activity WHERE datname=pg_catalog.current_database()
            AND pid<>pg_catalog.pg_backend_pid())
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_namespace WHERE nspname !~ '^pg_' AND nspname NOT IN ('public','information_schema'))
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_class WHERE relnamespace='public'::regnamespace)
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_proc WHERE pronamespace='public'::regnamespace)
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_type WHERE typnamespace='public'::regnamespace)
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_event_trigger)
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_extension WHERE extname<>'plpgsql')
 AND NOT pg_catalog.has_schema_privilege('huetix_runtime','public','CREATE')`

// Only the two read-only checks have a diagnostic stdout protocol. The
// operator still requires exit zero AND the exact success marker. Never
// forward a database error, connection string or unrecognised phase.
func installDatabaseFailure(err error) string {
	var refusal gatewayStartupRefusal
	if errors.As(err, &refusal) {
		switch refusal.phase {
		case "database_probe_configuration":
			return "INPUTS"
		case "database_probe_auth":
			return "AUTH"
		case "database_probe_network", "database_probe_timeout":
			return "NETWORK"
		case "database_probe_primary_unverified":
			return "TARGET"
		}
	}
	return "DATABASE"
}

func firstInstallation(parent context.Context, mode string) error {
	return runInstallation(parent, mode, os.Stdout)
}

func runInstallation(parent context.Context, mode string, out io.Writer) error {
	refuse := func(stage string, safe error) error {
		if mode == installProbe || mode == installOfflineVerify || mode == installVerify {
			fmt.Fprintln(out, "HOLD_OFFLINE_INSTALL_"+stage)
		}
		return safe
	}
	fresh := mode == installFresh || mode == installOfflineFresh || mode == installProbe && os.Getenv("POSTGRESQL_MIGRATION_DSN") != ""
	if !fresh && mode != installVerify && mode != installOfflineVerify && mode != installProbe {
		return errInstallation
	}
	dsn := os.Getenv("POSTGRESQL_DSN")
	if fresh {
		dsn = os.Getenv("POSTGRESQL_MIGRATION_DSN")
	}
	if err := checkInstallationInputs(dsn, runtimecfg.BuildID(), fresh); err != nil {
		return refuse("INPUTS", err)
	}
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	profile, err := resolveGatewayStartProfile(gatewayEthereumSchemaFromEnv(), true, true, "", gatewayManualCommonProfileSelection)
	if err != nil || profile.releaseSchema() != 22 {
		return refuse("PROFILE", errInstallation)
	}
	db, err := openGatewayFixedFiatPrimary(ctx, dsn, mode == installVerify)
	if err != nil {
		return refuse(installDatabaseFailure(err), errInstallation)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if mode == installOfflineVerify || mode == installVerify {
		profile.pin.RequireUTXOHook = mode == installVerify
		admission, err := profile.checkRuntime(ctx, db)
		if err != nil || admission.State().WriterCapability != (mode == installVerify) {
			return refuse("CATALOG", errInstallation)
		}
		if mode == installVerify {
			if err := utxo.CheckAutomatic(ctx, db); err != nil || bscsettings.Verify(ctx, db) != nil || networksettings.Verify(ctx, db) != nil {
				return refuse("AUTOMATIC", errInstallation)
			}
			if owner.VerifyWorkspace(ctx, db) != nil || owner.VerifyWorkspaceManualFiat(ctx, db) != nil {
				return refuse("WORKSPACE", errInstallation)
			}
			fmt.Fprintln(out, "PASS_INSTALL_VERIFIED")
			return nil
		}
		fmt.Fprintln(out, "PASS_OFFLINE_INSTALL_VERIFIED")
		return nil
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return refuse("DATABASE", errInstallation)
	}
	defer conn.Close()
	var empty bool
	if conn.QueryRowContext(ctx, installEmptySQL).Scan(&empty) != nil || !empty {
		return refuse("EMPTY_CHECK", errors.New("Database setup requires an unused dedicated database"))
	}
	if mode == installProbe {
		fmt.Fprintln(out, "PASS_OFFLINE_INSTALL_EMPTY")
		return nil
	}
	steps := profile.steps
	first := database.FreshInstalledTail{Steps: steps[:21], Checks: gateway.FixedFiatOffAppendChecks()}
	last := database.FreshInstalledTail{Steps: steps, Checks: gateway.FixedFiatManualCommonAppendChecks()}
	if mode == installFresh {
		if err := database.MigrateFreshWithUTXO(ctx, conn, "huetix_runtime", steps[:16], first, last, func(ctx context.Context, conn *sql.Conn) error {
			if err := utxo.InstallAutomatic(ctx, conn); err != nil {
				return err
			}
			if err := bscsettings.Install(ctx, conn); err != nil {
				return err
			}
			if err := networksettings.Install(ctx, conn); err != nil {
				return err
			}
			_, err := conn.ExecContext(ctx, owner.WorkspaceSchema+owner.FactorSchema+owner.WorkspaceManualFiatSchema)
			return err
		}); err != nil {
			if errors.Is(err, utxo.ErrStorage) {
				return errors.New("Payment extension installation failed")
			}
			return err
		}
		fmt.Fprintln(out, "PASS_INSTALL")
		return nil
	}
	if err := database.MigrateFreshWithInstalledTails(ctx, conn, "huetix_runtime", steps[:16], first, last); err != nil {
		return err
	}
	fmt.Fprintln(out, "PASS_OFFLINE_INSTALL")
	return nil
}
