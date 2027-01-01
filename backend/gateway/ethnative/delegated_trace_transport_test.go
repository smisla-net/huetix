package ethnative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

func TestDelegatedDiffTransportFinalizedReceiptBinding(t *testing.T) {
	const recipient = "0x8894e0a0c962cb723c1976a4421c95949be2d4e3"
	const sender = "0x16b9a82891338f9ba80e2d6970fdda79d1eb0dae"
	const other = "0xa180fe01b906a1be37be6c534a3300785b20d947"
	now := time.Now().Unix()
	tx := "0x" + strings.Repeat("a", 64)
	final := ethsource.Header{Height: 100, Time: now, Hash: "0x" + strings.Repeat("b", 64)}
	e := Event{TxHash: tx, BlockHash: final.Hash, From: sender, To: recipient, Raw: "1500", Height: 100, Time: now, TxIndex: 3, Type: 2, GasLimit: 24000, GasUsed: 23000}
	heads := "eth_getBlockByNumber"
	receipt := "eth_getTransactionReceipt"
	trace := "debug_traceTransaction"
	for _, tc := range []struct {
		name  string
		calls []string
		want  error
	}{
		{"valid", []string{heads, receipt, trace, heads}, nil},
		{"exact receiving net credit", []string{heads, receipt, trace, heads}, nil},
		{"funds forwarded", []string{heads, receipt, trace, heads}, nil},
		{"fee recipient", []string{heads}, ErrDelegatedFeeRecipient},
		{"reverted", []string{heads, receipt, heads}, ErrDelegatedReceiptReverted},
		{"reverted with logs", []string{heads, receipt}, ethsource.ErrEvidence},
		{"reverted wrong anchor after receipt", []string{heads, receipt, heads}, ethsource.ErrEvidence},
		{"unknown receipt status", []string{heads, receipt}, ethsource.ErrEvidence},
		{"wrong receipt source", []string{heads, receipt}, ethsource.ErrEvidence},
		{"canonical change", []string{heads, receipt, trace, heads}, ethsource.ErrEvidence},
		{"trace denied", []string{heads, receipt, trace}, ethsource.ErrUnavailable},
		{"trace duplicate role", []string{heads, receipt, trace}, ethsource.ErrEvidence},
		{"trace size limit", []string{heads, receipt, trace}, ethsource.ErrRangeLimit},
		{"invalid gas", nil, ethsource.ErrInvalid},
		{"bad wei", nil, ethsource.ErrInvalid},
		{"unfinalized event", nil, ethsource.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			var headerCount int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req call
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.ID != 1 || req.Version != "2.0" {
					t.Error("invalid request shape")
					w.WriteHeader(400)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, req.Method)
				var result any
				switch req.Method {
				case heads:
					headerCount++
					bh, fee := final.Hash, other
					if tc.name == "fee recipient" {
						fee = recipient
					}
					if (tc.name == "canonical change" || tc.name == "reverted wrong anchor after receipt") && headerCount == 2 {
						bh = "0x" + strings.Repeat("c", 64)
					}
					if !reflect.DeepEqual(req.Params, []any{"0x64", false}) {
						t.Errorf("wrong numbered proof: %v", req.Params)
					}
					result = map[string]any{"number": "0x64", "hash": bh, "timestamp": numeric(now), "miner": fee}
				case receipt:
					status, from := "0x1", sender
					if strings.HasPrefix(tc.name, "reverted") {
						status = "0x0"
					}
					if tc.name == "unknown receipt status" {
						status = "0x2"
					}
					if tc.name == "wrong receipt source" {
						from = other
					}
					if !reflect.DeepEqual(req.Params, []any{tx}) {
						t.Error("wrong receipt hash")
					}
					result = map[string]any{"transactionHash": tx, "blockHash": final.Hash, "blockNumber": "0x64", "transactionIndex": "0x3", "to": recipient, "from": from, "status": status, "gasUsed": numeric(23000), "logs": []any{}}
					if tc.name == "reverted with logs" {
						result.(map[string]any)["logs"] = []any{map[string]any{"data": "0x"}}
					}
				case trace:
					want := []any{tx, map[string]any{"tracer": "prestateTracer", "timeout": "5s", "tracerConfig": map[string]any{"diffMode": true, "disableStorage": true}}}
					if !reflect.DeepEqual(req.Params, want) {
						t.Error("trace is not a bounded diff for the one verified tx")
					}
					switch tc.name {
					case "trace denied":
						w.WriteHeader(401)
						return
					case "trace duplicate role":
						fmt.Fprint(w, `{"id":1,"jsonrpc":"2.0","result":{"pre":{},"pre":{},"post":{}}}`)
						return
					case "trace size limit":
						fmt.Fprint(w, strings.Repeat(" ", maxDelegatedTraceBody+1))
						return
					}
					result = map[string]any{"pre": map[string]any{}, "post": map[string]any{}}
					if tc.name == "exact receiving net credit" || tc.name == "funds forwarded" {
						after := "0x7d0" // 2000 - 500 = 1500 wei.
						if tc.name == "funds forwarded" {
							after = "0x7cf"
						}
						result = map[string]any{
							"pre":  map[string]any{recipient: map[string]any{"balance": "0x1f4", "code": "0xef0100" + other[2:]}},
							"post": map[string]any{recipient: map[string]any{"balance": after}},
						}
					}
				default:
					t.Error("unexpected RPC method")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "jsonrpc": "2.0", "result": result})
			}))
			defer srv.Close()
			c, err := New(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.pin.Store(&proof{final, time.Now()})
			ev := e
			switch tc.name {
			case "invalid gas":
				ev.GasLimit = maxDelegatedDirectGas + 1
			case "bad wei":
				ev.Raw = "01500"
			case "unfinalized event":
				ev.Height = final.Height + 1
			}
			if tc.name == "exact receiving net credit" || tc.name == "funds forwarded" {
				proof, err := c.ProveDelegatedTransfer(context.Background(), final, ev, "0xef0100"+other[2:])
				if err != nil || (proof != nil) != (tc.name == "exact receiving net credit") {
					t.Fatalf("unexpected composed evidence: proof=%v err=%v", proof, err)
				}
				if proof != nil && *proof != (DelegatedNetCredit{PreWei: "500", PostWei: "2000", GasUsed: 23000}) {
					t.Fatalf("wrong immutable net proof: %+v", proof)
				}
			} else {
				raw, err := c.delegatedStateDiff(context.Background(), final, ev)
				if !errors.Is(err, tc.want) || ((len(raw.raw) > 0) != (tc.want == nil)) {
					t.Fatalf("expected %v, got %v with result=%t", tc.want, err, len(raw.raw) > 0)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(seen, tc.calls) {
				t.Fatalf("RPC sequence %v; expected %v", seen, tc.calls)
			}
		})
	}
}

// This is the same read-only Header source used by stock reader fixtures. The
// current tip is pinned independently; the stored observation is much older.
func TestDelegatedProofDoesNotAgeOutStoredFinalizedAnchor(t *testing.T) {
	old := header(2)
	c, err := New("https://fixture.invalid")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.source = headsReader{old}
	live := ethsource.Header{Height: 999, Hash: word(999), Time: time.Now().Unix()}
	c.pin.Store(&proof{live, time.Now()})
	if err := c.checkDelegatedFinality(context.Background(), old); err != nil {
		t.Fatalf("durable old finalized observation unresolved on fresh source: %v", err)
	}
	inconsistent := old
	inconsistent.Hash = word(3)
	if err := c.checkDelegatedFinality(context.Background(), inconsistent); !errors.Is(err, ethsource.ErrEvidence) {
		t.Fatalf("old noncanonical anchor accepted: %v", err)
	}
	live.Time = time.Now().Unix() - 1801
	c.pin.Store(&proof{live, time.Now()})
	if err := c.checkDelegatedFinality(context.Background(), old); !errors.Is(err, ethsource.ErrEvidence) {
		t.Fatalf("stale current source accepted: %v", err)
	}
}
