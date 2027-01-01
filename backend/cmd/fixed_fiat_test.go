package cmd

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway"
)

func TestFixedFiatOffProfileSelection(t *testing.T) {
	full := gatewayEthereumSchema{tron: true, tokens: true, usdc: true, native: true, delegated: true, usdcPreviewDebt: true}
	cases := []struct {
		name    string
		old     gatewayEthereumSchema
		bscUSDC bool
		bnb     bool
	}{
		{name: "stock base"},
		{name: "existing intermediate", old: gatewayEthereumSchema{tron: true}},
		{name: "full", old: full, bscUSDC: true, bnb: true},
		{name: "invalid existing combination", old: full, bscUSDC: false, bnb: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, flag := range []string{"", "0"} {
				got, err := resolveGatewayProfile(tc.old, tc.bscUSDC, tc.bnb, flag)
				want := tc.old.migrations(tc.bscUSDC, tc.bnb)
				if err != nil || got.fixedFiatOff || !slices.Equal(got.steps, want) || (got.steps == nil) != (want == nil) {
					t.Fatal("old profile selection changed with OFF flag unset")
				}
			}
		})
	}
	for _, flag := range []string{"true", "on", " 1", "1\n", "2"} {
		got, err := resolveGatewayProfile(full, true, true, flag)
		if err == nil || got.fixedFiatOff || len(got.steps) != 0 {
			t.Fatal("ambiguous opt-in accepted")
		}
	}
	short := full
	short.usdcPreviewDebt = false
	for _, old := range []gatewayEthereumSchema{{}, short} {
		got, err := resolveGatewayProfile(old, true, true, "1")
		if err == nil || got.fixedFiatOff || len(got.steps) != 0 {
			t.Fatal("incompatible profile accepted")
		}
	}
	want := full.migrations(true, true)
	t.Setenv(gatewayFixedFiatOffEnv, "1")
	got, err := gatewayProfileFromEnv(full, true, true)
	if err != nil || !got.fixedFiatOff || len(want) != 18 || len(got.steps) != 19 ||
		!slices.Equal(got.steps[:18], want) || got.steps[18] != gateway.FixedFiatOffMigration() {
		t.Fatal("exact OFF profile was not appended to the existing profile")
	}
}

func TestFixedFiatServingProfileIncludesOnlyKnownAttestations(t *testing.T) {
	full := gatewayEthereumSchema{tron: true, tokens: true, usdc: true, native: true, delegated: true, usdcPreviewDebt: true}
	plain := full
	plain.usdcPreviewDebt = false
	compatV16 := plain
	compatV16.delegated = false
	for _, tc := range []struct {
		name      string
		scope     gatewayEthereumSchema
		usdc, bnb bool
		hardOff   string
		version   int
	}{
		{"default", gatewayEthereumSchema{}, false, false, "", 0},
		{"normal v16", compatV16, true, true, "", 16},
		{"normal v17 family", plain, true, true, "0", 17},
		{"normal v18", full, true, true, "", 18},
		{"existing hard OFF v19", full, true, true, "1", 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, originalErr := resolveGatewayProfile(tc.scope, tc.usdc, tc.bnb, tc.hardOff)
			got, err := resolveGatewayStartProfile(tc.scope, tc.usdc, tc.bnb, tc.hardOff, "")
			if originalErr != nil || err != nil || got.selectedFixedFiat() || got.steps != nil ||
				!slices.Equal(want.steps, got.legacy.steps) || want.fixedFiatOff != got.legacy.fixedFiatOff ||
				(tc.version > 0 && len(got.legacy.steps) != tc.version) {
				t.Fatal("unchanged serving profile not preserved")
			}
		})
	}
	old, err := resolveGatewayProfile(full, true, true, "1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		profile gateway.FixedFiatRuntimeProfile
		hash    string
	}{
		{"read-drain", gateway.FixedFiatRuntimeReadDrain, "90c5c459129d76a236a10b134b5447da99810f10f0a9c948c5ec2cae56f45af9"},
		{"manual-rub", gateway.FixedFiatRuntimeManual, "f98c35c8ff5606770dc857cf025b84c771a30c961eee8967f2dd3b5f7c0469ef"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveGatewayStartProfile(full, true, true, "0", tc.name)
			if err != nil || !got.selectedFixedFiat() || got.pin.Profile != tc.profile ||
				hex.EncodeToString(got.pin.CatalogSHA256[:]) != tc.hash ||
				len(got.steps) != int(tc.profile) || !slices.Equal(got.steps[:19], old.steps) ||
				got.steps[19] != gateway.FixedFiatReadDrainMigration() ||
				(tc.profile == gateway.FixedFiatRuntimeManual && got.steps[20] != gateway.FixedFiatManualIssueMigration()) {
				t.Fatal("wrong reviewed read/drain startup selection")
			}
			for _, wrong := range []string{"1", "true", "v19"} {
				conflict, err := resolveGatewayStartProfile(full, true, true, wrong, tc.name)
				if err == nil || conflict.selectedFixedFiat() {
					t.Fatal("mixed profile flags admitted")
				}
			}
			for _, wrong := range []gatewayEthereumSchema{{}, plain} {
				conflict, err := resolveGatewayStartProfile(wrong, true, true, "", tc.name)
				if err == nil || conflict.selectedFixedFiat() {
					t.Fatal("inexact old ledger selection admitted")
				}
			}
		})
	}
	for _, raw := range []string{"manual", "20", "1", "read-drain\n", " manual-rub", "legacy"} {
		got, err := resolveGatewayStartProfile(full, true, true, "", raw)
		if err == nil || got.selectedFixedFiat() {
			t.Fatal("unknown serving selector admitted")
		}
	}
}

