package bnbsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"
	"time"
)

const (
	bnbReserveWireFixtureURL   = "https://bnb-reserve.invalid/synthetic-only"
	bnbReserveWireFixtureLimit = 20
)

type bnbReserveWireReply struct {
	status int
	code   int
	both   bool
}

type bnbReserveQualificationWire struct {
	replies    map[string]json.RawMessage
	override   map[string]bnbReserveWireReply
	fullNumber map[uint64]json.RawMessage
	starts     int
	limit      int
	lastCode   int
}

func (w *bnbReserveQualificationWire) roundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if w.starts >= w.limit || w.starts >= bnbReserveWireFixtureLimit {
		return nil, ErrLimit
	}
	w.starts++
	if r.URL.String() != bnbReserveWireFixtureURL || r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
		return nil, ErrEvidence
	}
	var request struct {
		ID      uint64 `json:"id"`
		Version string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  []any  `json:"params"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&request); err != nil || request.Version != "2.0" || request.ID == 0 {
		return nil, ErrEvidence
	}
	k := key(request.Method, request.Params...)
	data := w.replies[k]
	reply := w.override[k]
	if data == nil && reply.code == 0 && reply.status == 0 {
		return nil, ErrEvidence // exact method/parameters only, no fallback
	}
	if request.Method == "eth_getBlockByNumber" && len(request.Params) == 2 && request.Params[1] == true {
		h, _ := quantity64(request.Params[0].(string))
		w.fullNumber[h] = data
	}
	w.lastCode = reply.code
	status := reply.status
	if status == 0 {
		status = http.StatusOK
	}
	headers := http.Header{"Content-Type": {"application/json"}}
	if status == http.StatusTooManyRequests {
		headers.Set("Retry-After", "12")
	}
	response := map[string]any{"jsonrpc": "2.0", "id": request.ID}
	if reply.code == 0 || reply.both {
		response["result"] = data
	}
	if reply.code != 0 {
		response["error"] = map[string]any{"code": reply.code, "message": "synthetic failure"}
	}
	body := asJSON(response)
	return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

// By-hash full blocks are an auxiliary control, not a stock BNB RPC method.
// This helper cannot take a URL, credentials, or an arbitrary HTTP client.
func bnbReserveFixtureHashBody(ctx context.Context, w *bnbReserveQualificationWire, hash string) (json.RawMessage, error) {
	const id = "9000"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, bnbReserveWireFixtureURL, bytes.NewReader(asJSON(map[string]any{
		"jsonrpc": "2.0", "id": 9000, "method": "eth_getBlockByHash", "params": []any{hash, true},
	})))
	if err != nil {
		return nil, err
	}
	resp, err := w.roundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	const maxBody = 128 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBody {
		return nil, ErrLimit
	}
	env, ok := object(raw)
	if _, hasError := env["error"]; !ok || hasError || text(env["jsonrpc"]) != "2.0" || string(env["id"]) != id {
		return nil, ErrEvidence
	}
	if _, ok := object(env["result"]); !ok {
		return nil, ErrEvidence
	}
	return env["result"], nil
}

func equalBNBReserveFixtureBodies(a, b json.RawMessage) bool {
	decode := func(r json.RawMessage) any {
		block, ok := object(r)
		if !ok {
			return nil
		}
		if _, err := visitArray(block["transactions"], MaxTransactions, func(_ uint64, row json.RawMessage) error {
			if _, ok := object(row); !ok {
				return ErrEvidence
			}
			return nil
		}); err != nil {
			return nil
		}
		var v any
		d := json.NewDecoder(bytes.NewReader(r))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return nil
		}
		return v
	}
	x := decode(a)
	return x != nil && reflect.DeepEqual(x, decode(b))
}

func bnbReserveQualificationFixture(ctx context.Context, c *Client, w *bnbReserveQualificationWire, now time.Time,
	initial, first, second Header, payHash string,
) error {
	bound, err := c.Bound(ctx)
	if err != nil {
		return err
	}
	if !grossHeadFresh(bound.Head(), now) || now.Sub(time.Unix(int64(second.Timestamp), 0)) <= 24*time.Hour {
		return ErrEvidence
	}
	if err := c.CheckContinuation(ctx, bound, initial.Anchor(), initial.Timestamp, &second); err != nil {
		return err
	}
	for _, h := range []Header{first, second} {
		b, err := c.ReadBlock(ctx, bound, initial.Anchor(), []string{watchedA})
		if err != nil {
			return err
		}
		if b.Header != h {
			return ErrEvidence
		}
		if h == first {
			// Include a different-recipient row in full-body verification.
			want := Event{ChainID: 56, Method: Method, TxHash: payHash, BlockHash: first.Hash, Height: first.Height,
				Timestamp: first.Timestamp, Sender: ordinaryFrom, Recipient: watchedA, RawAmount: "18446744073709551617"}
			if b.Transactions != 2 || len(b.Events) != 1 || b.Events[0] != want {
				return ErrEvidence
			}
		} else if b.Transactions != 0 || len(b.Events) != 0 {
			return ErrEvidence
		}
		byHash, err := bnbReserveFixtureHashBody(ctx, w, h.Hash)
		if err != nil {
			return err
		}
		if !equalBNBReserveFixtureBodies(w.fullNumber[h.Height], byHash) {
			return ErrEvidence
		}
		initial = h
	}
	proof, err := c.CheckGrossDirectRecipient(ctx, bound, watchedA)
	if err != nil {
		return err
	}
	if !proof.ValidFor(c, watchedA) {
		return ErrEvidence
	}
	// Known historical control has no code at parent, has code at the
	// block. A provider silently replacing this pin with latest cannot pass.
	for _, state := range []struct{ hash, code string }{{first.ParentHash, "0x"}, {first.Hash, "0x6000"}} {
		data, err := c.call(ctx, "eth_getCode", knownProgram, map[string]any{"blockHash": state.hash, "requireCanonical": true})
		if err != nil {
			return err
		}
		if text(data) != state.code {
			return ErrEvidence
		}
	}
	_, err = c.call(ctx, "eth_getCode", knownProgram, map[string]any{"blockHash": digest(9900), "requireCanonical": true})
	if ctx.Err() != nil || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRateLimited) || w.lastCode != -32000 {
		// Generic JSON-RPC unavailability alone is not the expected
		// unknown-hash witness: e.g. -32005 could be account pressure.
		return ErrEvidence
	}
	return nil
}

func TestBNBReserveArchiveQualificationFixture(t *testing.T) {
	for _, x := range []struct {
		name string
		want error
	}{
		{"exact", nil}, {"stale-finalized", ErrEvidence}, {"numbered-finalized-mismatch", ErrEvidence},
		{"foreign-row-changes-by-hash", ErrEvidence}, {"ambiguous-by-hash-row", ErrEvidence}, {"independent-count-mismatch", ErrEvidence},
		{"receipt-index-mismatch", ErrEvidence}, {"ignores-historical-pin", ErrEvidence}, {"ignores-parent-pin", ErrEvidence},
		{"canonical-object-rejected", ErrUnavailable}, {"http429", ErrRateLimited},
		{"json-only-cups", ErrUnavailable}, {"mixed-result-and-cups", ErrEvidence},
		{"unknown-hash-not-cups", ErrEvidence}, {"budget-exhausted", ErrUnavailable},
	} {
		t.Run(x.name, func(t *testing.T) {
			now := time.Now()
			head := Header{200, uint64(now.Add(-time.Second).Unix()), digest(200), digest(199)}
			if x.name == "stale-finalized" {
				head.Timestamp = uint64(now.Add(-time.Hour).Unix())
			}
			initial := Header{100, header101.Timestamp - 1, anchor100.Hash, digest(99)}
			first, second := header101, header102
			payment, other := grossRow(0), transaction(1, ordinaryFrom, neighbor, "0x11", "0x")
			rows := []map[string]any{payment, other}
			f := newFixture(t, head, rows...)
			f.set(headerMap(initial, []string{}), "eth_getBlockByNumber", "0x64", false)
			f.set(headerMap(second, []string{}), "eth_getBlockByNumber", "0x66", false)
			f.set(headerMap(second, []string{}), "eth_getBlockByNumber", "0x66", true)
			f.set("0x0", "eth_getBlockTransactionCountByHash", second.Hash)
			f.set(grossReceipt(payment), "eth_getTransactionReceipt", payment["hash"])
			f.set(headerMap(first, rows), "eth_getBlockByHash", first.Hash, true)
			f.set(headerMap(second, []string{}), "eth_getBlockByHash", second.Hash, true)
			f.setCode(watchedA, head.Hash, "0x")
			f.setCode(knownProgram, first.ParentHash, "0x")
			f.setCode(knownProgram, first.Hash, "0x6000")
			hashError := key("eth_getCode", knownProgram, map[string]any{"blockHash": digest(9900), "requireCanonical": true})
			wire := &bnbReserveQualificationWire{replies: f.replies, override: map[string]bnbReserveWireReply{hashError: {code: -32000}},
				fullNumber: make(map[uint64]json.RawMessage), limit: bnbReserveWireFixtureLimit}
			switch x.name {
			case "numbered-finalized-mismatch":
				wrong := head
				wrong.ParentHash = digest(500)
				f.set(headerMap(wrong, []string{}), "eth_getBlockByNumber", numberedTag(head.Height), false)
			case "foreign-row-changes-by-hash":
				f.set(headerMap(first, []map[string]any{payment, transaction(1, ordinaryFrom, neighbor, "0x12", "0x")}), "eth_getBlockByHash", first.Hash, true)
			case "ambiguous-by-hash-row":
				hashBody := key("eth_getBlockByHash", first.Hash, true)
				f.replies[hashBody] = bytes.Replace(f.replies[hashBody], []byte(`"value":"0x11"`), []byte(`"value":"0x12","value":"0x11"`), 1)
			case "independent-count-mismatch":
				f.set("0x1", "eth_getBlockTransactionCountByHash", first.Hash)
			case "receipt-index-mismatch":
				bad := grossReceipt(payment)
				bad["transactionIndex"] = "0x1"
				f.set(bad, "eth_getTransactionReceipt", payment["hash"])
			case "ignores-historical-pin":
				f.setCode(knownProgram, first.Hash, "0x")
			case "ignores-parent-pin":
				f.setCode(knownProgram, first.ParentHash, "0x6000")
			case "canonical-object-rejected":
				wire.override[key("eth_getCode", watchedA, map[string]any{"blockHash": head.Hash, "requireCanonical": true})] = bnbReserveWireReply{code: -32602}
			case "http429":
				wire.override[key("eth_chainId")] = bnbReserveWireReply{status: http.StatusTooManyRequests}
			case "json-only-cups":
				wire.override[key("eth_chainId")] = bnbReserveWireReply{code: -32005}
			case "mixed-result-and-cups":
				wire.override[key("eth_chainId")] = bnbReserveWireReply{code: -32005, both: true}
			case "unknown-hash-not-cups":
				wire.override[hashError] = bnbReserveWireReply{code: -32005}
			case "budget-exhausted":
				wire.limit = 7
			}
			rpc := newHTTPRPC(bnbReserveWireFixtureURL, cooldownTransport(wire.roundTrip))
			c, err := NewGrossDirectVerifier(rpc, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err = bnbReserveQualificationFixture(ctx, c, wire, now, initial, first, second, payment["hash"].(string))
			if !errors.Is(err, x.want) || wire.starts > wire.limit || wire.starts > bnbReserveWireFixtureLimit {
				t.Fatalf("qualification result=%v, want=%v, starts=%d/%d", err, x.want, wire.starts, wire.limit)
			}
			switch x.name {
			case "exact":
				if wire.starts != 16 {
					t.Fatalf("lost an exact qualification read: %d", wire.starts)
				}
			case "http429":
				_, err := c.Bound(ctx)
				if !errors.Is(err, ErrRateCooldown) || wire.starts != 1 {
					t.Fatalf("cooldown admitted a wire retry: %d %v", wire.starts, err)
				}
			case "json-only-cups":
				if errors.Is(err, ErrRateLimited) || errors.Is(err, ErrRateCooldown) || wire.starts != 1 {
					t.Fatalf("generic quota failure misclassified or retried: %d %v", wire.starts, err)
				}
			case "budget-exhausted":
				if wire.starts != wire.limit {
					t.Fatalf("budget stop did not exercise the boundary: %d/%d", wire.starts, wire.limit)
				}
			}
			t.Logf("wire starts=%d (limit %d)", wire.starts, wire.limit)
		})
	}
}

// Even a future fixture with a larger instance limit cannot remove the absolute
// ceiling. This performs synthetic starts only, never a provider stress test.
func TestBNBReserveArchiveQualificationFixtureHardCeiling(t *testing.T) {
	wire := &bnbReserveQualificationWire{limit: bnbReserveWireFixtureLimit + 1,
		replies: map[string]json.RawMessage{key("eth_chainId"): asJSON("0x38")}}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := bnbReserveFixtureHashBody(cancelled, wire, digest(100)); !errors.Is(err, context.Canceled) || wire.starts != 0 {
		t.Fatalf("cancelled auxiliary call reached the wire: %d %v", wire.starts, err)
	}
	c := NewVerifier(newHTTPRPC(bnbReserveWireFixtureURL, cooldownTransport(wire.roundTrip)))
	for i := 0; i < bnbReserveWireFixtureLimit; i++ {
		if _, err := c.call(t.Context(), "eth_chainId"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.call(t.Context(), "eth_chainId"); !errors.Is(err, ErrUnavailable) || wire.starts != bnbReserveWireFixtureLimit {
		t.Fatalf("absolute budget did not stop at %d: starts=%d error=%v", bnbReserveWireFixtureLimit, wire.starts, err)
	}
}
