package ethnative

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

type currentDelegatedHeads struct {
	pins  map[int64]ethsource.Header
	heads ethsource.Heads
}

func (p currentDelegatedHeads) Header(_ context.Context, n int64) (ethsource.Header, error) {
	x, ok := p.pins[n]
	if !ok {
		return ethsource.Header{}, ethsource.ErrEvidence
	}
	return x, nil
}
func (p currentDelegatedHeads) Heads(context.Context) (ethsource.Heads, error) { return p.heads, nil }
func (currentDelegatedHeads) Close()                                           {}

func TestCurrentDelegationRequiresFreshConfirmedNumberedAddress(t *testing.T) {
	f := newFixture(t, 1)
	h := ethsource.Header{Height: 4, Hash: word(4), Time: time.Now().Unix()}
	hs := currentDelegatedHeads{pins: map[int64]ethsource.Header{4: h}}
	f.c.source = hs
	code := "0xef0100" + strings.Repeat("b", 40)
	gotCode := code
	f.override = func(m string, p []json.RawMessage, id int) (string, bool) {
		if m != "eth_getCode" {
			t.Fatalf("unexpected code RPC %s", m)
		}
		if len(p) != 2 || string(p[0]) != `"`+walletA+`"` || string(p[1]) != `"0x4"` {
			t.Fatalf("mistargeted recipient RPC %v", p)
		}
		return string(wire(id, gotCode)), true
	}
	if p, e := f.c.CurrentDelegation(context.Background(), walletA, h); p != code || e != nil {
		t.Fatal("consistent delegation", p, e)
	}
	gotCode = "0x"
	if p, e := f.c.CurrentDelegation(context.Background(), walletA, h); p != "" || e != nil {
		t.Fatal("ordinary address should be unsupported", p, e)
	}
	gotCode = "0xEF0100" + strings.Repeat("b", 40)
	if _, e := f.c.CurrentDelegation(context.Background(), walletA, h); !errors.Is(e, ethsource.ErrEvidence) {
		t.Fatal("invalid code was trusted", e)
	}
	gotCode = code
	badHash := h
	badHash.Hash = word(9)
	hs.pins[4] = badHash
	if _, e := f.c.CurrentDelegation(context.Background(), walletA, h); !errors.Is(e, ethsource.ErrEvidence) {
		t.Fatal("changed latest anchor", e)
	}
}

func TestQualifyDelegatedSourceRequiresRealAmountOnBothSurfaces(t *testing.T) {
	for _, mode := range []string{"qualified", "trace unavailable", "wrong balance", "wrong amount", "missing transaction"} {
		t.Run(mode, func(t *testing.T) {
			discovery := newFixture(t, 1)
			tracer := newFixture(t, 1)
			now := time.Now().Unix()
			h2 := ethsource.Header{Height: 2, Hash: word(2), Time: now - 20}
			h3 := ethsource.Header{Height: 3, Hash: word(3), Time: now - 10}
			h4 := ethsource.Header{Height: 4, Hash: word(4), Time: now}
			canon := currentDelegatedHeads{map[int64]ethsource.Header{2: h2, 3: h3, 4: h4}, ethsource.Heads{Latest: h4, Finalized: h4}}
			discovery.c.source = canon
			tracer.c.source = canon
			tracer.c.pin.Store(nil)
			x := discovery.add(3, walletA, 2)
			discovery.block[3]["timestamp"] = numeric(h3.Time)
			discovery.mutateTx(3, 0, func(tx map[string]any) { tx["value"] = "0x5dc"; tx["gas"] = "0x5dc0" })
			tracer.rc[x] = discovery.rc[x]
			tracer.rc[x]["gasUsed"] = "0x59d8"
			fee := "0x" + strings.Repeat("e", 40)
			code := "0xef0100" + strings.Repeat("b", 40)
			tracer.override = func(m string, p []json.RawMessage, id int) (string, bool) {
				switch m {
				case "eth_getBlockByNumber":
					return string(wire(id, map[string]any{"number": "0x3", "timestamp": numeric(h3.Time), "hash": h3.Hash, "miner": fee})), true
				case "debug_traceTransaction":
					if mode == "trace unavailable" {
						return `{"jsonrpc":"2.0","id":1,"error":{"code":-32601}}`, true
					}
					post := "0x7d0"
					if mode == "wrong balance" {
						post = "0x7cf"
					}
					out := map[string]any{
						"pre":  map[string]any{walletA: map[string]any{"code": code, "balance": "0x1f4"}},
						"post": map[string]any{walletA: map[string]any{"balance": post}},
					}
					return string(wire(id, out)), true
				}
				return "", false
			}
			ctl := DelegatedProofControl{Anchor: h2, TxID: x, Recipient: walletA, PinnedCode: code, RawWei: "1500"}
			if mode == "wrong amount" {
				ctl.RawWei = "1499"
			}
			if mode == "missing transaction" {
				ctl.TxID = word(901)
			}
			e := QualifyDelegatedSource(context.Background(), discovery.c, tracer.c, ctl)
			if (e == nil) != (mode == "qualified") {
				t.Fatalf("wrong qualification result: %v", e)
			}
			if len(discovery.receipts) != 0 {
				t.Fatal("discovery leaked into delegated proof path")
			}
		})
	}
}
