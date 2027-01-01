package gateway

import (
	"testing"
)

func TestBNBRuntimeProfileIsAdditiveAndExplicit(t *testing.T) {
	for _, tc := range []struct {
		usdc                               bool
		schema, issuance, source, pilot    string
		ok, schemaEnabled, issuanceEnabled bool
		count                              int
	}{
		{false, "", "", "", "", true, false, false, 7},
		{true, "0", "0", "", "", true, false, false, 9},
		{true, "1", "0", "", "", true, true, false, 12},
		{true, "1", "1", "private-source", "private-pilot", true, true, true, 12},
		{false, "1", "0", "", "", false, false, false, 0},
		{true, "0", "1", "", "", false, false, false, 0},
		{true, "0", "0", "private-source", "", false, false, false, 0},
		{true, "1", "yes", "", "", false, false, false, 0},
	} {
		c, err := ParseBNBRuntime(tc.usdc, tc.schema, tc.issuance, tc.source, tc.pilot)
		if (err == nil) != tc.ok {
			t.Fatalf("flags %q/%q usdc=%v error=%v", tc.schema, tc.issuance, tc.usdc, err)
		}
		if !tc.ok {
			continue
		}
		m := RuntimeMigrations(tc.usdc, c.Schema)
		if c.Schema != tc.schemaEnabled || c.Issuance != tc.issuanceEnabled || len(m) != tc.count {
			t.Fatalf("flags %q/%q gave %d steps", tc.schema, tc.issuance, len(m))
		}
		for i, prior := range USDCRuntimeMigrations(tc.usdc) {
			if m[i] != prior {
				t.Fatalf("immutable prefix changed at %d", i+1)
			}
		}
		if c.Schema && (m[9].Name != "bsc-native-bnb-observation" || m[10].Name != "bsc-native-bnb-settlement" || m[11].Name != "bsc-native-bnb-issuance") {
			t.Fatalf("BNB steps do not append in dependency order: %+v", m[9:])
		}
	}
	if RuntimeMigrations(false, true) != nil {
		t.Fatal("BNB without paired USDC schema must not select an old migration layout")
	}
}
