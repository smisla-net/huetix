package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const otherToken = "0xbb4cdb9cbd36b01bd1cbaebf2de08d9173bc095c" // WBNB is not native or an allowed stablecoin.

type scopedMem struct {
	*mem
	scope                    TokenScope
	snapshots, registrations int
}

func (m *scopedMem) SupportsTokenScope(s TokenScope) bool { return s == m.scope }
func (m *scopedMem) Snapshot(ctx context.Context) ([]Cursor, error) {
	m.snapshots++
	return m.mem.Snapshot(ctx)
}
func (m *scopedMem) RegisterNew(context.Context, Header) error { m.registrations++; return nil }

type admissionScopedMem struct {
	*scopedMem
	commits int
}

func (m *admissionScopedMem) CommitTokenAdmissionRange(ctx context.Context, cs []Cursor, h Header, events []Event) error {
	m.commits++
	return m.scopedMem.CommitRange(ctx, cs, h, events)
}

type scopedFake struct {
	*fake
	rows   []Log
	scopes []TokenScope
}

func (f *scopedFake) LogsForTokens(_ context.Context, _, _ uint64, _ []string, scope TokenScope) ([]Log, error) {
	f.scopes = append(f.scopes, scope)
	return f.rows, nil
}

func scopedFixture(scope TokenScope) (*scopedFake, *scopedMem, *Scanner) {
	usdt, usdc, unrelated := logAt(11, 9, a), logAt(11, 10, a), logAt(11, 8, a)
	usdc.Address = USDC
	// >2^64 ensures USDC remains uint256, not a float or uint64.
	usdc.Data = "0x0000000000000000000000000000000000000000000000010000000000000001"
	unrelated.Address = otherToken
	f := &scopedFake{fake: &fake{end: 11, table: []Log{usdt}, receipt: Receipt{Tx: txh, BlockHash: hd(11).Hash, Number: "0xb", TxIndex: "0x2", Status: "0x1", Logs: []Log{unrelated, usdt, usdc}}}}
	switch scope {
	case USDCOnly:
		f.rows = []Log{usdc, usdc}
	case USDTAndUSDC:
		f.rows = []Log{usdc, usdt, usdc}
	}
	m := &scopedMem{mem: &mem{cur: []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}}, scope: scope}
	return f, m, &Scanner{Source: f, Store: m, MaxBlocks: 32, GroupSize: 16, TokenScope: scope}
}
func TestScopedTokensPreserveActualContractsAndOriginalReceiptOrdinals(t *testing.T) {
	for _, tc := range []struct {
		scope     TokenScope
		contracts []string
		first     uint64
	}{
		{USDTOnly, []string{USDT}, 1},
		{USDCOnly, []string{USDC}, 2},
		{USDTAndUSDC, []string{USDT, USDC}, 1},
	} {
		f, m, s := scopedFixture(tc.scope)
		ok, e := s.Step(t.Context())
		if e != nil || !ok || m.commits != 1 || m.cur[0].Height != 11 || len(m.evs) != len(tc.contracts) {
			t.Fatalf("scope=%v ok=%v err=%v commits=%d events=%d", tc.scope, ok, e, m.commits, len(m.evs))
		}
		for i, ev := range m.evs {
			wantOrdinal := tc.first + uint64(i)
			if ev.Contract != tc.contracts[i] || ev.TxHash != txh || ev.ChainID != 56 || ev.Recipient != a || ev.Ordinal != wantOrdinal || ev.GlobalIndex != 8+wantOrdinal {
				t.Fatalf("bad stable event identity: %+v", ev)
			}
			if ev.Contract == USDC && ev.RawAmount != "18446744073709551617" {
				t.Fatal("token amount lost integer precision")
			}
		}
		if tc.scope == USDTOnly && (f.queries != 1 || len(f.scopes) != 0) ||
			tc.scope != USDTOnly && (f.queries != 0 || !slices.Equal(f.scopes, []TokenScope{tc.scope})) {
			t.Fatal("unapproved scope route selected", f.queries, f.scopes)
		}
	}
}
func TestScopedTokensRejectConflictingReceiptWithoutAdvance(t *testing.T) {
	for _, mode := range []string{"contract", "same slot other contract", "fake", "receipt fake", "duplicate receipt slot", "omitted scoped receipt log"} {
		t.Run(mode, func(t *testing.T) {
			f, m, s := scopedFixture(USDTAndUSDC)
			switch mode {
			case "contract":
				f.receipt.Logs[2].Address = USDT
			case "same slot other contract":
				f.rows[2].Address = USDT
			case "fake":
				f.rows[0].Address = otherToken
			case "receipt fake":
				f.receipt.Logs[2].Address = otherToken
			case "duplicate receipt slot":
				f.receipt.Logs = append(f.receipt.Logs, f.receipt.Logs[2])
			case "omitted scoped receipt log":
				f.rows = f.rows[1:2]
			}
			ok, e := s.Step(t.Context())
			if ok || !errors.Is(e, ErrInvalid) || m.commits != 0 || m.cur[0].Height != 10 || len(m.evs) != 0 {
				t.Fatal(ok, e, m)
			}
		})
	}
}
func TestScopeCapabilityGuardsStockAndCandidateBeforeRegistration(t *testing.T) {
	for _, mode := range []string{"source", "store", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			f, m, s := scopedFixture(USDCOnly)
			var source Source = f
			var store workerScanStore = m
			switch mode {
			case "source":
				source = f.fake
			case "store":
				m.scope = USDTOnly
			case "unknown":
				s.TokenScope = TokenScope(99)
			}
			ok, e := runPinnedRange(t.Context(), s, source, hd(11), store, PinnedPass{})
			if ok || !errors.Is(e, ErrCursor) || m.snapshots != 0 || m.registrations != 0 || m.commits != 0 || f.queries != 0 || len(f.scopes) != 0 {
				t.Fatal(ok, e, m, f)
			}
		})
	}
	f, m, s := scopedFixture(USDCOnly)
	p := PinnedPass{NewAdmission: true, admissionAnchors: m.cur}
	ok, e := runPinnedRange(t.Context(), s, f, hd(11), m, p)
	if ok || !errors.Is(e, ErrCursor) || m.snapshots != 0 || m.registrations != 0 || m.commits != 0 {
		t.Fatal("candidate bypassed missing safe commit", ok, e, m)
	}
	safe := &admissionScopedMem{scopedMem: m}
	ok, e = runPinnedRange(t.Context(), s, f, hd(11), safe, p)
	if e != nil || !ok || safe.commits != 1 || m.commits != 1 || m.registrations != 1 || len(m.evs) != 1 || m.evs[0].Contract != USDC {
		t.Fatal("qualified proof was not pinned through the scope-bound safe commit", ok, e, safe, m)
	}
}
func TestScopedRPCDoesNotReturnPartialCoverage(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		scope     TokenScope
		want      error
		addresses []string
		wantRows  int
	}{
		{"single", USDCOnly, nil, []string{USDC}, 1},
		{"both", USDTAndUSDC, nil, []string{USDT, USDC}, 2},
		{"rate", USDTAndUSDC, ErrUnavailable, []string{USDT, USDC}, 0},
		{"missing", USDTAndUSDC, ErrUnavailable, []string{USDT, USDC}, 0},
		{"foreign", USDTAndUSDC, ErrInvalid, []string{USDT, USDC}, 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string
					Params []struct {
						Address   string
						FromBlock string
						ToBlock   string
						Topics    []json.RawMessage
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "eth_getLogs" || len(req.Params) != 1 {
					t.Error("unexpected RPC route")
					w.WriteHeader(400)
					return
				}
				q := req.Params[0]
				if q.FromBlock != "0xb" || q.ToBlock != "0xb" || len(q.Topics) != 3 || string(q.Topics[0]) != "\x22"+Transfer+"\x22" ||
					string(q.Topics[1]) != "null" || string(q.Topics[2]) != "[\x220x"+strings.Repeat("0", 24)+a[2:]+"\x22]" {
					t.Error("scope changed recipient/range/transfer filter")
				}
				mu.Lock()
				seen = append(seen, q.Address)
				mu.Unlock()
				l := logAt(11, 9, a)
				l.Address = q.Address
				if q.Address == USDC {
					switch tc.mode {
					case "rate":
						w.Header().Set("Retry-After", "2")
						w.WriteHeader(429)
						return
					case "missing":
						json.NewEncoder(w).Encode(map[string]any{"id": 1, "jsonrpc": "2.0", "error": map[string]any{"code": -32601, "message": "route missing"}})
						return
					case "foreign":
						l.Address = USDT
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"id": 1, "jsonrpc": "2.0", "result": []Log{l}})
			}))
			defer srv.Close()
			h, e := NewHTTP(srv.URL, 512)
			if e != nil {
				t.Fatal(e)
			}
			defer h.Close()
			rows, e := h.LogsForTokens(t.Context(), 11, 11, []string{a}, tc.scope)
			if !errors.Is(e, tc.want) || len(rows) != tc.wantRows || tc.want != nil && rows != nil {
				t.Fatal("partial disclosure", rows, e)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(seen, tc.addresses) {
				t.Fatal(seen, tc.addresses)
			}
			if tc.mode == "rate" {
				var limit *rpcCooldownError
				if !errors.As(e, &limit) || !limit.explicit || limit.after != 2*time.Second {
					t.Fatal("lost typed Retry-After", e)
				}
			}
		})
	}
}
