package gateway

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// Configuration must not connect or enable issuance/preview just to observe.
func TestUSDCRequestSampleMount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(path, []byte("https://unused.invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []USDCRuntimeConfig{{Schema: true, SourceFile: path}, {Schema: true, SourceFile: path, AttemptSample: true}, {Schema: true, AttemptSample: true}} {
		w := &Workers{db: new(sql.DB)}
		if err := w.ConfigureUSDC(cfg); err != nil {
			t.Fatal(err)
		}
		want := cfg.AttemptSample && cfg.SourceFile != ""
		if (w.usdc.attemptSample != nil) != want || w.usdc.preview != nil || w.usdc.quote != nil {
			t.Fatal("sample selector altered other gates or bound wrong source")
		}
		if w.usdc.source != nil {
			w.usdc.source.Close()
		}
	}
}
