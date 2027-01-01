package gateway

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

func TestOptionalReserveConfigDoesNotProbeOrBlockStartup(t *testing.T) {
	var requests atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
	}))
	defer local.Close()
	db := new(sql.DB) // constructor must neither read PG nor call either source
	w, err := NewWorkersWithRPCConfig(db, RPCConfig{primary: local.URL, reserve: "http://remote.invalid/private-credential", primaryHistoryMaxAge: time.Hour, reserveHistoryMaxAge: 3 * time.Hour})
	if err != nil || w == nil || w.scanner == nil || !w.reserveInvalid || requests.Load() != 0 {
		t.Fatal("bad optional reserve disabled the primary or constructor performed network I/O")
	}
	w, err = NewWorkersWithRPCConfig(db, RPCConfig{primary: "http://invalid-primary.invalid/private-credential", reserve: local.URL})
	if err != nil || w == nil || w.scanner != nil || w.sourceConfig.State != "unavailable" || requests.Load() != 0 {
		t.Fatal("malformed primary should not promote a reserve or block the nonfinancial service")
	}
	w, err = NewWorkersWithRPCConfig(db, RPCConfig{primaryInvalid: true})
	if err != nil || w == nil || w.scanner != nil || w.sourceConfig.State != "unavailable" {
		t.Fatal("unreadable primary should not stop the service")
	}
}

func TestBSCUSDTReserveDeclinesSharedUSDCSource(t *testing.T) {
	const reserve = "https://keyless.invalid/synthetic"
	const alias = "https://KEYLESS.invalid.:443/synthetic"
	const distinct = "https://different.invalid/synthetic"
	const refused = "optional BSC USDT reserve refused: endpoint shared with BSC USDC"
	for _, tc := range []struct {
		name, reserveOverride, selected, wantUSDCError string
		wantRefused, wantSnapshot                      bool
	}{
		{name: "configured USDC even when issuance is off", selected: alias, wantRefused: true, wantSnapshot: true},
		{name: "same valid wire query", reserveOverride: reserve + "?a=1&b=2", selected: alias + "?a=1&b=2",
			wantRefused: true, wantSnapshot: true},
		{name: "malformed query never aliases", selected: alias + "?route=%zz", wantSnapshot: true},
		{name: "equal malformed wire query still does not alias", reserveOverride: reserve + "?route=%zz",
			selected: alias + "?route=%zz", wantSnapshot: true},
		{name: "different wire query order", reserveOverride: reserve + "?a=1&b=2", selected: alias + "?b=2&a=1", wantSnapshot: true},
		{name: "explicit empty wire query", selected: alias + "?", wantSnapshot: true},
		{name: "different endpoint unchanged", selected: distinct, wantSnapshot: true},
		{name: "USDC source off"},
		{name: "missing USDC file", wantUSDCError: "USDC source file unavailable", wantSnapshot: true},
		{name: "invalid USDC source keeps its own error", selected: "https://user@KEYLESS.invalid:443/synthetic",
			wantUSDCError: "USDC source unavailable", wantSnapshot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := RPCConfig{primary: "https://primary.invalid/synthetic", reserve: reserve,
				primaryHistoryMaxAge: time.Hour, reserveHistoryMaxAge: 8 * time.Hour}
			if tc.reserveOverride != "" {
				before.reserve = tc.reserveOverride
			}
			var sourceFile string
			if tc.wantSnapshot {
				sourceFile = filepath.Join(t.TempDir(), "usdc-source")
				if tc.selected != "" {
					if err := os.WriteFile(sourceFile, []byte(tc.selected+"\n"), 0600); err != nil {
						t.Fatal("fixture source file could not be written")
					}
				}
			}
			usdc := USDCRuntimeConfig{Schema: true, SourceFile: sourceFile}
			after, usdc, err := GuardBSCUSDTReserveForUSDC(before, usdc)
			want := before
			if tc.wantRefused {
				want.reserve, want.reserveHistoryMaxAge, want.reserveInvalid = "", 0, true
				if err == nil || err.Error() != refused {
					t.Fatal("missing sanitized shared endpoint refusal")
				}
			} else if err != nil {
				t.Fatal("unrelated USDT reserve was refused")
			}
			if after != want || (usdc.sourceSnapshot != nil) != tc.wantSnapshot {
				t.Fatal("guard changed an unrelated USDT lane or snapshotted an inactive source")
			}
			// Use the guarded selection even if the source file changes before setup.
			if tc.wantRefused {
				if err := os.WriteFile(sourceFile, []byte("not an endpoint\n"), 0600); err != nil {
					t.Fatal("fixture replacement source file could not be written")
				}
			}
			w, err := NewWorkersWithRPCConfig(new(sql.DB), after)
			if err != nil || w == nil || w.scanner == nil || w.reserveInvalid != tc.wantRefused {
				t.Fatal("guard blocked or changed the USDT primary constructor")
			}
			err = w.ConfigureUSDC(usdc)
			if tc.wantUSDCError != "" {
				if err == nil || err.Error() != tc.wantUSDCError {
					t.Fatal("USDC error semantics changed")
				}
			} else if err != nil || w.usdc == nil || (w.usdc.observation != nil) != (sourceFile != "") {
				t.Fatal("USDC setup did not preserve its admitted source")
			}
		})
	}
}

