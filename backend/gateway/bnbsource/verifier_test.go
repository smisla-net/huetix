package bnbsource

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
	"sync/atomic"
	"testing"
)

var (
	watchedA     = "0x" + strings.Repeat("1", 40)
	watchedB     = "0x" + strings.Repeat("2", 40)
	knownProgram = "0x" + strings.Repeat("3", 40)
	ordinaryFrom = "0x" + strings.Repeat("a", 40)
	neighbor     = "0x" + strings.Repeat("b", 40)
	anchor100    = Anchor{Height: 100, Hash: digest(100)}
	header101    = Header{Height: 101, Timestamp: 1770000000, Hash: digest(101), ParentHash: digest(100)}
	header102    = Header{Height: 102, Timestamp: 1770000001, Hash: digest(102), ParentHash: digest(101)}
)

func digest(n uint64) string { return fmt.Sprintf("0x%064x", n) }

func asJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

type fixtureRPC struct {
	t       *testing.T
	replies map[string]json.RawMessage
	mu      sync.Mutex
	calls   []string
}

func key(method string, args ...any) string {
	if args == nil {
		args = []any{}
	}
	return method + ":" + string(asJSON(args))
}

func (f *fixtureRPC) Call(_ context.Context, method string, params []any) (json.RawMessage, error) {
	k := key(method, params...)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, k)
	if response, ok := f.replies[k]; ok {
		return response, nil
	}
	f.t.Errorf("unexpected source request %s", k)
	return nil, ErrUnavailable
}

func (f *fixtureRPC) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fixtureRPC) set(value any, method string, args ...any) {
	f.replies[key(method, args...)] = asJSON(value)
}

func headerMap(h Header, txs any) map[string]any {
	return map[string]any{"number": numberedTag(h.Height), "timestamp": numberedTag(h.Timestamp),
		"hash": h.Hash, "parentHash": h.ParentHash, "transactions": txs}
}

func newFixture(t *testing.T, head Header, rows ...map[string]any) *fixtureRPC {
	t.Helper()
	f := &fixtureRPC{t: t, replies: make(map[string]json.RawMessage)}
	f.set("0x38", "eth_chainId")
	f.set(headerMap(head, []string{}), "eth_getBlockByNumber", "finalized", false)
	f.set(headerMap(head, []string{}), "eth_getBlockByNumber", numberedTag(head.Height), false)
	if rows == nil {
		rows = []map[string]any{}
	}
	f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
	f.set(numberedTag(uint64(len(rows))), "eth_getBlockTransactionCountByHash", header101.Hash)
	return f
}

func transaction(index uint64, from string, to any, value, input string) map[string]any {
	return map[string]any{"hash": digest(300 + index), "blockHash": header101.Hash, "blockNumber": "0x65",
		"transactionIndex": numberedTag(index), "from": from, "to": to, "value": value, "input": input, "chainId": "0x38"}
}

func receipt(row map[string]any, status, gas string) map[string]any {
	return map[string]any{"transactionHash": row["hash"], "blockHash": row["blockHash"], "blockNumber": row["blockNumber"],
		"transactionIndex": row["transactionIndex"], "from": row["from"], "to": row["to"],
		"status": status, "gasUsed": gas, "logs": []any{}, "contractAddress": nil}
}

func (f *fixtureRPC) setReceipt(row map[string]any, status, gas string) {
	f.set(receipt(row, status, gas), "eth_getTransactionReceipt", row["hash"])
}

func (f *fixtureRPC) setCode(address, hash, code string) {
	f.set(code, "eth_getCode", address, map[string]any{"blockHash": hash, "requireCanonical": true})
}

func (f *fixtureRPC) eoa(address string) {
	f.setCode(address, header101.ParentHash, "0x")
	f.setCode(address, header101.Hash, "0x")
}

