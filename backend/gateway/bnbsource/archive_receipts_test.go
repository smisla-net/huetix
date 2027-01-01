package bnbsource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const archiveReceiptMethod = "eth_getTransactionReceipt"
const archiveBlockMethod = "eth_getBlockReceipts"

type archiveReply struct {
	status int
	id     uint64
	fields string
	wire   int64
	err    error
}

func archiveSource(t *testing.T, f *fixtureRPC, override func(string) archiveReply) (*httpRPC, *[]string) {
	t.Helper()
	var calls []string
	rpc := newHTTPRPC("https://fixture.invalid/", cooldownTransport(func(r *http.Request) (*http.Response, error) {
		var req struct {
			ID     uint64
			Method string
			Params []any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		k := key(req.Method, req.Params...)
		calls = append(calls, k)
		reply := override(k)
		if reply.err != nil {
			return nil, reply.err
		}
		if reply.status == 0 {
			reply.status = http.StatusOK
		}
		if reply.fields == "" && reply.status == http.StatusOK {
			raw, ok := f.replies[k]
			if !ok {
				t.Errorf("unexpected source request %s", k)
				return nil, ErrUnavailable
			}
			reply.fields = `"result":` + string(raw)
		}
		if reply.id == 0 {
			reply.id = req.ID
		}
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, reply.id, reply.fields)
		return &http.Response{StatusCode: reply.status, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)), ContentLength: reply.wire}, nil
	}))
	rpc.workspace = true
	return rpc, &calls
}