func TestFailoverStatusAliasesAreSanitizedAndGateReadiness(t *testing.T) {
	now := time.Now()
	base := scanner.Status{Cursor: 101, Finalized: 101, LastCheck: now, ActiveSource: "reserve",
		RecoveryState: "ready", SourceGeneration: 4, CheckedGeneration: 4, LastPassOK: true}
	if !sourceQualificationReady(base) {
		t.Fatal("a checked, healthy reserve must qualify for the existing readiness query")
	}
	for _, edit := range []func(*scanner.Status){
		func(st *scanner.Status) { st.RecoveryState = "switching" },
		func(st *scanner.Status) { st.RecoveryState = "cooldown" },
		func(st *scanner.Status) { st.RecoveryState = "hold" },
		func(st *scanner.Status) { st.CheckedGeneration-- },
		func(st *scanner.Status) { st.LastPassOK = false },
		func(st *scanner.Status) { st.ActiveSource = "none" },
	} {
		st := base
		edit(&st)
		got := projectSourceStatus(st, now)
		if sourceQualificationReady(st) || got.State != "unavailable" || got.Ready {
			t.Fatal("unqualified lane became publicly ready")
		}
	}
	unknown := base
	unknown.ActiveSource, unknown.RecoveryState, unknown.Error = "https://primary.invalid/provider-private",
		"https://reserve.invalid/provider-private", "dial https://reserve.invalid/provider-private failed"
	unknown.HeldSource = "unknown-provider-secret"
	got := projectSourceStatus(unknown, now)
	wire, err := json.Marshal(got)
	if err != nil || got.ActiveSource != "none" || got.FailoverState != "hold" || got.HeldSource != "" || got.Ready || strings.Contains(string(wire), "private") ||
		strings.Contains(string(wire), "https://") {
		t.Fatal("unknown source diagnostic leaked or opened payment readiness")
	}
}

func TestSingleSourceWorkerPreservesRetryAfter(t *testing.T) {
	const poll = 250 * time.Millisecond
	for _, tc := range []struct {
		name, header string
		status       int
		delay        time.Duration
	}{
		{name: "explicit 429", header: "2", status: http.StatusTooManyRequests, delay: 2 * time.Second},
		{name: "quota in HTTP 200", header: "2", status: http.StatusOK, delay: 2 * time.Second},
		{name: "explicit zero 503", header: "0", status: http.StatusServiceUnavailable, delay: poll},
		{name: "unknown delay 429", status: http.StatusTooManyRequests, delay: 40 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var received atomic.Int32
			local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":429,"message":"synthetic quota exceeded"}}`))
					return
				}
				http.Error(w, "synthetic retry", tc.status)
			}))
			defer local.Close()
			w, err := scanner.NewWorker(new(sql.DB), local.URL, scanner.Config{Poll: poll})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Step(t.Context()); err == nil || received.Load() != 1 {
				t.Fatal("one throttle should stop the current pass without another RPC")
			}
			st := w.Status()
			if st.RecoveryState != "cooldown" || st.RetryAt.Sub(st.LastCheck) != tc.delay {
				t.Fatalf("wrong scheduled cooldown: %s", st.RetryAt.Sub(st.LastCheck))
			}
			want := scanner.ErrUnavailable.Error()
			if tc.status == http.StatusTooManyRequests {
				want = primaryHTTP429Diagnostic
			}
			if got := projectSourceStatus(st, st.LastCheck); got.LastError != want || got.Ready || got.State != "unavailable" {
				t.Fatal("wrong active single-source cause or readiness")
			}
			if got := projectSourceStatus(st, st.RetryAt); got.LastError != scanner.ErrUnavailable.Error() {
				t.Fatal("expired cooldown still advertised an HTTP 429")
			}
			st.ActiveSource = "none"
			if got := projectSourceStatus(st, st.LastCheck); got.LastError != scanner.ErrUnavailable.Error() {
				t.Fatal("mixed sources attributed a single endpoint's error")
			}
			if _, err := w.Step(t.Context()); err == nil || received.Load() != 1 {
				t.Fatal("legacy single-source path retried before its qualified cooldown")
			}
		})
	}
}

func TestRuntimeKeepsPrimaryCooldownWithRefusedReserve(t *testing.T) {
	var requests atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "30")
		http.Error(w, "synthetic throttling", http.StatusTooManyRequests)
	}))
	defer local.Close()
	// This checks the status projection, not saved PostgreSQL state.
	// A closed pool also bars any fallback cursor query from reaching a DB.
	db := sql.OpenDB(&readinessFixtureConnector{})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkersWithRPCConfig(db, RPCConfig{primary: local.URL, reserve: "http://reserve.invalid/fixture"})
	if err != nil || w == nil || w.scanner == nil || !w.reserveInvalid {
		t.Fatal("optional reserve refusal must leave the primary running")
	}
	before := w.sourceStatus(t.Context())
	if before.FailoverState != "reserve_unavailable" || before.Ready || requests.Load() != 0 {
		t.Fatal("startup must still report the refused reserve before any RPC")
	}
	if _, err := w.scanner.Step(t.Context()); err == nil || requests.Load() != 1 {
		t.Fatal("one primary 429 must stop this pass without another RPC")
	}
	after := w.sourceStatus(t.Context())
	if after.ActiveSource != "primary" || after.FailoverState != "cooldown" || after.State != "unavailable" ||
		after.LastError != primaryHTTP429Diagnostic || after.Ready || after.Finalized != nil || after.Lag != nil || requests.Load() != 1 {
		t.Fatalf("current cooldown was not preserved without qualifying a source: %s/%s/%s",
			after.ActiveSource, after.FailoverState, after.State)
	}
}