func verifyOne(t *testing.T, c *Client, watched ...string) (CoveredBlock, error) {
	t.Helper()
	b, err := c.Bound(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c.ReadBlock(context.Background(), b, anchor100, watched)
}

func expectNoBlock(t *testing.T, b CoveredBlock, got, want error) {
	t.Helper()
	if !errors.Is(got, want) || !reflect.DeepEqual(b, CoveredBlock{}) {
		t.Fatalf("returned coverage on error: result=%+v err=%v want=%v", b, got, want)
	}
}

func (f *fixtureRPC) tlsServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			JSONRPC string
			ID      uint64
			Method  string
			Params  []any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JSONRPC != "2.0" || req.ID == 0 ||
			r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected fixture request %s: %+v %v", r.Method, req, err)
			w.WriteHeader(400)
			return
		}
		response, err := f.Call(r.Context(), req.Method, req.Params)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			_, _ = w.Write([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32601,"message":"fixture method not found"}}`, req.ID)))
			return
		}
		_, _ = w.Write([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, req.ID, response)))
	}))
}

func TestOrdinaryFinalizedNativeBNBTransportAndExactAmount(t *testing.T) {
	a := transaction(0, ordinaryFrom, strings.ToUpper(watchedA[2:]), "0x10000000000000001", "0x")
	a["to"] = "0x" + a["to"].(string)
	unrelated := transaction(1, ordinaryFrom, neighbor, "0x11", "0x")
	self := transaction(2, watchedA, watchedA, "0x20", "0x")
	// WBNB/other contract calls and internal transfers are not native rail events.
	tokenCall := transaction(3, ordinaryFrom, watchedB, "0x21", "0xa9059cbb")
	zero := transaction(4, ordinaryFrom, watchedB, "0x0", "0x")
	create := transaction(5, ordinaryFrom, nil, "0x31", "0x")
	reverted := transaction(6, ordinaryFrom, watchedA, "0x41", "0x")
	contract := transaction(7, ordinaryFrom, knownProgram, "0x42", "0x")
	b := transaction(8, ordinaryFrom, watchedB, "0xffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "0x")
	a2 := transaction(9, ordinaryFrom, watchedA, "0x43", "0x")
	extraGas := transaction(10, ordinaryFrom, watchedA, "0x44", "0x")
	f := newFixture(t, header102, a, unrelated, self, tokenCall, zero, create, reverted, contract, b, a2, extraGas)
	for _, row := range []map[string]any{a, b, a2, contract} {
		f.setReceipt(row, "0x1", "0x5208")
	}
	f.setReceipt(reverted, "0x0", "0x5208")
	f.setReceipt(extraGas, "0x1", "0x5209")
	f.eoa(watchedA)
	f.eoa(watchedB)
	f.setCode(knownProgram, header101.ParentHash, "0x")
	f.setCode(knownProgram, header101.Hash, "0x00")

	server := f.tlsServer(t)
	defer server.Close()
	c := NewVerifier(newHTTPRPC(server.URL, server.Client().Transport))
	got, err := verifyOne(t, c, watchedA, watchedB, knownProgram)
	if err != nil || got.Header != header101 || got.Transactions != 11 || len(got.Events) != 3 {
		t.Fatalf("unexpected coverage: %+v %v", got, err)
	}
	e := got.Events[0]
	if e.ID() != (EventID{ChainID: 56, Method: "bsc.bnb", TxHash: digest(300)}) ||
		e.Recipient != watchedA || e.Sender != ordinaryFrom || e.TxIndex != 0 ||
		e.Height != 101 || e.Timestamp != header101.Timestamp || e.BlockHash != header101.Hash ||
		e.RawAmount != "18446744073709551617" {
		t.Fatalf("unexpected exact A event: %+v", e)
	}
	if e := got.Events[1]; e.Recipient != watchedB || e.TxIndex != 8 ||
		e.RawAmount != "115792089237316195423570985008687907853269984665640564039457584007913129639935" {
		t.Fatalf("unexpected B uint256 event: %+v", e)
	}
	if e := got.Events[2]; e.Recipient != watchedA || e.TxIndex != 9 || e.RawAmount != "67" {
		t.Fatalf("unexpected second A event: %+v", e)
	}
	receiptCalls, codeCalls := 0, 0
	for _, call := range f.recorded() {
		switch {
		case strings.HasPrefix(call, "eth_getTransactionReceipt:"):
			receiptCalls++
		case strings.HasPrefix(call, "eth_getCode:"):
			codeCalls++
		}
	}
	if receiptCalls != 6 || codeCalls != 6 {
		t.Fatalf("unnecessary requests: receipts=%d code=%d", receiptCalls, codeCalls)
	}
}

func TestFinalizedBoundaryAndAuthenticEmptyBlock(t *testing.T) {
	f := newFixture(t, header101)
	c := NewVerifier(f)
	bound, err := c.Bound(context.Background())
	if err != nil || bound.Head() != header101 {
		t.Fatalf("boundary: %+v %v", bound.Head(), err)
	}
	before := len(f.recorded())
	for _, other := range []*Client{c, NewVerifier(f)} {
		got, err := other.ReadBlock(context.Background(), bound, header101.Anchor(), []string{watchedA})
		expectNoBlock(t, got, err, ErrOutsideBoundary)
	}
	got, err := NewVerifier(f).ReadBlock(context.Background(), bound, anchor100, []string{watchedA})
	expectNoBlock(t, got, err, ErrOutsideBoundary)
	got, err = c.ReadBlock(context.Background(), Boundary{}, anchor100, []string{watchedA})
	expectNoBlock(t, got, err, ErrOutsideBoundary)
	if len(f.recorded()) != before {
		t.Fatal("unauthenticated or future boundary touched source")
	}
	got, err = c.ReadBlock(context.Background(), bound, anchor100, []string{watchedA})
	if err != nil || got.Header != header101 || got.Transactions != 0 || len(got.Events) != 0 ||
		len(f.recorded()) != before+2 {
		t.Fatalf("genuine empty block: %+v %v calls=%+v", got, err, f.recorded())
	}

	for _, tc := range []struct {
		name   string
		change func(*fixtureRPC)
	}{
		{"wrong-network", func(f *fixtureRPC) { f.set("0x1", "eth_chainId") }},
		{"noncanonical-network", func(f *fixtureRPC) { f.set("0x038", "eth_chainId") }},
		{"wrong-numbered-finalized", func(f *fixtureRPC) {
			changed := header101
			changed.Hash = digest(999)
			f.set(headerMap(changed, []string{}), "eth_getBlockByNumber", "0x65", false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, header101)
			tc.change(f)
			if b, err := NewVerifier(f).Bound(context.Background()); !errors.Is(err, ErrEvidence) || b != (Boundary{}) {
				t.Fatalf("accepted suspect finality: %+v %v", b, err)
			}
		})
	}
}

func TestNativeBlockRejectsIncompleteOrContradictoryRanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fixtureRPC, []map[string]any)
		want   error
	}{
		{"wrong-parent", func(f *fixtureRPC, rows []map[string]any) {
			h := header101
			h.ParentHash = digest(199)
			f.set(headerMap(h, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"wrong-full-tip-hash", func(f *fixtureRPC, rows []map[string]any) {
			h := header101
			h.Hash = digest(199)
			f.set(headerMap(h, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"wrong-number", func(f *fixtureRPC, rows []map[string]any) {
			f.set(headerMap(header102, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"truncated-count", func(f *fixtureRPC, rows []map[string]any) {
			f.set(headerMap(header101, rows[:1]), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"null-transactions", func(f *fixtureRPC, _ []map[string]any) {
			f.set(headerMap(header101, nil), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"missing-count", func(f *fixtureRPC, _ []map[string]any) {
			f.set(nil, "eth_getBlockTransactionCountByHash", header101.Hash)
		}, ErrUnavailable},
		{"limit", func(f *fixtureRPC, _ []map[string]any) {
			f.set(numberedTag(MaxTransactions+1), "eth_getBlockTransactionCountByHash", header101.Hash)
		}, ErrLimit},
		{"reordered", func(f *fixtureRPC, rows []map[string]any) {
			f.set(headerMap(header101, []map[string]any{rows[1], rows[0]}), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"duplicate-hash", func(f *fixtureRPC, rows []map[string]any) {
			rows[1]["hash"] = rows[0]["hash"]
			f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"wrong-chain", func(f *fixtureRPC, rows []map[string]any) {
			rows[1]["chainId"] = "0x1"
			f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"wrong-tx-block", func(f *fixtureRPC, rows []map[string]any) {
			rows[1]["blockHash"] = header102.Hash
			f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"noncanonical-wei", func(f *fixtureRPC, rows []map[string]any) {
			rows[1]["value"] = "0x01"
			f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"overflow-wei", func(f *fixtureRPC, rows []map[string]any) {
			rows[1]["value"] = "0x1" + strings.Repeat("0", 64)
			f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
		{"missing-input", func(f *fixtureRPC, rows []map[string]any) {
			delete(rows[1], "input")
			f.set(headerMap(header101, rows), "eth_getBlockByNumber", "0x65", true)
		}, ErrEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []map[string]any{
				transaction(0, ordinaryFrom, watchedA, "0x1", "0x"),
				transaction(1, ordinaryFrom, watchedB, "0x2", "0x"),
			}
			f := newFixture(t, header101, rows...)
			tc.change(f, rows)
			got, err := verifyOne(t, NewVerifier(f), watchedA, watchedB)
			expectNoBlock(t, got, err, tc.want)
			for _, call := range f.recorded() {
				if strings.HasPrefix(call, "eth_getTransactionReceipt:") {
					t.Fatalf("read receipt before validating complete list: %s", call)
				}
			}
		})
	}
}

func TestNativeReceiptOrEOACodeFailureNeverReturnsPrefix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fixtureRPC, map[string]any)
		want   error
	}{
		{"missing-receipt", func(f *fixtureRPC, tx map[string]any) {
			f.set(nil, "eth_getTransactionReceipt", tx["hash"])
		}, ErrUnavailable},
		{"missing-code", func(f *fixtureRPC, _ map[string]any) {
			f.set(nil, "eth_getCode", watchedB, map[string]any{"blockHash": header101.Hash, "requireCanonical": true})
		}, ErrUnavailable},
		{"malformed-code", func(f *fixtureRPC, _ map[string]any) {
			f.setCode(watchedB, header101.ParentHash, "0x0")
		}, ErrEvidence},
		{"other-hash", changedReceipt("transactionHash", digest(900)), ErrEvidence},
		{"other-block", changedReceipt("blockHash", digest(900)), ErrEvidence},
		{"other-height", changedReceipt("blockNumber", "0x66"), ErrEvidence},
		{"other-index", changedReceipt("transactionIndex", "0x0"), ErrEvidence},
		{"other-from", changedReceipt("from", neighbor), ErrEvidence},
		{"other-recipient", changedReceipt("to", neighbor), ErrEvidence},
		{"wrong-status", changedReceipt("status", "0x2"), ErrEvidence},
		{"bad-gas", changedReceipt("gasUsed", "0x1"), ErrEvidence},
		{"contradictory-creation", changedReceipt("contractAddress", neighbor), ErrEvidence},
		{"contradictory-logs", changedReceipt("logs", []any{map[string]any{"logIndex": "0x0"}}), ErrEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := transaction(0, ordinaryFrom, watchedA, "0x1", "0x")
			b := transaction(1, ordinaryFrom, watchedB, "0x2", "0x")
			f := newFixture(t, header101, a, b)
			f.setReceipt(a, "0x1", "0x5208")
			f.setReceipt(b, "0x1", "0x5208")
			f.eoa(watchedA)
			f.eoa(watchedB)
			tc.change(f, b)
			got, err := verifyOne(t, NewVerifier(f), watchedA, watchedB)
			expectNoBlock(t, got, err, tc.want)
		})
	}
}

func changedReceipt(field string, substitute any) func(*fixtureRPC, map[string]any) {
	return func(f *fixtureRPC, tx map[string]any) {
		ev := receipt(tx, "0x1", "0x5208")
		ev[field] = substitute
		f.set(ev, "eth_getTransactionReceipt", tx["hash"])
	}
}

func TestRPCWireRefusesAmbiguityAndRedactsEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
		want   error
	}{
		{"mismatched-id", `{"jsonrpc":"2.0","id":99,"result":"0x38"}`, 200, ErrEvidence},
		{"duplicate-result", `{"jsonrpc":"2.0","id":1,"result":"0x38","result":"0x1"}`, 200, ErrEvidence},
		{"both-outcomes", `{"jsonrpc":"2.0","id":1,"result":"0x38","error":null}`, 200, ErrEvidence},
		{"error", `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"synthetic fixture credential"}}`, 200, ErrUnavailable},
		{"redirect", "", 307, ErrUnavailable},
		{"oversized", `{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("a", 6000) + `"}`, 200, ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if tc.status == 307 {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			c := NewVerifier(newHTTPRPC(server.URL+"/synthetic-fixture-credential", server.Client().Transport))
			b, err := c.Bound(context.Background())
			if !errors.Is(err, tc.want) || requests.Load() != 1 || b != (Boundary{}) ||
				strings.Contains(err.Error(), "credential") || strings.Contains(err.Error(), server.URL) {
				t.Fatalf("unexpected wire result: requests=%d boundary=%+v err=%v", requests.Load(), b, err)
			}
		})
	}
	for _, endpoint := range []string{"http://rpc.example", "https://user:password@rpc.example", "https://rpc.example/#token"} {
		if c, err := NewClient(endpoint); c != nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("accepted nonconfigured source format: %v %v", c, err)
		}
	}
}
