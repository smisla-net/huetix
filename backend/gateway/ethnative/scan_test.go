package ethnative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const (
	walletA   = "0x1111111111111111111111111111111111111111"
	walletB   = "0x2222222222222222222222222222222222222222"
	sender    = "0x3333333333333333333333333333333333333333"
	unrelated = "0x4444444444444444444444444444444444444444"
)

func word(n int) string { return fmt.Sprintf("0x%064x", n) }
func header(n int) ethsource.Header {
	return ethsource.Header{Height: int64(n), Hash: word(n), Time: 1760000000 + 12*int64(n)}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }

type fixture struct {
	t             *testing.T
	c             *Client
	block         map[int]map[string]any
	rc            map[string]map[string]any
	full          map[int]int
	receipts      map[string]int
	batches       int
	override      func(m string, p []json.RawMessage, id int) (string, bool)
	batchOverride func([]json.RawMessage) []json.RawMessage
}

func wire(id int, result any) json.RawMessage {
	raw, e := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if e != nil {
		panic(e)
	}
	return raw
}
func newFixture(t *testing.T, batch int) *fixture {
	t.Helper()
	c, e := NewWithBatchSize("https://fixture.invalid", batch)
	if e != nil {
		t.Fatal(e)
	}
	f := &fixture{t: t, c: c, block: map[int]map[string]any{}, rc: map[string]map[string]any{}, full: map[int]int{}, receipts: map[string]int{}}
	// transport for raw full block/receipt only. Pin is the already validated
	// Header/Heads path tested in ethsource. Validate numeric finality against it
	// without consulting an external endpoint.
	c.pin.Store(&proof{header(4), time.Now()})
	c.source = headsReader{header(2)}
	c.http.Transport = roundTrip(f.serve)
	f.addBlock(3)
	f.addBlock(4)
	return f
}
func (f *fixture) addBlock(n int) {
	h := header(n)
	f.block[n] = map[string]any{"number": numeric(h.Height), "timestamp": numeric(h.Time), "hash": h.Hash, "parentHash": word(n - 1), "gasUsed": "0x0", "transactions": []map[string]any{}}
}
func (f *fixture) add(n int, to string, kind int) string {
	b := f.block[n]
	txs := b["transactions"].([]map[string]any)
	i := len(txs)
	id := word(100*n + i)
	tx := map[string]any{"hash": id, "blockHash": word(n), "blockNumber": numeric(int64(n)), "transactionIndex": numeric(int64(i)), "from": sender, "to": to, "input": "0x", "type": numeric(int64(kind)), "chainId": "0x1", "v": "0x0", "gas": "0x5208", "value": "0x123456789012345678901234567890"}
	if kind == 0 {
		tx["v"] = "0x25"
		delete(tx, "chainId")
	} else {
		tx["accessList"] = []any{}
	}
	b["transactions"] = append(txs, tx)
	b["gasUsed"] = numeric(int64(len(txs)+1) * 21000)
	f.rc[id] = map[string]any{"transactionHash": id, "blockHash": word(n), "blockNumber": numeric(int64(n)), "transactionIndex": numeric(int64(i)), "from": sender, "to": to, "gasUsed": "0x5208", "status": "0x1", "logs": []any{}}
	return id
}
func (f *fixture) mutateTx(n, i int, fn func(map[string]any)) {
	fn(f.block[n]["transactions"].([]map[string]any)[i])
}
func (f *fixture) serve(req *http.Request) (*http.Response, error) {
	f.t.Helper()
	raw, e := io.ReadAll(req.Body)
	if e != nil {
		f.t.Fatal(e)
	}
	resp := func(raw []byte) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw))), Header: make(http.Header)}, nil
	}
	if raw[0] == '[' {
		f.batches++
		var qs []json.RawMessage
		if e = json.Unmarshal(raw, &qs); e != nil {
			f.t.Fatal(e)
		}
		rs := make([]json.RawMessage, len(qs))
		for i, q := range qs {
			rs[len(qs)-1-i] = f.rpc(q)
		}
		if f.batchOverride != nil {
			rs = f.batchOverride(rs)
		}
		out, e := json.Marshal(rs)
		if e != nil {
			f.t.Fatal(e)
		}
		return resp(out)
	}
	return resp(f.rpc(raw))
}
func (f *fixture) rpc(raw []byte) json.RawMessage {
	f.t.Helper()
	var q struct {
		Method string
		ID     int
		Params []json.RawMessage
	}
	if e := json.Unmarshal(raw, &q); e != nil {
		f.t.Fatal(e)
	}
	if f.override != nil {
		if body, ok := f.override(q.Method, q.Params, q.ID); ok {
			return json.RawMessage(body)
		}
	}
	switch q.Method {
	case "eth_getBlockByNumber":
		var s string
		json.Unmarshal(q.Params[0], &s)
		n, ok := quantity(s)
		if !ok || len(q.Params) != 2 || string(q.Params[1]) != "true" {
			f.t.Fatal("unexpected full block request", string(raw))
		}
		f.full[int(n)]++
		return wire(q.ID, f.block[int(n)])
	case "eth_getTransactionReceipt":
		var id string
		json.Unmarshal(q.Params[0], &id)
		f.receipts[id]++
		return wire(q.ID, f.rc[id])
	default:
		f.t.Fatal("unexpected method (getCode/traces are forbidden for range):", q.Method)
	}
	return nil
}

