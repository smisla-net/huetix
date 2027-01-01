package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
)

func TestGatewayDelegatedSchemaExplicitAndAppendOnly(t *testing.T) {
	for _, k := range []string{"HUETIX_M0_TRON_SCHEMA", "HUETIX_M0_ETH_SCHEMA", "HUETIX_M0_ETH_USDC_SCHEMA", "HUETIX_M0_ETH_NATIVE_SCHEMA"} {
		t.Setenv(k, "1")
	}
	t.Setenv(ethDelegatedIssueEnv, "1")
	t.Setenv(ethDelegatedSchemaEnv, "")
	prev := gatewayEthereumSchemaFromEnv().migrations(true, true)
	if len(prev) != 16 {
		t.Fatal("issuance consent must never select schema")
	}
	t.Setenv(ethDelegatedSchemaEnv, "1")
	next := gatewayEthereumSchemaFromEnv().migrations(true, true)
	if len(next) != 17 || !reflect.DeepEqual(next[:16], prev) {
		t.Fatal("migrate/runtime schema selector did not preserve prefix")
	}
	t.Setenv("HUETIX_M0_ETH_NATIVE_SCHEMA", "")
	if got := gatewayEthereumSchemaFromEnv().migrations(true, true); got != nil {
		t.Fatal("delegated schema cannot skip the installed native prefix")
	}
}

func TestGatewayUSDCPreviewDebtSchemaUsesCanonicalPrefix(t *testing.T) {
	for _, key := range []string{"HUETIX_M0_TRON_SCHEMA", "HUETIX_M0_ETH_SCHEMA", "HUETIX_M0_ETH_USDC_SCHEMA", "HUETIX_M0_ETH_NATIVE_SCHEMA", ethDelegatedSchemaEnv} {
		t.Setenv(key, "1")
	}
	t.Setenv("HUETIX_M0_USDC_PREVIEW", "1")
	t.Setenv(usdcPreviewDebtSchemaEnv, "")
	previous := gatewayEthereumSchemaFromEnv().migrations(true, true)
	if len(previous) != 17 {
		t.Fatal("preview flag cannot install schema")
	}
	t.Setenv(usdcPreviewDebtSchemaEnv, "1")
	extended := gatewayEthereumSchemaFromEnv().migrations(true, true)
	if len(extended) != 18 || !reflect.DeepEqual(previous, extended[:17]) || extended[17].Name != "bsc-usdc-preview-debt" {
		t.Fatal("explicit debt migration must be exactly version 18")
	}
	t.Setenv(ethDelegatedSchemaEnv, "0")
	if got := gatewayEthereumSchemaFromEnv().migrations(true, true); got != nil {
		t.Fatal("must not install debt at a conflicting history position")
	}
}

func delegatedFixtureConfig() string {
	return `{"control":{"anchor_height":100,"anchor_hash":"0x` + strings.Repeat("a", 64) + `","anchor_time":1796531000,"tx_id":"0x` +
		strings.Repeat("b", 64) + `","recipient":"0x` + strings.Repeat("c", 40) + `","pinned_code":"0xef0100` +
		strings.Repeat("d", 40) + `","raw_wei":"1500"},"routes":[{"project_id":"prj_` + strings.Repeat("e", 32) + `","enrollment_id":"fixture-a"}]}`
}

func gatewayDelegatedConfigFile(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "never-log-private-marker")
	if e := os.WriteFile(path, []byte(body), mode); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(path, mode); e != nil {
		t.Fatal(e)
	}
	return path
}

