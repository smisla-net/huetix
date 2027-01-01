package gateway

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func TestEthereumOwnerTokenSourceModeWithoutRPC(t *testing.T) {
	dir := t.TempDir()
	configured := filepath.Join(dir, "configured")
	refused := filepath.Join(dir, "refused")
	if err := os.WriteFile(configured, []byte("https://ethereum-source.fixture.invalid/rpc"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refused, []byte("not an Ethereum endpoint"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, source string
		schema       bool
		mode         owner.EthereumTokenSourceMode
		wantError    bool
	}{
		{"schema_absent", configured, false, "", false},
		{"not_configured", "", true, owner.EthereumTokenSourceNotConfigured, true},
		{"file_unavailable", filepath.Join(dir, "absent"), true, owner.EthereumTokenSourceConfigurationRefused, true},
		{"malformed", refused, true, owner.EthereumTokenSourceConfigurationRefused, true},
		{"locally_configured_not_verified", configured, true, owner.EthereumTokenSourcePrimaryOnly, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w Workers
			err := w.ConfigureEthereum(EthereumRuntimeConfig{
				Schema: tc.schema, SourceFile: tc.source, USDC: true, USDTIssuance: true, USDCIssuance: true,
			})
			if (err != nil) != tc.wantError {
				t.Fatal("unexpected startup outcome")
			}
			if !tc.schema {
				if w.eth != nil || w.eth.ownerConfig() != nil {
					t.Fatal("schema absent must not mount the owner route")
				}
				return
			}
			if w.eth == nil || w.eth.ownerConfig() == nil || w.eth.tokenSourceMode != tc.mode {
				t.Fatal("incorrect bounded startup state")
			}
			for _, method := range []string{ethrail.USDT, ethrail.USDC} {
				ready, err := w.eth.ready(t.Context(), nil, method, "", time.Now().UTC())
				if ready || err != nil {
					t.Fatal("configuration alone must not qualify a token watch")
				}
			}
		})
	}
}
