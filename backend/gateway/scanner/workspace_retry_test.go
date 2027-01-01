package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestWorkspaceSlowLogPage(t *testing.T) {
	for _, scope := range []TokenScope{USDTOnly, USDCOnly} {
		t.Run(fmt.Sprint(scope), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				src, err := NewHTTP("https://rpc.invalid", 100)
				if err != nil {
					t.Fatal(err)
				}
				src.workspace = true
				var calls int
				var filter string
				src.client.Transport = usdcSampleRT(func(req *http.Request) (*http.Response, error) {
					body, err := io.ReadAll(req.Body)
					if err != nil {
						t.Fatal(err)
					}
					calls++
					if filter != "" && string(body) != filter {
						t.Fatal("retry changed the contract or range")
					}
					filter = string(body)
					select {
					case <-time.After(4100 * time.Millisecond):
						return sampleReply(http.StatusOK), nil
					case <-req.Context().Done():
						return nil, req.Context().Err()
					}
				})
				for i, want := range []int{2, 1, 1, 2} {
					if i == 3 {
						time.Sleep(61 * time.Second)
					}
					filter = ""
					start := uint64(100 + 16*i)
					calls = 0
					logs, err := src.LogsForTokens(t.Context(), start, start+15, []string{USDC}, scope)
					if err != nil || logs == nil || len(logs) != 0 || calls != want {
						t.Fatalf("page %d: %d attempts, want %d, err=%v", i, calls, want, err)
					}
				}
			})
		})
	}
}

func TestWorkspaceLogBudgetAndQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src, err := NewHTTP("https://rpc.invalid", 100)
		if err != nil {
			t.Fatal(err)
		}
		src.workspace = true
		calls := 0
		src.client.Transport = usdcSampleRT(func(req *http.Request) (*http.Response, error) {
			calls++
			r := sampleReply(http.StatusOK)
			if calls == 1 {
				// The provider completes the error response at the probe deadline.
				<-req.Context().Done()
				r.Body = io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"block 16 is beyond the latest block 15 of this node, retry later"}}`))
			}
			return r, nil
		})
		start := time.Now()
		logs, err := src.Logs(t.Context(), 1, 16, []string{USDC})
		if err != nil || logs == nil || calls != 2 || time.Since(start) != 3600*time.Millisecond {
			t.Fatalf("lost log index backoff: err=%v attempts=%d time=%v", err, calls, time.Since(start))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		src, err := NewHTTP("https://rpc.invalid", 100)
		if err != nil {
			t.Fatal(err)
		}
		src.workspace = true
		calls := 0
		limited := false
		src.client.Transport = usdcSampleRT(func(req *http.Request) (*http.Response, error) {
			calls++
			if limited && calls == 2 {
				r := sampleReply(http.StatusTooManyRequests)
				r.Header.Set("Retry-After", "47")
				return r, nil
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		start := time.Now()
		logs, err := src.Logs(t.Context(), 1, 16, []string{USDC})
		if !errors.Is(err, ErrUnavailable) || logs != nil || calls > 3 ||
			time.Since(start) > 18*time.Second || src.slowLogsUntil.Load() != nil {
			t.Fatalf("unavailable logs: %v, attempts=%d, time=%v", err, calls, time.Since(start))
		}
		calls, limited = 0, true
		logs, err = src.Logs(t.Context(), 1, 16, []string{USDC})
		if delay, ok := providerRetryDelay(err, 1); !ok || delay != 47*time.Second ||
			logs != nil || calls != 2 || src.slowLogsUntil.Load() != nil {
			t.Fatalf("lost throttle: %v, attempts=%d, delay=%v", err, calls, delay)
		}
		calls, limited = 0, false
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		start = time.Now()
		logs, err = src.Logs(ctx, 1, 16, []string{USDC})
		if !errors.Is(err, context.DeadlineExceeded) || logs != nil || calls != 2 || time.Since(start) != 4*time.Second {
			t.Fatalf("parent deadline lost: %v, attempts=%d, time=%v", err, calls, time.Since(start))
		}
	})
}

func TestWorkspaceLogIndexRetry(t *testing.T) {
	const behind = "block 141617930 is beyond the latest block 141617928 of this node, retry later"
	for _, tc := range []struct {
		name, message, hint         string
		legacy, stall, cancel, down bool
		mixed, exhausted            bool
		calls                       int32
	}{
		{name: "lagging index catches up", message: behind, calls: 2},
		{name: "stalled request times out", stall: true, calls: 2},
		{name: "lag does not advance to an empty range", message: behind, down: true, exhausted: true, calls: 3},
		{name: "mixed transport status and index lag", message: behind, down: true, mixed: true, calls: 3},
		{name: "delay takes priority", message: behind, hint: "7", down: true, calls: 1},
		{name: "invalid delay permits recovery", message: behind, hint: "later", calls: 2},
		{name: "other server error", message: "block unavailable", down: true, calls: 1},
		{name: "non-numeric lag message", message: "block x is beyond the latest block 1 of this node, retry later", down: true, calls: 1},
		{name: "other client", message: behind, legacy: true, down: true, calls: 1},
		{name: "caller cancellation", cancel: true, down: true, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
			defer stop()
			var original atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				n := calls.Add(1)
				if err != nil || !strings.Contains(string(body), `"method":"eth_getLogs"`) {
					t.Error("invalid log request")
				}
				if n == 1 {
					original.Store(string(body))
				} else if original.Load() != string(body) {
					t.Error("retry changed the log filter")
				}
				if tc.cancel {
					stop()
					return
				}
				if n == 1 && tc.stall {
					select {
					case <-r.Context().Done():
					case <-ctx.Done():
					}
					return
				}
				if n == 1 && tc.mixed {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				if n == 1 || tc.down {
					if tc.hint != "" {
						w.Header().Set("Retry-After", tc.hint)
					}
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":%q}}`, tc.message)
					return
				}
				fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":[]}`)
			}))
			defer srv.Close()
			rpc, err := NewHTTP(srv.URL, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer rpc.Close()
			rpc.workspace = !tc.legacy
			logs, err := rpc.Logs(ctx, 141617923, 141617930, []string{USDC})
			if calls.Load() != tc.calls || (err != nil) != tc.down || (logs == nil) != tc.down {
				t.Fatalf("calls=%d logs=%v err=%v", calls.Load(), logs, err)
			}
			if errors.Is(err, errLogIndexRetriesExhausted) != tc.exhausted {
				t.Fatalf("index retry classification: %v", err)
			}
			if tc.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", err)
			}
			if delay, limited := providerRetryDelay(err, 1); (tc.hint == "7") != limited || limited && delay != 7*time.Second {
				t.Fatalf("delay %s limited=%t", delay, limited)
			}
		})
	}
}

func TestWorkspaceTokenRPCTransientRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		workspace bool
		hint      string
		recover   bool
		cooldown  time.Duration
		wires     int32
	}{
		{name: "workspace recovers", status: 503, workspace: true, recover: true, wires: 2},
		{name: "workspace exhausts transient retries", status: 503, workspace: true, wires: 3},
		{name: "explicit provider retry window", status: 503, workspace: true, hint: "7", cooldown: 7 * time.Second, wires: 1},
		{name: "legacy 503 cooldown", status: 503, cooldown: 40 * time.Second, wires: 1},
		{name: "request timeout with delay", status: 408, workspace: true, hint: "7", cooldown: 7 * time.Second, wires: 1},
		{name: "bad gateway with delay", status: 502, workspace: true, hint: "7", cooldown: 7 * time.Second, wires: 1},
		{name: "gateway timeout with delay", status: 504, workspace: true, hint: "7", cooldown: 7 * time.Second, wires: 1},
		{name: "gateway timeout without delay", status: 504, workspace: true, recover: true, wires: 2},
		{name: "invalid gateway hint", status: 502, workspace: true, hint: "later", recover: true, wires: 2},
		{name: "legacy gateway recovery", status: 504, hint: "7", recover: true, wires: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				var req struct {
					Method string
					Params []any
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Method != "eth_chainId" || len(req.Params) != 0 {
					t.Error("retry changed the RPC call")
				}
				if n == 1 || !tc.recover {
					if tc.hint != "" {
						w.Header().Set("Retry-After", tc.hint)
					}
					w.WriteHeader(tc.status)
					return
				}
				fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":"0x38"}`)
			}))
			defer srv.Close()
			rpc, err := NewHTTP(srv.URL, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer rpc.Close()
			rpc.workspace = tc.workspace
			var chain string
			err = rpc.call(t.Context(), "eth_chainId", []any{}, &chain)
			delay, cooling := providerRetryDelay(err, 1)
			if calls.Load() != tc.wires || cooling != (tc.cooldown != 0) || delay != tc.cooldown ||
				tc.recover != (err == nil) || tc.recover && chain != "0x38" {
				t.Fatalf("chain=%q err=%v delay=%s cooldown=%t requests=%d", chain, err, delay, cooling, calls.Load())
			}
		})
	}
}