func TestGatewayDelegatedRoutesRejectInvalidAndDoNotLeak(t *testing.T) {
	valid := delegatedFixtureConfig()
	proof, routes, err := readDelegatedRoutes(gatewayDelegatedConfigFile(t, valid, 0600))
	if err != nil || proof == nil || proof.Anchor.Height != 100 || proof.RawWei != "1500" || routes["prj_"+strings.Repeat("e", 32)] != "fixture-a" || len(routes) != 1 {
		t.Fatal("valid protected route rejected", err)
	}
	cases := []struct {
		name, body string
		mode       os.FileMode
	}{
		{"permissions", valid, 0644},
		{"unknown", strings.Replace(valid, `"raw_wei":"1500"`, `"raw_wei":"1500","unknown":"never-log-private-marker"`, 1), 0600},
		{"duplicate key", strings.Replace(valid, `"raw_wei":"1500"`, `"raw_wei":"1500","raw_wei":"1"`, 1), 0600},
		{"case-fold", strings.Replace(valid, "raw_wei", "Raw_Wei", 1), 0600},
		{"duplicate route", strings.Replace(valid, `"enrollment_id":"fixture-a"}]`, `"enrollment_id":"fixture-a"},{"project_id":"prj_`+strings.Repeat("a", 32)+`","enrollment_id":"fixture-a"}]`, 1), 0600},
		{"bad amount", strings.Replace(valid, `"1500"`, `"01500"`, 1), 0600},
		{"overflow amount", strings.Replace(valid, `"1500"`, `"`+strings.Repeat("9", 78)+`"`, 1), 0600},
		{"zero designator", strings.Replace(valid, strings.Repeat("d", 40), strings.Repeat("0", 40), 1), 0600},
		{"deep", strings.Repeat("[", 40) + valid + strings.Repeat("]", 40), 0600},
		{"trailing", valid + ` {"never-log-private-marker":1}`, 0600},
		{"too large", valid + strings.Repeat(" ", maxDelegatedFileBytes+1), 0600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, r, e := readDelegatedRoutes(gatewayDelegatedConfigFile(t, tc.body, tc.mode))
			if e != errDelegatedRoutes || p != nil || r != nil || strings.Contains(e.Error(), "never-log-private-marker") {
				t.Fatal("bad configuration was admitted or leaked", e)
			}
		})
	}
}

func TestGatewayDelegatedStartupResumesWithoutIssuance(t *testing.T) {
	const absent = "never-log-private-marker"
	trace := gatewayDelegatedConfigFile(t, "https://trace.example.test/"+absent, 0600)
	badTrace := gatewayDelegatedConfigFile(t, "not-used", 0644)
	routes := gatewayDelegatedConfigFile(t, delegatedFixtureConfig(), 0600)
	type call struct {
		trace string
		on    bool
	}
	cases := []struct {
		name, issue, trace, routes       string
		schema, failAdmission, failTrace bool
		want                             []call
	}{
		{name: "off preserves proof source without reading expired controls", schema: true, trace: trace, routes: absent, want: []call{{trace, false}}},
		{name: "schema off performs no delegated work", issue: "1", trace: trace, routes: routes},
		{name: "malformed control resumes historic", schema: true, issue: "1", trace: trace, routes: absent, want: []call{{trace, false}}},
		{name: "explicit approval still requires qualified runtime config", schema: true, issue: "1", trace: trace, routes: routes, failAdmission: true, want: []call{{trace, true}, {trace, false}}},
		{name: "explicit approval passes private control", schema: true, issue: "1", trace: trace, routes: routes, want: []call{{trace, true}}},
		{name: "refused trace cannot stop durable settlement", schema: true, issue: "1", trace: trace, routes: routes, failTrace: true, want: []call{{trace, true}, {trace, false}, {"", false}}},
		{name: "unprotected trace cannot admit issuance", schema: true, issue: "1", trace: badTrace, routes: routes, want: []call{{"", false}}},
		{name: "typo does not enable issuing", schema: true, issue: "true", trace: trace, routes: routes, want: []call{{trace, false}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []call
			var warnings []string
			env := map[string]string{ethDelegatedIssueEnv: tc.issue, ethDelegatedTraceEnv: tc.trace, ethDelegatedRoutesEnv: tc.routes}
			configureGatewayDelegated(tc.schema, func(k string) string { return env[k] }, func(path string, control *ethnative.DelegatedProofControl, active map[string]string) error {
				on := len(active) > 0
				if on != (control != nil) {
					t.Fatal("partial authorization configuration leaked to the runtime")
				}
				calls = append(calls, call{path, on})
				if on && tc.failAdmission || path != "" && tc.failTrace {
					return errors.New(absent)
				}
				return nil
			}, func(s string) { warnings = append(warnings, s) })
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("unexpected configure calls: count got %d want %d", len(calls), len(tc.want))
			}
			if strings.Contains(strings.Join(warnings, " "), absent) {
				t.Fatal("operator file or source error leaked into logs")
			}
		})
	}
}