func TestFixedFiatProjectInvoiceCreatedHookServingOptIn(t *testing.T) {
	full := gatewayEthereumSchema{tron: true, tokens: true, usdc: true, native: true, delegated: true, usdcPreviewDebt: true}
	t.Setenv(gatewayFixedFiatOffEnv, "0")
	for _, tc := range []struct {
		name, mode, profile string
		enabled, valid      bool
	}{
		{"unset preserves legacy", "", "", false, true},
		{"zero preserves legacy", "0", "", false, true},
		{"unset preserves Installed", "", gatewayManualCommonProfileSelection, false, true},
		{"zero preserves Installed", "0", gatewayManualCommonProfileSelection, false, true},
		{"option only for Installed", "1", gatewayManualCommonProfileSelection, true, true},
		{"legacy rejected", "1", "", false, false},
		{"read-drain rejected", "1", gatewayReadDrainProfileSelection, false, false},
		{"manual-rub rejected", "1", gatewayManualRUBProfileSelection, false, false},
		{"word rejected", "true", gatewayManualCommonProfileSelection, false, false},
		{"trailing whitespace rejected", "1\n", gatewayManualCommonProfileSelection, false, false},
		{"noncanonical zero rejected", "00", gatewayManualCommonProfileSelection, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(gatewayProjectInvoiceHookEnv, tc.mode)
			want, err := resolveGatewayStartProfile(full, true, true, "0", tc.profile)
			if err != nil {
				t.Fatal("baseline serving profile refused")
			}
			got, err := gatewayStartProfileFromEnv(full, true, true, tc.profile)
			if !tc.valid {
				if !errors.Is(err, errGatewayFixedFiatStartSelection) || got.selectedFixedFiat() || len(got.legacy.steps) != 0 {
					t.Fatal("unqualified hook mode did not fail closed")
				}
				return
			}
			want.pin.RequireProjectInvoiceCreatedHook = tc.enabled
			if err != nil || got.pin != want.pin || !slices.Equal(got.steps, want.steps) ||
				!slices.Equal(got.legacy.steps, want.legacy.steps) || got.legacy.fixedFiatOff != want.legacy.fixedFiatOff {
				t.Fatal("hook selection changed the existing profile or catalog pin")
			}
		})
	}
}

