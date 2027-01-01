package bnbsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkspaceBNBTransientReadAndQuota(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		hint     string
		failure  string
		persist  bool
		cancel   bool
		want     error
		cooldown time.Duration
		wires    int32
	}{
		{name: "brief 503", status: 503, wires: 2},
		{name: "repeat exhausted", status: 502, persist: true, want: ErrUnavailable, wires: 2},
		{name: "caller cancelled", status: 503, cancel: true, want: ErrUnavailable, wires: 1},
		{name: "http cooldown", status: 429, hint: "7", want: ErrRateLimited, cooldown: 7 * time.Second, wires: 1},
		{name: "503 retry window", status: 503, hint: "8", want: ErrProviderBackoff, cooldown: 8 * time.Second, wires: 1},
		{name: "rpc quota", status: 200, failure: `"error":{"code":-32029,"message":"PRIVATE quota"}`, want: ErrRPCQuota, cooldown: 40 * time.Second, wires: 1},
		{name: "unsupported request", status: 200, failure: `"error":{"code":-32602,"message":"PRIVATE invalid params"}`, want: ErrUnavailable, wires: 1},
		{name: "missing result", status: 200, failure: `"result":null`, want: ErrUnavailable, wires: 1},
		{name: "mismatched id", status: 200, failure: `"result":"0x38"`, want: ErrEvidence, wires: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				var call struct {
					ID     uint64
					Method string
					Params []json.RawMessage
				}
				// A read refused during cooldown reserves an ID before checking
				// admission, but must never reach the provider.
				wantID := uint64(n)
				if tc.cooldown > 0 && n == 2 {
					wantID++
				}
				if json.NewDecoder(r.Body).Decode(&call) != nil || call.ID != wantID ||
					call.Method != "eth_getBlockTransactionCountByHash" || len(call.Params) != 1 ||
					string(call.Params[0]) != fmt.Sprintf("%q", digest(101)) {
					t.Error("retry changed RPC identity or parameters")
				}
				w.Header().Set("Content-Type", "application/json")
				if n == 1 || tc.persist {
					if tc.hint != "" {
						w.Header().Set("Retry-After", tc.hint)
					}
					w.WriteHeader(tc.status)
					if tc.cancel {
						cancel()
					}
					if tc.failure != "" {
						id := call.ID
						if tc.name == "mismatched id" {
							id++
						}
						fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,%s}`, id, tc.failure)
					} else {
						_, _ = io.WriteString(w, "PRIVATE provider")
					}
					return
				}
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":"0x3"}`, call.ID)
			}))
			defer srv.Close()

			now := cooldownEpoch
			rpc := newHTTPRPC(srv.URL, srv.Client().Transport)
			rpc.workspace = true
			rpc.now = func() time.Time { return now }
			c := NewVerifier(rpc)
			read := func(ctx context.Context) (json.RawMessage, error) {
				return c.call(ctx, "eth_getBlockTransactionCountByHash", digest(101))
			}
			got, err := read(ctx)
			if calls.Load() != tc.wires || !errors.Is(err, tc.want) ||
				(err != nil && strings.Contains(err.Error(), "PRIVATE")) ||
				(tc.want == nil && string(got) != `"0x3"`) {
				t.Fatalf("read=%s err=%v requests=%d", got, err, calls.Load())
			}
			if tc.cooldown == 0 {
				return
			}
			now = now.Add(tc.cooldown - time.Nanosecond)
			if _, err := read(ctx); !errors.Is(err, ErrRateCooldown) || calls.Load() != 1 {
				t.Fatalf("cooldown allowed another request: %v requests=%d", err, calls.Load())
			}
			now = now.Add(time.Nanosecond)
			if got, err := read(ctx); err != nil || string(got) != `"0x3"` || calls.Load() != 2 {
				t.Fatalf("recovery read=%s err=%v requests=%d", got, err, calls.Load())
			}
		})
	}
}

func TestWorkspaceBNBRetryRechecksAdmission(t *testing.T) {
	for _, throttle := range []bool{false, true} {
		t.Run(fmt.Sprint(throttle), func(t *testing.T) {
			var calls int
			var rpc *httpRPC
			rpc = newHTTPRPC("https://fixture.invalid/", cooldownTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					if throttle {
						// Simulate another read crossing the shared gate
						// during the original request.
						rpc.rateGate.extend(cooldownEpoch, time.Minute)
					}
					return nil, io.EOF
				}
				return fakeCooldownReply(r, http.StatusOK)
			}))
			rpc.workspace = true
			rpc.now = func() time.Time { return cooldownEpoch }
			got, err := NewVerifier(rpc).call(t.Context(), "eth_chainId")
			if throttle {
				if !errors.Is(err, ErrRateCooldown) || calls != 1 {
					t.Fatalf("retry bypassed cooldown: %v requests=%d", err, calls)
				}
			} else if err != nil || calls != 2 || string(got) != `"0x38"` {
				t.Fatalf("transport did not recover: result=%s err=%v requests=%d", got, err, calls)
			}
		})
	}
}

func TestWorkspaceBNBInterruptedBodyRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workspace bool
		preview   bool
		excess    int
		want      error
		wires     int32
	}{
		{name: "declared body interrupted", workspace: true, excess: 20, wires: 2},
		{name: "preview samples once", workspace: true, preview: true, excess: 20, want: ErrUnavailable, wires: 1},
		{name: "standalone does not retry", excess: 20, want: ErrUnavailable, wires: 1},
		{name: "complete malformed envelope", workspace: true, want: ErrEvidence, wires: 1},
		{name: "declared body over cap", workspace: true, excess: 8 << 10, want: ErrLimit, wires: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			const incomplete = `{"jsonrpc":"2.0","id":1,"result":`
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					w.Header().Set("Content-Length", strconv.Itoa(len(incomplete)+tc.excess))
					_, _ = io.WriteString(w, incomplete)
					return
				}
				// A retry cannot reuse the JSON-RPC ID from the discarded response.
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":"0x38"}`)
			}))
			defer srv.Close()
			rpc := newHTTPRPC(srv.URL, srv.Client().Transport)
			rpc.workspace = tc.workspace
			var sample *sampleRPC
			var upstream RPC = rpc
			if tc.preview {
				sample = &sampleRPC{rpc: rpc}
				upstream = sample
			}
			got, err := NewVerifier(upstream).call(t.Context(), "eth_chainId")
			if calls.Load() != tc.wires || !errors.Is(err, tc.want) || tc.want == nil && string(got) != `"0x38"` {
				t.Fatalf("result=%s err=%v requests=%d", got, err, calls.Load())
			}
			if sample != nil && (sample.calls != 1 || sample.bytes != len(incomplete)) {
				t.Fatalf("preview accounting calls=%d bytes=%d", sample.calls, sample.bytes)
			}
		})
	}
}
