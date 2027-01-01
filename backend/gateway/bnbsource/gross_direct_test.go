package bnbsource

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func grossRow(kind uint64) map[string]any {
	row := transaction(0, ordinaryFrom, watchedA, "0x10000000000000001", "0x")
	row["gas"], row["type"], row["v"] = "0x5208", numberedTag(kind), "0x93"
	if kind == 2 {
		row["v"], row["yParity"], row["accessList"] = "0x1", "0x1", []any{}
	}
	return row
}

func grossReceipt(row map[string]any) map[string]any {
	rc := receipt(row, "0x1", "0x5208")
	rc["type"] = row["type"]
	return rc
}

func TestGrossDirectOldAndNewProfilesStaySeparate(t *testing.T) {
	for _, kind := range []uint64{0, 2} {
		t.Run(numberedTag(kind), func(t *testing.T) {
			row := grossRow(kind)
			if kind == 0 {
				delete(row, "chainId") // EIP-155 v carries chain 56 independently.
			}
			f := newFixture(t, header102, row)
			f.set(grossReceipt(row), "eth_getTransactionReceipt", row["hash"])
			c, err := NewGrossDirectVerifier(f, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			got, err := verifyOne(t, c, watchedA)
			if err != nil || got.Header != header101 || got.Transactions != 1 || len(got.Events) != 1 {
				t.Fatalf("gross coverage: %+v %v", got, err)
			}
			want := Event{ChainID: 56, Method: "bsc.bnb", TxHash: row["hash"].(string), BlockHash: header101.Hash,
				Height: 101, Timestamp: header101.Timestamp, Sender: ordinaryFrom, Recipient: watchedA, RawAmount: "18446744073709551617"}
			if got.Events[0] != want {
				t.Fatal(got.Events)
			}
			calls := f.recorded()
			if len(calls) != 6 || strings.Contains(strings.Join(calls, " "), "eth_getCode") {
				t.Fatal("gross path must make no inclusion/parent code request", calls)
			}
		})
	}
	// A legacy original source obligation still uses both historical reads;
	// the new transaction fields (gas/type) are not requirements for it.
	row := transaction(0, ordinaryFrom, watchedA, "0x1", "0x")
	f := newFixture(t, header102, row)
	f.setReceipt(row, "0x1", "0x5208")
	f.eoa(watchedA)
	got, err := verifyOne(t, NewVerifier(f), watchedA)
	if err != nil || len(got.Events) != 1 || len(f.recorded()) != 8 {
		t.Fatal("original historical profile changed", got, err)
	}
}

func TestGrossDirectUnsupportedTransfersDoNotPay(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"access-list transaction": func(m map[string]any) { m["type"] = "0x1" },
		"blob transaction":        func(m map[string]any) { m["type"] = "0x3" },
		"delegation transaction":  func(m map[string]any) { m["type"] = "0x4" },
		"nonempty access":         func(m map[string]any) { m["accessList"] = []any{map[string]any{}} },
		"nonempty auth":           func(m map[string]any) { m["authorizationList"] = []any{map[string]any{}} },
		"greater signed gas":      func(m map[string]any) { m["gas"] = "0x5209" },
		"unprotected legacy":      func(m map[string]any) { m["type"], m["v"] = "0x0", "0x1b" },
		"token or smart call":     func(m map[string]any) { m["input"] = "0xa9059cbb" },
		"self":                    func(m map[string]any) { m["from"] = watchedA },
		"from precompile":         func(m map[string]any) { m["from"] = "0x0000000000000000000000000000000000000001" },
		"from system":             func(m map[string]any) { m["from"] = "0xfffffffffffffffffffffffffffffffffffffffe" },
		"from WBNB":               func(m map[string]any) { m["from"] = wrappedBNB },
		"WBNB destination":        func(m map[string]any) { m["to"] = wrappedBNB },
		"internal not discovered": func(m map[string]any) { m["to"] = neighbor },
		"creation":                func(m map[string]any) { m["to"] = nil },
		"zero wei":                func(m map[string]any) { m["value"] = "0x0" },
	} {
		t.Run(name, func(t *testing.T) {
			row := grossRow(2)
			mutate(row)
			f := newFixture(t, header102, row)
			c, err := NewGrossDirectVerifier(f, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			got, err := verifyOne(t, c, watchedA)
			if err != nil || got.Header != header101 || got.Transactions != 1 || len(got.Events) != 0 || len(f.recorded()) != 5 {
				t.Fatal("unsupported activity must never pay or read receipts", got, err, f.recorded())
			}
		})
	}
}

func TestGrossDirectMalformedEvidenceDeniesEntireBlock(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"missing gas":         func(m map[string]any) { delete(m, "gas") },
		"missing type":        func(m map[string]any) { delete(m, "type") },
		"missing chain":       func(m map[string]any) { delete(m, "chainId") },
		"wrong chain":         func(m map[string]any) { m["chainId"] = "0x1" },
		"missing access":      func(m map[string]any) { delete(m, "accessList") },
		"null access":         func(m map[string]any) { m["accessList"] = nil },
		"bad auth list":       func(m map[string]any) { m["authorizationList"] = "[]" },
		"bad legacy chain":    func(m map[string]any) { m["type"], m["v"] = "0x0", "0x26" },
		"parity disagreement": func(m map[string]any) { m["yParity"] = "0x0" },
		"wrong tx index":      func(m map[string]any) { m["transactionIndex"] = "0x1" },
		"wrong tx block hash": func(m map[string]any) { m["blockHash"] = header102.Hash },
	} {
		t.Run(name, func(t *testing.T) {
			row := grossRow(2)
			mutate(row)
			f := newFixture(t, header102, row)
			c, err := NewGrossDirectVerifier(f, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			got, err := verifyOne(t, c, watchedA)
			expectNoBlock(t, got, err, ErrEvidence)
			if len(f.recorded()) != 5 {
				t.Fatal("malformed block reached receipt", f.recorded())
			}
		})
	}

	for name, mutate := range map[string]func(map[string]any){
		"wrong type":      func(m map[string]any) { m["type"] = "0x0" },
		"missing type":    func(m map[string]any) { delete(m, "type") },
		"wrong tx hash":   func(m map[string]any) { m["transactionHash"] = digest(999) },
		"wrong block":     func(m map[string]any) { m["blockHash"] = header102.Hash },
		"wrong height":    func(m map[string]any) { m["blockNumber"] = "0x66" },
		"wrong index":     func(m map[string]any) { m["transactionIndex"] = "0x1" },
		"wrong sender":    func(m map[string]any) { m["from"] = neighbor },
		"wrong recipient": func(m map[string]any) { m["to"] = neighbor },
		"wrong gas":       func(m map[string]any) { m["gasUsed"] = "0x5209" },
		"nonempty logs":   func(m map[string]any) { m["logs"] = []any{map[string]any{}} },
		"missing logs":    func(m map[string]any) { delete(m, "logs") },
		"created":         func(m map[string]any) { m["contractAddress"] = neighbor },
	} {
		t.Run("receipt "+name, func(t *testing.T) {
			row := grossRow(2)
			f := newFixture(t, header102, row)
			rc := grossReceipt(row)
			mutate(rc)
			f.set(rc, "eth_getTransactionReceipt", row["hash"])
			c, err := NewGrossDirectVerifier(f, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			got, err := verifyOne(t, c, watchedA)
			expectNoBlock(t, got, err, ErrEvidence)
		})
	}

	t.Run("status zero and complete same chain", func(t *testing.T) {
		row := grossRow(2)
		f := newFixture(t, header102, row)
		rc := grossReceipt(row)
		rc["status"] = "0x0"
		f.set(rc, "eth_getTransactionReceipt", row["hash"])
		c, _ := NewGrossDirectVerifier(f, watchedA)
		got, err := verifyOne(t, c, watchedA)
		if err != nil || got.Header != header101 || len(got.Events) != 0 {
			t.Fatal(got, err)
		}
		f.set("0x2", "eth_getBlockTransactionCountByHash", header101.Hash)
		got, err = verifyOne(t, c, watchedA)
		expectNoBlock(t, got, err, ErrEvidence)
	})
}

func TestGrossDirectRecipientEvidenceIsCurrentAndBound(t *testing.T) {
	ctx := context.Background()
	for _, special := range []string{wrappedBNB, "0x0000000000000000000000000000000000000001",
		"0xfffffffffffffffffffffffffffffffffffffffe", "0x0000f90827f1c53a10cb7a02335b175320002935"} {
		if c, err := NewGrossDirectVerifier(newFixture(t, header102), special); c != nil || !errors.Is(err, ErrEvidence) {
			t.Fatal("special recipient accepted", special, err)
		}
	}
	head := header102
	head.Timestamp = uint64(time.Now().Unix())
	f := newFixture(t, head)
	f.setCode(watchedA, head.Hash, "0x")
	c, err := NewGrossDirectVerifier(f, watchedA)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := c.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewGrossDirectVerifier(f, watchedA)
	if _, e := other.CheckGrossDirectRecipient(ctx, bound, watchedA); !errors.Is(e, ErrEvidence) {
		t.Fatal("boundary rebind", e)
	}
	if _, e := c.CheckGrossDirectRecipient(ctx, bound, watchedB); !errors.Is(e, ErrEvidence) {
		t.Fatal("recipient rebind", e)
	}
	for _, watch := range [][]string{{watchedA, watchedB}, {watchedB}} {
		b, e := c.ReadBlock(ctx, bound, anchor100, watch)
		expectNoBlock(t, b, e, ErrEvidence)
	}
	proof, err := c.CheckGrossDirectRecipient(ctx, bound, watchedA)
	if err != nil || proof.Head() != head || !proof.ValidFor(c, watchedA) || proof.ValidFor(other, watchedA) || proof.ValidFor(c, watchedB) ||
		proof.validAt(c, watchedA, proof.checkedAt.Add(grossRecipientLifetime+time.Second)) {
		t.Fatal("wrong evidence binding or expiry", err)
	}
	want := []string{key("eth_chainId"), key("eth_getBlockByNumber", "finalized", false), key("eth_getBlockByNumber", "0x66", false),
		key("eth_getCode", watchedA, map[string]any{"blockHash": head.Hash, "requireCanonical": true})}
	if !reflect.DeepEqual(f.recorded(), want) {
		t.Fatal("unexpected state query or fallback", f.recorded())
	}
	f.setCode(watchedA, head.Hash, "0xef0100"+neighbor[2:])
	if _, err = c.CheckGrossDirectRecipient(ctx, bound, watchedA); !errors.Is(err, ErrEvidence) {
		t.Fatal("code at current pin was accepted", err)
	}

	stale := newFixture(t, header102)
	cold, _ := NewGrossDirectVerifier(stale, watchedA)
	staleBound, err := cold.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cold.CheckGrossDirectRecipient(ctx, staleBound, watchedA); !errors.Is(err, ErrUnavailable) || len(stale.recorded()) != 3 {
		t.Fatal("stale boundary authorized a state request", err, stale.recorded())
	}
}