func TestWorkspaceArchiveReceiptsShareOneValidatedList(t *testing.T) {
	a := grossRow(0)
	unrelated := transaction(1, ordinaryFrom, neighbor, "0x12", "0x1234")
	b := grossRow(2)
	b["hash"], b["transactionIndex"] = digest(302), "0x2"
	primary := grossRow(2)
	primary["hash"], primary["transactionIndex"] = digest(303), "0x3"
	f := newFixture(t, header102, a, unrelated, b, primary)
	f.set(nil, archiveReceiptMethod, a["hash"])
	f.set(nil, archiveReceiptMethod, b["hash"])
	f.set(grossReceipt(primary), archiveReceiptMethod, primary["hash"])
	f.set([]any{grossReceipt(a), receipt(unrelated, "0x1", "0x5400"), grossReceipt(b), grossReceipt(primary)}, archiveBlockMethod, "0x65")
	rpc, calls := archiveSource(t, f, func(string) archiveReply { return archiveReply{} })

	c := NewSharedGrossDirectVerifier(rpc)
	bound, err := c.Bound(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got CoveredBlock
	err = c.WalkWorkspace(t.Context(), bound, anchor100, header101.Timestamp, []string{watchedA}, 1,
		func(block CoveredBlock) (bool, error) {
			got = block
			return false, nil
		})
	if err != nil || got.Header != header101 || got.Transactions != 4 || len(got.Events) != 3 {
		t.Fatalf("coverage=%+v err=%v", got, err)
	}
	for i, tx := range []map[string]any{a, b, primary} {
		if got.Events[i].TxHash != tx["hash"] || got.Events[i].RawAmount != "18446744073709551617" {
			t.Fatalf("unexpected event %+v", got.Events[i])
		}
	}
	want := []string{key("eth_getBlockByNumber", "0x65", true), key("eth_getBlockTransactionCountByHash", header101.Hash),
		key(archiveReceiptMethod, a["hash"]), key(archiveBlockMethod, "0x65"),
		key(archiveReceiptMethod, b["hash"]), key(archiveReceiptMethod, primary["hash"])}
	if !reflect.DeepEqual((*calls)[3:], want) {
		t.Fatalf("requests=%v", *calls)
	}
}

func TestWorkspaceArchiveReceiptsRequireFirstExplicitNull(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reply      archiveReply
		result     any
		want       error
		notGross   bool
		standalone bool
		badCount   bool
		attempts   int
	}{
		{name: "valid primary", attempts: 1},
		{name: "wrong receipt identity", result: map[string]any{}, want: ErrEvidence, attempts: 1},
		{name: "string null", result: "null", want: ErrEvidence, attempts: 1},
		{name: "missing result", reply: archiveReply{fields: `"extra":null`}, want: ErrEvidence, attempts: 1},
		{name: "wrong ID", reply: archiveReply{id: 999, fields: `"result":null`}, want: ErrEvidence, attempts: 1},
		{name: "result and error", reply: archiveReply{fields: `"result":null,"error":null`}, want: ErrEvidence, attempts: 1},
		{name: "rate limit", reply: archiveReply{status: 429, fields: `"result":null`}, want: ErrRateLimited, attempts: 1},
		{name: "RPC quota", reply: archiveReply{fields: `"error":{"code":-32029,"message":"quota"}`}, want: ErrRPCQuota, attempts: 1},
		{name: "503 then null", reply: archiveReply{status: 503}, want: ErrUnavailable, attempts: 2},
		{name: "transport then null", reply: archiveReply{err: io.ErrUnexpectedEOF}, want: ErrUnavailable, attempts: 2},
		{name: "timeout then null", reply: archiveReply{err: context.DeadlineExceeded}, want: ErrUnavailable, attempts: 2},
		{name: "stock workspace", notGross: true, want: ErrUnavailable, attempts: 1},
		{name: "standalone gross", standalone: true, want: ErrUnavailable, attempts: 1},
		{name: "count mismatch", badCount: true, want: ErrEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := grossRow(2)
			f := newFixture(t, header102, row)
			receiptKey := key(archiveReceiptMethod, row["hash"])
			if tc.want == nil {
				tc.result = grossReceipt(row)
			}
			f.set(tc.result, archiveReceiptMethod, row["hash"])
			if tc.badCount {
				f.set("0x2", "eth_getBlockTransactionCountByHash", header101.Hash)
			}
			attempts := 0
			rpc, calls := archiveSource(t, f, func(k string) archiveReply {
				if k == receiptKey {
					attempts++
					if attempts == 1 {
						return tc.reply
					}
				}
				return archiveReply{}
			})
			c := NewSharedGrossDirectVerifier(rpc)
			if tc.notGross {
				c = NewVerifier(rpc)
			}
			if tc.standalone {
				rpc.workspace = false
				c, _ = NewGrossDirectVerifier(rpc, watchedA)
			}
			got, err := verifyOne(t, c, watchedA)
			if tc.want != nil {
				expectNoBlock(t, got, err, tc.want)
			} else if err != nil || len(got.Events) != 1 {
				t.Fatalf("coverage=%+v err=%v", got, err)
			}
			if attempts != tc.attempts || len(*calls) != 5+attempts {
				t.Fatalf("unexpected requests %v", *calls)
			}
		})
	}
}

