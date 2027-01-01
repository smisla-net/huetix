package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBNBUSDCSuccessorCallbackConfigIsExact(t *testing.T) {
	prefix := `{"project_id":"prj_` + strings.Repeat("a", 32) + `","recipient":"0x` + strings.Repeat("a", 40) + `",
	 "callback_version":3,"callback_destination":"https://fixture.example.org/callback","callback_key_sha256":"` + strings.Repeat("a", 64) + `"`
	for _, tc := range []struct {
		name, fields, replacement string
		accepted                  bool
		version                   int64
	}{
		{"strict", "", "", true, 0}, {"only-exact-successor", `,"usdc_successor_callback_version":8`, "", true, 8},
		{"null", `,"usdc_successor_callback_version":null`, "", false, 0}, {"zero", `,"usdc_successor_callback_version":0`, "", false, 0},
		{"nan", `,"usdc_successor_callback_version":"8"`, "", false, 0}, {"fraction", `,"usdc_successor_callback_version":8.5`, "", false, 0},
		{"equal", `,"usdc_successor_callback_version":3`, "", false, 0}, {"older", `,"usdc_successor_callback_version":2`, "", false, 0},
		{"duplicate", `,"usdc_successor_callback_version":8,"usdc_successor_callback_version":9`, "", false, 0},
		{"missing-frozen", `,"usdc_successor_callback_version":8`, `"callback_version":3,`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := prefix + tc.fields + "}"
			if tc.replacement != "" {
				raw = strings.Replace(raw, tc.replacement, "", 1)
			}
			file := filepath.Join(t.TempDir(), "pilot.json")
			if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			p, err := readBNBPilotFile(file)
			if (err == nil) != tc.accepted || err == nil && (p.CallbackVersion != 3 || p.USDCSuccessorCallbackVersion != tc.version) {
				t.Fatalf("unexpected protected pilot parse: accepted=%v successor=%d", err == nil, p.USDCSuccessorCallbackVersion)
			}
		})
	}
}
