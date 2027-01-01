package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestInstallationClosedProfile(t *testing.T) {
	build := strings.Repeat("a", 40)
	for _, role := range []string{"huetix_migrate", "huetix_runtime"} {
		t.Run(role, func(t *testing.T) {
			fresh := role == "huetix_migrate"
			dsn := "postgresql://" + role + ":fake%23pass@db.example.test:5432/new_shop?sslmode=verify-full&sslrootcert=/run/huetix-pg/ca.pem"
			key := "POSTGRESQL_DSN"
			if fresh {
				key = "POSTGRESQL_MIGRATION_DSN"
				t.Setenv("HUETIX_M0_DATABASE_ROLE", "huetix_runtime")
			} else {
				t.Setenv(gatewayFixedFiatRuntimeProfileEnv, "manual-common")
			}
			t.Setenv(key, dsn)
			t.Setenv("HUETIX_RUNTIME_MODE", "gateway")
			t.Setenv(installOID, "16391")
			t.Setenv(installBuild, build)
			for _, flag := range []string{"USDC", "BNB", "TRON", "ETH", "ETH_USDC", "ETH_NATIVE", "ETH_DELEGATED", "USDC_PREVIEW_DEBT"} {
				t.Setenv("HUETIX_M0_"+flag+"_SCHEMA", "1")
			}
			if err := checkInstallationInputs(dsn, build, fresh); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{
				installOID: "4294967296", installBuild: strings.Repeat("b", 40),
				"HUETIX_M0_BNB_SCHEMA": "0", "HUETIX_RUNTIME_MODE": "", "PGSERVICE": "other",
				"HUETIX_M0_UTXO": "1", gatewayManualCommonIssuanceEnv: "1", gatewayManualCommonOwnerPolicyEnv: "1",
				"HUETIX_M0_FIXED_FIAT_MIGRATION_PROFILE": "prepare-common-off",
				gatewayFixedFiatRuntimeProfileEnv:        "manual-rub", gatewayProjectInvoiceHookEnv: "1",
				"HUETIX_M0_DATABASE_ROLE":    "other",
				"HUETIX_M0_BSC_RPC_URL_FILE": usdtBSCFile, "HUETIX_M0_TON_SOURCE_FILE": installedTONFile,
				"HUETIX_M0_TON_USDT_ISSUANCE": "1", "HUETIX_M0_TON_NATIVE_ISSUANCE": "1",
			} {
				t.Run(k, func(t *testing.T) {
					t.Setenv(k, v)
					if !errors.Is(checkInstallationInputs(dsn, build, fresh), errInstallation) {
						t.Fatal("accepted changed profile")
					}
				})
			}
			for _, bad := range []string{
				strings.Replace(dsn, "verify-full", "require", 1), dsn + "&options=x", strings.Replace(dsn, role, "other", 1),
				strings.Replace(dsn, role, "huetix_migrate,huetix_runtime", 1), strings.Replace(dsn, "ca.pem", "other.pem", 1),
				strings.Replace(dsn, "db.example.test", "db.example.test,other.test", 1),
			} {
				t.Setenv(key, bad)
				if !errors.Is(checkInstallationInputs(bad, build, fresh), errInstallation) {
					t.Fatal("accepted changed TLS or role")
				}
			}
		})
	}
}

func TestInstallationReadOnlyRefusal(t *testing.T) {
	// No connection possible. Even invalid input must not reach stdout.
	t.Setenv(installOID, "not-an-oid")
	t.Setenv("POSTGRESQL_DSN", "synthetic-private-input")
	t.Setenv("POSTGRESQL_MIGRATION_DSN", "")
	for _, tc := range []struct {
		mode, want string
	}{
		{installOfflineVerify, "HOLD_OFFLINE_INSTALL_INPUTS\n"},
		{installProbe, "HOLD_OFFLINE_INSTALL_INPUTS\n"},
		{installOfflineFresh, ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var out strings.Builder
			err := runInstallation(context.Background(), tc.mode, &out)
			if !errors.Is(err, errInstallation) || out.String() != tc.want {
				t.Fatal("unexpected Installed input refusal")
			}
		})
	}
}

func TestInstallationProbeClassesAreClosed(t *testing.T) {
	for phase, want := range map[string]string{
		"database_probe_configuration":      "INPUTS",
		"database_probe_auth":               "AUTH",
		"database_probe_network":            "NETWORK",
		"database_probe_timeout":            "NETWORK",
		"database_probe_primary_unverified": "TARGET",
		"database_probe_unknown":            "DATABASE",
		"database_probe_auth\nprivate":      "DATABASE",
	} {
		err := gatewayStartupRefusal{phase: phase, safe: errors.New("private")}
		if got := installDatabaseFailure(err); got != want {
			t.Fatalf("unexpected class for %q", phase)
		}
	}
	if installDatabaseFailure(errors.New("database_probe_auth")) != "DATABASE" {
		t.Fatal("untyped error was trusted")
	}
}
