package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// The asynchronous logger and the test synchronize via this bounded channel;
// a fake timer advancing is not a memory barrier with an earlier Len call.
type sampleTestWriter chan []byte

func (w sampleTestWriter) Write(p []byte) (int, error) {
	w <- bytes.Clone(p)
	return len(p), nil
}

func TestTRONRequestSampleConfiguredButDoesNotEnablePreview(t *testing.T) {
	key := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(key, []byte("offline-fixture-only"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		on          bool
		cancelEarly bool
	}{{"default", false, false}, {"explicit", true, false}, {"shutdown_before_cutoff", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			logLines := make(sampleTestWriter, 2)
			old := slog.Default()
			stdWriter, stdFlags := log.Writer(), log.Flags()
			slog.SetDefault(slog.New(slog.NewJSONHandler(logLines, nil)))
			t.Cleanup(func() { slog.SetDefault(old); log.SetOutput(stdWriter); log.SetFlags(stdFlags) })
			synctest.Test(t, func(t *testing.T) {
				var w Workers
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if err := w.ConfigureTRONContext(ctx, TRONRuntimeConfig{Schema: true, USDTIssuance: true, APIKeyFile: key, RequestSample: tc.on}); err != nil {
					t.Fatal(err)
				}
				if w.tron.scanner == nil || w.tron.preview != nil || !w.tron.issuing(tron.USDT) {
					t.Fatal("config affected scanner, preview or issuance")
				}
				time.Sleep(15*time.Minute - time.Nanosecond)
				synctest.Wait()
				if len(logLines) != 0 {
					t.Fatal("early report")
				}
				if tc.cancelEarly {
					cancel()
					synctest.Wait()
				}
				time.Sleep(16 * time.Minute)
				synctest.Wait()
				if !tc.on || tc.cancelEarly {
					if len(logLines) != 0 {
						t.Fatal("unexpected OFF report")
					}
					return
				}
				if len(logLines) != 1 {
					t.Fatalf("completed report count=%d", len(logLines))
				}
				var line struct{ Msg, Aggregate string }
				if err := json.Unmarshal(bytes.TrimSpace(<-logLines), &line); err != nil || line.Msg != "TRON request sample v1" {
					t.Fatal("missing or multiple completed reports", err)
				}
				var s struct {
					WindowMS int64             `json:"window_ms"`
					Started  *uint64           `json:"started"`
					Rows     []json.RawMessage `json:"rows"`
				}
				if err := json.Unmarshal([]byte(line.Aggregate), &s); err != nil || s.WindowMS != 900000 || s.Started == nil || *s.Started != 0 || s.Rows == nil || len(s.Rows) != 0 {
					t.Fatal("unexpected idle report", err)
				}
			})
		})
	}
}