const testGatewayRUBPolicyFile = `{
 "schema":"huetix-manual-rub-operator-policy-v1",
 "project_id":"prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
 "actor_id":"fixture-actor",
 "revision":"scope-1",
 "installation_revision":"fixture-installation-1",
 "amount_revision":"fixture-amount-1",
 "fiat_per_usdt":"100.00",
 "recorded_at":"2026-12-09T11:59:00Z",
 "starts_at":"2026-12-09T12:00:00Z",
 "ends_at":"2026-12-09T13:00:00Z",
 "callback_version":2,
 "min_fiat_minor":"100",
 "max_fiat_minor":"1000000",
 "min_fiat_per_usdt":"50",
 "max_fiat_per_usdt":"200",
 "max_adjustment_cents":0
}`

func TestFixedFiatOptionalPolicyCannotReplaceWriterAuthority(t *testing.T) {
	readDrain := gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeReadDrain}
	rubOff := gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManual}
	rubOn := gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManual, WriterCapability: true}
	now := time.Date(2026, 12, 9, 12, 30, 0, 0, time.UTC)
	badFile := strings.Replace(testGatewayRUBPolicyFile, `"revision":"scope-1"`, `"revision":"scope-1","revision":"scope-2"`, 1)
	atExpiry := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, flag, path, input string
		state                   gateway.FixedFiatRuntimeState
		clock                   time.Time
		fileReads, clockReads   int
		admitted                bool
		wantErr                 bool
	}{
		{"ordinary dormant no file read", "", "/wrong", "", rubOn, now, 0, 0, false, false},
		{"force off no file read", "0", "/wrong", "", rubOn, now, 0, 0, false, false},
		{"nonexplicit flag", "true", "/policy", "", rubOn, now, 0, 0, false, true},
		{"read-drain cannot issue", "1", "/policy", "", readDrain, now, 0, 0, false, true},
		{"no EXECUTE no file read", "1", "/policy", "", rubOff, now, 0, 0, false, true},
		{"missing policy", "1", "", "", rubOn, now, 0, 0, false, true},
		{"bad policy no clock read", "1", "/policy", badFile, rubOn, now, 1, 0, false, true},
		{"expired only disables issue", "1", "/policy", testGatewayRUBPolicyFile, rubOn, atExpiry, 1, 1, false, true},
		{"rule not yet valid", "1", "/policy", testGatewayRUBPolicyFile, rubOn, now.Add(-time.Hour), 1, 1, false, true},
		{"granted and valid", "1", "/policy", testGatewayRUBPolicyFile, rubOn, now, 1, 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, clocks := 0, 0
			got, err := selectGatewayManualRUBPolicy(tc.state, tc.flag, tc.path,
				func(p string, n int64) ([]byte, error) {
					if p != "/policy" || n != maxGatewayManualRUBPolicyBytes {
						t.Fatal("policy read not bounded by protected target")
					}
					reads++
					return []byte(tc.input), nil
				},
				func() (time.Time, error) { clocks++; return tc.clock, nil })
			if reads != tc.fileReads || clocks != tc.clockReads || (got != nil) != tc.admitted ||
				errors.Is(err, errGatewayManualRUBPolicy) != tc.wantErr {
				t.Fatal("optional manual POST selection was not isolated")
			}
		})
	}
}

func TestFixedFiatManualPolicyRequiresExactSerialization(t *testing.T) {
	valid := testGatewayRUBPolicyFile
	cases := []string{
		valid + " true",
		strings.Replace(valid, `"min_fiat_minor"`, `"Min_fiat_minor"`, 1),
		strings.Replace(valid, `"max_adjustment_cents":0`, `"max_adjustment_cents":null`, 1),
		strings.Replace(valid, `"max_adjustment_cents":0`, `"max_adjustment_cents":5`, 1),
		strings.Replace(valid, `"max_adjustment_cents":0`, `"new_hidden_field":"on"`, 1),
		strings.Replace(valid, `"2026-12-09T13:00:00Z"`, `"2026-12-09T13:00:00+00:00"`, 1),
		strings.Replace(valid, `"2026-12-09T13:00:00Z"`, `"2026-12-09T13:00:00.0000001Z"`, 1),
		strings.Replace(valid, `"100.00"`, `0.01`, 1),
		strings.Replace(valid, `"100.00"`, `"1e2"`, 1),
		strings.Repeat(" ", maxGatewayManualRUBPolicyBytes+1),
	}
	for _, raw := range cases {
		if _, s, e, err := parseGatewayManualRUBPolicy([]byte(raw)); !errors.Is(err, errGatewayManualRUBPolicy) || !s.IsZero() || !e.IsZero() {
			t.Fatal("ambiguous or unsupported protected policy accepted")
		}
	}
}

