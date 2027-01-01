package gateway

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadTONSourceOptionalQuickNodeCredential(t *testing.T) {
	c, err := LoadTONSource("")
	if c != nil || err != nil {
		t.Fatal("unset file path must leave source unconfigured")
	}
	for _, tc := range []struct {
		name, input string
		want        bool
	}{
		{"legacy key", `{"endpoint":"https://toncenter.com/api/v3","api_key":"test-api-key"}`, true},
		{"legacy profile unchanged", `{"endpoint":"https://provider.example.test/api/v3","api_key":"test-api-key","profile":"toncenter-v3-indexed-mc-v1"}`, true},
		{"QuickNode key", `{"endpoint":"https://reserve.ton.quiknode.pro/api/v3","quicknode_x_token":"test-token"}`, true},
		{"both keys", `{"endpoint":"https://reserve.ton.quiknode.pro/api/v3","quicknode_x_token":"test-token","api_key":"test-api-key"}`, false},
		{"keyless file not a live source", `{"endpoint":"https://reserve.ton.quiknode.pro/api/v3"}`, false},
		{"disallowed host", `{"endpoint":"https://other.example.test/api/v3","quicknode_x_token":"test-token"}`, false},
		{"non-HTTPS", `{"endpoint":"http://reserve.ton.quiknode.pro/api/v3","quicknode_x_token":"test-token"}`, false},
		{"no operator-supplied header", `{"endpoint":"https://reserve.ton.quiknode.pro/api/v3","quicknode_x_token":"test-token","auth_header":"X-Custom"}`, false},
		{"trailing JSON", `{"endpoint":"https://reserve.ton.quiknode.pro/api/v3","quicknode_x_token":"test-token"}{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.json")
			if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			source, err := LoadTONSource(path)
			if source != nil {
				defer source.Close()
			}
			if tc.want {
				if source == nil || err != nil {
					t.Fatal("valid protected source rejected", err)
				}
			} else if source != nil || err == nil || err.Error() != "TON source configuration refused" {
				t.Fatal("bad source was not rejected without credential or endpoint detail")
			}
		})
	}
}
