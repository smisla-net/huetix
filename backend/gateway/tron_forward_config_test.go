package gateway

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

func TestTRONForwardPollConfigPreservesScanner(t *testing.T) {
	key := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(key, []byte("offline-fixture-value"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"", "10", "30", "31", "not-an-int", "99999999999999999999"} {
		t.Run(env, func(t *testing.T) {
			var w Workers
			err := w.ConfigureTRON(TRONRuntimeConfig{Schema: true, USDTIssuance: true, APIKeyFile: key, ForwardPollSeconds: env})
			if err != nil || w.tron == nil || w.tron.scanner == nil || !w.tron.issuing(tron.USDT) || w.tron.preview != nil {
				t.Fatalf("only cadence may change, configure error: %v", err)
			}
		})
	}
}