// The ETH source is reused solely for Heads/Header. For fixtures provide its
// ordinary HTTP anchor via a pure in-memory substitute at the Client boundary.
func (f *fixture) scan() (Range, error) {
	return f.c.Scan(context.Background(), header(4), header(2), 4, []string{walletA, walletB})
}

type headsReader struct{ anchor ethsource.Header }

func (h headsReader) Header(_ context.Context, n int64) (ethsource.Header, error) {
	if n == h.anchor.Height {
		return h.anchor, nil
	}
	return header(int(n)), nil
}
func (h headsReader) Heads(context.Context) (ethsource.Heads, error) {
	return ethsource.Heads{Latest: header(9), Finalized: header(4)}, nil
}
func (h headsReader) Close() {}

func TestNativeProfilesAndSharedCoverage(t *testing.T) {
	for _, batch := range []int{1, 5} {
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			f := newFixture(t, batch)
			a := f.add(3, walletA, 0)
			b := f.add(3, walletB, 1)
			x := f.add(4, unrelated, 4)
			d := f.add(4, walletA, 2)
			f.mutateTx(4, 0, func(tx map[string]any) { tx["type"] = "0x7e"; delete(tx, "chainId") })
			got, e := f.scan()
			if e != nil {
				t.Fatal(e)
			}
			if got.End != header(4) || len(got.Events) != 3 || f.full[3] != 1 || f.full[4] != 1 || len(f.receipts) != 3 || f.receipts[x] != 0 {
				t.Fatal(got, f.full, f.receipts)
			}
			for i, id := range []string{a, b, d} {
				ev := got.Events[i]
				if ev.TxHash != id || ev.Disposition != Verified || ev.Type != int64(i) || ev.GasLimit != 21000 || ev.GasUsed != 21000 || ev.Raw != "94522879687365475552814062743484560" || f.receipts[id] != 1 {
					t.Fatal(ev, f.receipts)
				}
			}
			if (f.batches == 1) != (batch > 1) {
				t.Fatal(f.batches)
			}
		})
	}
}
func TestNativeUnsupportedProfile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		reason string
	}{
		{"self", func(tx map[string]any) { tx["from"] = walletA }, "self_transfer"},
		{"input", func(tx map[string]any) { tx["input"] = "0x01" }, "nonempty_input"},
		{"gas", func(tx map[string]any) { tx["gas"] = "0x6000" }, "nonordinary_gas_limit"},
		{"blob", func(tx map[string]any) { tx["type"] = "0x3" }, "unsupported_type"},
		{"delegated", func(tx map[string]any) { tx["type"] = "0x4" }, "unsupported_type"},
		{"access", func(tx map[string]any) { tx["accessList"] = []string{"not empty"} }, "nonempty_access_list"},
		{"authorization", func(tx map[string]any) { tx["authorizationList"] = []int{7} }, "nonempty_authorization_list"},
		{"unbound", func(tx map[string]any) { delete(tx, "chainId") }, "missing_chain_binding"},
		{"parity", func(tx map[string]any) { delete(tx, "v") }, "missing_signature_parity"},
		{"unprotected_legacy", func(tx map[string]any) { tx["type"] = "0x0"; tx["v"] = "0x1b"; delete(tx, "chainId") }, "unprotected_legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 5)
			f.add(3, walletA, 2)
			f.mutateTx(3, 0, tc.change)
			got, e := f.scan()
			if e != nil || len(got.Events) != 1 || got.Events[0].Disposition != Unsupported || got.Events[0].Reason != tc.reason || len(f.receipts) != 0 {
				t.Fatal(got, e, f.receipts)
			}
		})
	}
	f := newFixture(t, 5)
	f.add(3, walletA, 0)
	f.rc[word(300)]["status"] = "0x0"
	got, e := f.scan()
	if e != nil || len(got.Events) != 1 || got.Events[0].Disposition != Reverted {
		t.Fatal(got, e)
	}
	for _, change := range []func(map[string]any){
		func(r map[string]any) { r["gasUsed"] = "0x5108" },
		func(r map[string]any) { r["logs"] = []any{map[string]any{"address": walletA}} },
	} {
		f := newFixture(t, 5)
		id := f.add(3, walletA, 0)
		change(f.rc[id])
		got, e := f.scan()
		if e != nil || len(got.Events) != 1 || got.Events[0].Disposition != Unsupported {
			t.Fatal(got, e)
		}
	}
}
func TestNativeEmptyIsExplicit(t *testing.T) {
	f := newFixture(t, 5)
	f.add(3, walletA, 0)
	f.mutateTx(3, 0, func(tx map[string]any) { tx["value"] = "0x0" })
	f.add(4, unrelated, 2)
	f.mutateTx(4, 0, func(tx map[string]any) { tx["to"] = nil })
	got, e := f.scan()
	if e != nil || got.End != header(4) || got.Events == nil || len(got.Events) != 0 || len(f.receipts) != 0 {
		t.Fatal(got, e)
	}
}
func TestNativeFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fixture)
	}{
		{"gap_parent", func(f *fixture) { f.block[4]["parentHash"] = word(9) }},
		{"final_number", func(f *fixture) { f.block[4]["number"] = "0x5" }},
		{"final_hash", func(f *fixture) { f.block[4]["hash"] = word(7) }},
		{"final_time", func(f *fixture) { f.block[4]["timestamp"] = numeric(header(4).Time + 1) }},
		{"missing_txs", func(f *fixture) { delete(f.block[4], "transactions") }},
		{"empty_txs_with_used_gas", func(f *fixture) { f.block[4]["transactions"] = []any{} }},
		{"positive_txs_zero_gas", func(f *fixture) { f.block[4]["gasUsed"] = "0x0" }},
		{"null_txs", func(f *fixture) { f.block[4]["transactions"] = nil }},
		{"nullable_confused", func(f *fixture) { f.mutateTx(4, 0, func(tx map[string]any) { delete(tx, "to") }) }},
		{"tx_gap", func(f *fixture) { f.mutateTx(4, 0, func(tx map[string]any) { tx["transactionIndex"] = "0x1" }) }},
		{"dup_tx_hash", func(f *fixture) { f.mutateTx(4, 0, func(tx map[string]any) { tx["hash"] = word(300) }) }},
		{"chain", func(f *fixture) { f.mutateTx(4, 0, func(tx map[string]any) { tx["chainId"] = "0x38" }) }},
		{"parity_disagreement", func(f *fixture) { f.mutateTx(4, 0, func(tx map[string]any) { tx["yParity"] = "0x1" }) }},
		{"bad_raw", func(f *fixture) {
			f.mutateTx(4, 0, func(tx map[string]any) { tx["value"] = "0x" + strings.Repeat("b", 65) })
		}},
		{"missing_typed_access", func(f *fixture) { f.mutateTx(4, 0, func(tx map[string]any) { delete(tx, "accessList") }) }},
		{"missing_receipt", func(f *fixture) { delete(f.rc, word(400)) }},
		{"receipt_status", func(f *fixture) { delete(f.rc[word(400)], "status") }},
		{"receipt_wrong_tx", func(f *fixture) { f.rc[word(400)]["transactionHash"] = word(300) }},
		{"receipt_wrong_from", func(f *fixture) { f.rc[word(400)]["from"] = walletA }},
		{"receipt_wrong_to", func(f *fixture) { f.rc[word(400)]["to"] = walletA }},
		{"receipt_wrong_index", func(f *fixture) { f.rc[word(400)]["transactionIndex"] = "0x1" }},
		{"receipt_wrong_block", func(f *fixture) { f.rc[word(400)]["blockHash"] = word(3) }},
		{"receipt_missing_logs", func(f *fixture) { delete(f.rc[word(400)], "logs") }},
		{"duplicate_case_key", func(f *fixture) { f.rc[word(400)]["status"] = "0x0"; f.rc[word(400)]["Status"] = "0x1" }},
		{"batch_missing", func(f *fixture) { f.batchOverride = func(r []json.RawMessage) []json.RawMessage { return r[1:] } }},
		{"batch_dup_id", func(f *fixture) {
			f.batchOverride = func(r []json.RawMessage) []json.RawMessage { return []json.RawMessage{r[0], r[0]} }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 5)
			f.add(3, walletA, 0)
			f.add(4, walletB, 2)
			tc.change(f)
			got, e := f.scan()
			if !errors.Is(e, ethsource.ErrEvidence) || !reflect.DeepEqual(got, Range{}) {
				t.Fatal(got, e)
			}
		})
	}
}
func TestNativeHTTP429AndCapHold(t *testing.T) {
	f := newFixture(t, 5)
	f.c.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"45"}}, Body: io.NopCloser(strings.NewReader("quota"))}, nil
	})
	if got, e := f.scan(); !reflect.DeepEqual(got, Range{}) || !errors.Is(e, ethsource.ErrRateLimit) || RetryAfter(e) != 45*time.Second {
		t.Fatal(got, e)
	}
	f = newFixture(t, 5)
	f.block[4]["transactions"] = make([]any, maxBlockTx)
	f.block[4]["gasUsed"] = numeric(21000 * maxBlockTx)
	if got, e := f.scan(); !reflect.DeepEqual(got, Range{}) || !errors.Is(e, ethsource.ErrRangeLimit) {
		t.Fatal(got, e)
	}
}
func TestNativeRejectsStaleOrMismatchedBoundaryAndBadScope(t *testing.T) {
	f := newFixture(t, 5)
	for _, scope := range [][]string{nil, {"0x0000000000000000000000000000000000000001"}, {ethsource.USDT}, {ethsource.USDC}} {
		if got, e := f.c.Scan(t.Context(), header(4), header(2), 4, scope); !reflect.DeepEqual(got, Range{}) || !errors.Is(e, ethsource.ErrInvalid) {
			t.Fatal(got, e)
		}
	}
	bad := header(2)
	bad.Hash = word(89)
	if got, e := f.c.Scan(t.Context(), header(4), bad, 4, []string{walletA}); !reflect.DeepEqual(got, Range{}) || !errors.Is(e, ethsource.ErrEvidence) {
		t.Fatal(got, e)
	}
	if got, e := f.c.Scan(t.Context(), header(5), header(2), 4, []string{walletA}); !reflect.DeepEqual(got, Range{}) || !errors.Is(e, ethsource.ErrEvidence) {
		t.Fatal(got, e)
	}
	if f.batches != 0 || len(f.full) != 0 {
		t.Fatal(f.full)
	}
}
