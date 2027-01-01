package merchant

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestFlatEPUSDTCompatibility(t *testing.T) {
	// The fixtures supply the signed bytes and the corresponding merchant inputs.
	raw, err := os.ReadFile("testdata/flat-profiles.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		ID               string
		Key              string
		Wire             string
		SignatureMessage string `json:"signature_message"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 15 {
		t.Fatal("expected all 15 flat-profile compatibility cases")
	}
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			fields := decodeGoldenFields(t, tc.Wire)
			message, err := flatMessage(fields)
			if err != nil || message != tc.SignatureMessage {
				t.Fatal("authenticated text differs from the independent vector")
			}
			tag := fields["signature"]
			if !VerifyFlatSignature(fields, tc.Key, tag) {
				t.Fatal("fixed callback signature was refused")
			}
			if VerifyFlatSignature(fields, tc.Key+"-other", tag) {
				t.Fatal("accepted the callback with the wrong fixture key")
			}
			delete(fields, "amount")
			if VerifyFlatSignature(fields, tc.Key, tag) {
				t.Fatal("accepted a missing amount under the original signature")
			}
		})
	}
}

func decodeGoldenFields(t *testing.T, wire string) map[string]any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(wire))
	d.UseNumber()
	var fields map[string]any
	if err := d.Decode(&fields); err != nil {
		t.Fatal(err)
	}
	return fields
}