func TestFixedFiatPrimaryValidationRejectsNonWritablePhysicalSessions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *pgconn.Result
		ok     bool
	}{
		{"primary read-write", &pgconn.Result{Rows: [][][]byte{{[]byte("t")}}}, true},
		{"read-only or standby", &pgconn.Result{Rows: [][][]byte{{[]byte("f")}}}, false},
		{"null", &pgconn.Result{Rows: [][][]byte{{nil}}}, false},
		{"extra columns", &pgconn.Result{Rows: [][][]byte{{[]byte("t"), []byte("t")}}}, false},
		{"extra rows", &pgconn.Result{Rows: [][][]byte{{[]byte("t")}, {[]byte("t")}}}, false},
		{"query failed", &pgconn.Result{Err: errors.New("untrusted command error")}, false},
		{"nil result", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkGatewayFixedFiatPrimaryResult(tc.result)
			if (err == nil) != tc.ok || (!tc.ok && !errors.Is(err, errGatewayFixedFiatPrimary)) {
				t.Fatal("selected PostgreSQL target returned an unqualified connection")
			}
		})
	}
	for _, required := range []string{"NOT pg_catalog.pg_is_in_recovery()", "default_transaction_read_only",
		"transaction_read_only", "session_replication_role", "pg_catalog.current_database()", "session_user", "current_user=session_user"} {
		if !strings.Contains(gatewayFixedFiatPrimarySQL, required) {
			t.Fatal("missing primary identity or writable session predicate")
		}
	}
}

func TestFixedFiatPrimaryGatePrecedesConfiguredPolicyOnEveryConnection(t *testing.T) {
	var trace []string
	writable := false
	configuredRefusal := errors.New("existing target selection refused")
	f := gateGatewayFixedFiatTarget(
		func(context.Context, *pgconn.PgConn) error {
			trace = append(trace, "enforced")
			if !writable {
				return errGatewayFixedFiatPrimary
			}
			return nil
		},
		func(context.Context, *pgconn.PgConn) error {
			trace = append(trace, "configured")
			return configuredRefusal
		},
	)
	ctx := t.Context()
	if err := f(ctx, nil); !errors.Is(err, errGatewayFixedFiatPrimary) {
		t.Fatal("configured target bypassed enforced readonly refusal")
	}
	writable = true
	if err := f(ctx, nil); !errors.Is(err, configuredRefusal) {
		t.Fatal("existing stricter policy was overridden")
	}
	writable = false
	if err := f(ctx, nil); !errors.Is(err, errGatewayFixedFiatPrimary) {
		t.Fatal("later readonly pool connection not revalidated")
	}
	if !slices.Equal(trace, []string{"enforced", "enforced", "configured", "enforced"}) {
		t.Fatal("wrong connection validation order")
	}
}

func TestReleaseSchemaMatchesAdmittedStockProfiles(t *testing.T) {
	full := gatewayEthereumSchema{tron: true, tokens: true, usdc: true, native: true, delegated: true, usdcPreviewDebt: true}
	base, err := resolveGatewayStartProfile(gatewayEthereumSchema{}, false, false, "", "")
	if err != nil || base.releaseSchema() != 7 {
		t.Fatal("base schema")
	}
	for _, tc := range []struct {
		off, profile string
		want         uint32
	}{
		{"", "", 18}, {"1", "", 19}, {"", "read-drain", 20}, {"", "manual-rub", 21}, {"", "manual-common", 22},
	} {
		p, err := resolveGatewayStartProfile(full, true, true, tc.off, tc.profile)
		if err != nil || p.releaseSchema() != tc.want {
			t.Fatalf("schema %d", tc.want)
		}
		if p.selectedFixedFiat() {
			p.steps[0].Name = "different"
		} else {
			p.legacy.steps[0].Name = "different"
		}
		if p.releaseSchema() != 0 {
			t.Fatal("different ledger at same length accepted")
		}
	}
}
