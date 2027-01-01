package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func rememberDiagnostic(t *testing.T, d *catchUpDiagnostic) {
	t.Helper()
	t.Cleanup(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.finishLocked("deadline")
	})
}

func readDiagnostic(t *testing.T, result <-chan CatchUpDiagnosticReport) CatchUpDiagnosticReport {
	t.Helper()
	select {
	case report, ok := <-result:
		if !ok {
			t.Fatal("diagnostic report already consumed")
		}
		if _, ok := <-result; ok {
			t.Fatal("diagnostic returned multiple reports")
		}
		return report
	case <-time.After(time.Second):
		t.Fatal("no diagnostic report")
		return CatchUpDiagnosticReport{}
	}
}

func TestCatchUpDiagnosticIsOffAndBounded(t *testing.T) {
	w := &Worker{source: &HTTP{}, cfg: Config{ReadyMaxLag: 64}, status: Status{Lag: 64}}
	if w.beginCatchUpTrace() != nil {
		t.Fatal("diagnostic ran without explicit arming")
	}
	result, ok := w.ArmCatchUpDiagnostic()
	if !ok || result == nil {
		t.Fatal("opt-in refused")
	}
	rememberDiagnostic(t, w.catchUpDiagnostic.Load())
	if _, ok := w.ArmCatchUpDiagnostic(); ok {
		t.Fatal("second arm while one window is active")
	}
	if w.beginCatchUpTrace() != nil {
		t.Fatal("at-limit pass measured")
	}
	w.status.Lag++
	for i := 0; i < 10; i++ {
		trace := w.beginCatchUpTrace()
		if trace == nil {
			t.Fatalf("missing trace %d", i)
		}
		trace.finish(true, nil, time.Now())
	}
	if trace := w.beginCatchUpTrace(); trace != nil {
		t.Fatal("more than ten passes")
	}
	report := readDiagnostic(t, result)
	if report.Completion != "limit" || len(report.Passes) != 10 {
		t.Fatal(report)
	}
	for _, pass := range report.Passes {
		if pass.Outcome != "advanced" || pass.Elapsed < 0 || pass.OtherElapsed != pass.Elapsed {
			t.Fatal(pass)
		}
	}
}

func TestCatchUpDiagnosticDeadlineIgnoresOverrunningPass(t *testing.T) {
	// No 30-second sleep: pass exact synthetic before/at-cutoff times through
	// the same bounded collector and assert the endpoint is exclusive.
	now := time.Now()
	d := startCatchUpDiagnostic(now, 30*time.Second)
	rememberDiagnostic(t, d)
	before := catchUpPassTrace{target: d, began: now}
	before.finish(false, ErrStale, now.Add(29*time.Second))
	during := catchUpPassTrace{target: d, began: now.Add(29 * time.Second)}
	during.finish(true, nil, now.Add(30*time.Second))
	r := readDiagnostic(t, d.report)
	if r.Completion != "deadline" || len(r.Passes) != 1 || r.Passes[0].Outcome != "stale" {
		t.Fatal(r)
	}
	idle := startCatchUpDiagnostic(time.Now(), time.Millisecond)
	rememberDiagnostic(t, idle)
	r = readDiagnostic(t, idle.report)
	if r.Completion != "deadline" || len(r.Passes) != 0 {
		t.Fatal(r)
	}
}

func TestCatchUpDiagnosticMeasuresWindowAndCommitWithFixture(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Method string
			Params []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var result any
		switch req.Method {
		case "eth_chainId":
			result = "0x38"
		case "eth_getBlockByNumber":
			var tag string
			if err := json.Unmarshal(req.Params[0], &tag); err != nil {
				t.Error(err)
				return
			}
			n := uint64(36)
			if tag != "finalized" {
				var err error
				n, err = quantity(tag)
				if err != nil {
					t.Error(err)
					return
				}
			}
			result = map[string]any{"number": hexQ(n), "hash": hd(n).Hash, "timestamp": hexQ(hd(n).Time)}
		case "eth_getLogs":
			var filter map[string]any
			if err := json.Unmarshal(req.Params[0], &filter); err != nil {
				t.Error(err)
				return
			}
			lo, _ := quantity(filter["fromBlock"].(string))
			hi, _ := quantity(filter["toBlock"].(string))
			if hi-lo+1 > 6 {
				w.WriteHeader(413)
				return
			}
			result = []Log{}
		default:
			t.Errorf("unexpected RPC fixture method %s", req.Method)
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer server.Close()
	h := &HTTP{endpoint: server.URL, client: server.Client(), maxLogs: 1000}
	p := &mem{cur: []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}}
	scan := &Scanner{Source: h, Store: p, MaxBlocks: 512, GroupSize: 32}
	trace := &catchUpPassTrace{}
	advanced, err := scan.Step(context.WithValue(context.Background(), catchUpTraceKey{}, trace))
	projection := trace.entry
	if !advanced || err != nil || p.cur[0].Height != 14 || p.commits != 1 ||
		!projection.ScannerEntered || projection.CommittedSpan != 4 || projection.LearnedSpan != 4 ||
		projection.RangeHalves != 3 || projection.GroupHalves != 0 ||
		projection.RPCCalls != 8 || calls.Load() != 8 || projection.RPCElapsed <= 0 {
		t.Fatalf("unexpected measurement: %+v, advanced %t, calls %d, err %v", projection, advanced, calls.Load(), err)
	}

	scan.Store = diagnosticFailedStore{mem: p}
	second := &catchUpPassTrace{}
	if ok, err := scan.Step(context.WithValue(context.Background(), catchUpTraceKey{}, second)); ok ||
		err == nil || second.entry.CommittedSpan != 0 || second.entry.LearnedSpan != 4 || p.cur[0].Height != 14 ||
		diagnosticOutcome(ok, err) != "other" {
		t.Fatalf("failed commit was not classified conservatively: %+v, ok %t, err %v", second.entry, ok, err)
	}
}

type diagnosticFailedStore struct{ *mem }

func (s diagnosticFailedStore) CommitRange(context.Context, []Cursor, Header, []Event) error {
	return errors.New("private fixture failure text")
}

func TestCatchUpDiagnosticWorkerReportsThrottleWithoutProviderDetails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(429)
		fmt.Fprint(w, "private fixture response text")
	}))
	defer server.Close()
	h := &HTTP{endpoint: server.URL, client: server.Client(), maxLogs: 1000}
	w := &Worker{source: h, cfg: Config{Poll: 2 * time.Second, ReadyMaxLag: 64}, status: Status{Lag: 140}}
	result, ok := w.ArmCatchUpDiagnostic()
	if !ok {
		t.Fatal("arm refused")
	}
	d := w.catchUpDiagnostic.Load()
	rememberDiagnostic(t, d)
	if advanced, err := w.Step(context.Background()); advanced || !errors.Is(err, ErrUnavailable) {
		t.Fatal(advanced, err)
	}
	d.mu.Lock()
	d.finishLocked("deadline")
	d.mu.Unlock()
	report := readDiagnostic(t, result)
	if len(report.Passes) != 1 || report.Passes[0].Outcome != "throttled" ||
		report.Passes[0].RPCCalls != 1 || report.Passes[0].ScannerEntered ||
		report.Passes[0].CommittedSpan != 0 || report.Passes[0].CommitRangeElapsed != 0 {
		t.Fatal(report)
	}
	wire, err := json.Marshal(report)
	if err != nil || strings.Contains(string(wire), "private fixture") || strings.Contains(string(wire), server.URL) {
		t.Fatal("unsafe diagnostic projection")
	}
}
