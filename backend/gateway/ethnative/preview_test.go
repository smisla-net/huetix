package ethnative

import (
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"strings"
	"testing"
)

func TestBuyerBlockIsBoundedAndNonfinancial(t *testing.T) {
	for _, name := range []string{"one exact", "receipt limit", "block size", "wrong receipt block", "wrong parent", "tip changed", "wrong recipient", "unsupported padded gas", "reverted"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1)
			id := f.add(3, walletA, 2)
			scopes := []string{walletA}
			switch name {
			case "receipt limit":
				f.add(3, walletA, 2)
				f.add(3, walletA, 2)
			case "block size":
				f.block[3]["padding"] = strings.Repeat("x", 1<<20)
			case "wrong receipt block":
				f.rc[id]["blockHash"] = word(100)
			case "wrong parent":
				f.block[3]["parentHash"] = word(999)
			case "tip changed":
				h := header(3)
				h.Hash = word(999)
				f.c.source = headsReader{h}
			case "unsupported padded gas":
				f.mutateTx(3, 0, func(v map[string]any) { v["gas"] = "0x7000" })
			case "wrong recipient":
				scopes = []string{walletB}
			case "reverted":
				f.rc[id]["status"] = "0x0"
			}
			prior := f.c.pin.Load()
			obs, err := f.c.BuyerBlock(t.Context(), header(3), scopes)
			if prior != f.c.pin.Load() || f.full[3] != 1 {
				t.Fatal("changed financial proof or duplicated block", f.full)
			}
			switch name {
			case "one exact":
				if err != nil || len(obs) != 1 || obs[0].Recipient != walletA || obs[0].Raw != "94522879687365475552814062743484560" {
					t.Fatal(obs, err)
				}
			case "wrong recipient", "unsupported padded gas", "reverted":
				if err != nil || len(obs) != 0 {
					t.Fatal(obs, err)
				}
			case "receipt limit", "block size":
				if !errors.Is(err, ethsource.ErrRangeLimit) || len(f.receipts) != 0 {
					t.Fatal(err, f.receipts)
				}
			default:
				if err == nil || len(obs) > 0 {
					t.Fatal("unverified evidence", obs, err)
				}
			}
		})
	}
}