func TestWorkspaceArchiveReceiptsRejectIncompleteOrContradictoryRows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]map[string]any) any
		reply  archiveReply
		want   error
	}{
		{name: "null bulk", mutate: func([]map[string]any) any { return nil }, want: ErrUnavailable},
		{name: "missing row", mutate: func(r []map[string]any) any { return r[:1] }, want: ErrEvidence},
		{name: "duplicate", mutate: func(r []map[string]any) any { return append(r[:1], r[0]) }, want: ErrEvidence},
		{name: "reordered", mutate: func(r []map[string]any) any { return []any{r[1], r[0]} }, want: ErrEvidence},
		{name: "extra row", mutate: func(r []map[string]any) any { return append(r, r[1]) }, want: ErrEvidence},
		{name: "bulk quota", reply: archiveReply{status: 429, fields: `"result":null`}, want: ErrRateLimited},
		{name: "overlong response", reply: archiveReply{wire: blockReceiptsLimit + 1025}, want: ErrLimit},
		{name: "overlong row", mutate: archiveReplace(1, "extra", strings.Repeat("x", transactionReceiptLimit)), want: ErrLimit},
		{name: "wrong index", mutate: archiveReplace(1, "transactionIndex", "0x0"), want: ErrEvidence},
		{name: "wrong tx", mutate: archiveReplace(1, "transactionHash", digest(777)), want: ErrEvidence},
		{name: "wrong block", mutate: archiveReplace(1, "blockHash", header102.Hash), want: ErrEvidence},
		{name: "wrong height", mutate: archiveReplace(1, "blockNumber", "0x66"), want: ErrEvidence},
		{name: "wrong type", mutate: archiveReplace(0, "type", "0x0"), want: ErrEvidence},
		{name: "wrong sender", mutate: archiveReplace(0, "from", neighbor), want: ErrEvidence},
		{name: "wrong recipient", mutate: archiveReplace(0, "to", neighbor), want: ErrEvidence},
		{name: "wrong gas", mutate: archiveReplace(0, "gasUsed", "0x5209"), want: ErrEvidence},
		{name: "wrong status", mutate: archiveReplace(0, "status", "0x2"), want: ErrEvidence},
		{name: "creation", mutate: archiveReplace(0, "contractAddress", neighbor), want: ErrEvidence},
		{name: "nonempty logs", mutate: archiveReplace(0, "logs", []any{map[string]any{}}), want: ErrEvidence},
		{name: "failed transaction", mutate: archiveReplace(0, "status", "0x0")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := grossRow(2)
			b := transaction(1, ordinaryFrom, neighbor, "0x1", "0x")
			f := newFixture(t, header102, a, b)
			f.set(nil, archiveReceiptMethod, a["hash"])
			rows := []map[string]any{grossReceipt(a), receipt(b, "0x1", "0x5208")}
			var bulk any = rows
			if tc.mutate != nil {
				bulk = tc.mutate(rows)
			}
			bulkKey := key(archiveBlockMethod, "0x65")
			f.set(bulk, archiveBlockMethod, "0x65")
			rpc, calls := archiveSource(t, f, func(k string) archiveReply {
				if k == bulkKey {
					return tc.reply
				}
				return archiveReply{}
			})
			got, err := verifyOne(t, NewSharedGrossDirectVerifier(rpc), watchedA)
			if tc.want != nil {
				expectNoBlock(t, got, err, tc.want)
			} else if err != nil || got.Header != header101 || got.Transactions != 2 || len(got.Events) != 0 {
				t.Fatalf("coverage=%+v err=%v", got, err)
			}
			if len(*calls) != 7 || (*calls)[6] != bulkKey {
				t.Fatalf("unexpected requests %v", *calls)
			}
		})
	}
}

func archiveReplace(i int, name string, value any) func([]map[string]any) any {
	return func(r []map[string]any) any {
		r[i][name] = value
		return r
	}
}

func TestWorkspaceArchiveReceiptsLaterPrimaryContradictionDiscardsBlock(t *testing.T) {
	a, b := grossRow(0), grossRow(2)
	b["hash"], b["transactionIndex"] = digest(301), "0x1"
	f := newFixture(t, header102, a, b)
	f.set(nil, archiveReceiptMethod, a["hash"])
	wrong := grossReceipt(b)
	wrong["from"] = neighbor
	f.set(wrong, archiveReceiptMethod, b["hash"])
	f.set([]any{grossReceipt(a), grossReceipt(b)}, archiveBlockMethod, "0x65")
	rpc, calls := archiveSource(t, f, func(string) archiveReply { return archiveReply{} })
	got, err := verifyOne(t, NewSharedGrossDirectVerifier(rpc), watchedA)
	expectNoBlock(t, got, err, ErrEvidence)
	want := []string{key(archiveReceiptMethod, a["hash"]), key(archiveBlockMethod, "0x65"),
		key(archiveReceiptMethod, b["hash"])}
	if !reflect.DeepEqual((*calls)[5:], want) {
		t.Fatalf("unexpected requests %v", *calls)
	}
}
