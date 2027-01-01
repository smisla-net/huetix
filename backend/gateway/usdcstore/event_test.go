package usdcstore

import (
	"math/big"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestUSDCEventBoundary(t *testing.T) {
	addr, from := "0x"+strings.Repeat("1", 40), "0x"+strings.Repeat("0", 40)
	hash := "0x" + strings.Repeat("a", 64)
	old := scanner.Cursor{Recipient: addr, Height: 99, Hash: "0x" + strings.Repeat("9", 64)}
	end := scanner.Header{Height: 100, Hash: hash, Time: 123}
	data := "0x" + strings.Repeat("f", 64)
	value, _ := new(big.Int).SetString(data[2:], 16)
	valid := scanner.Event{ChainID: 56, Contract: Contract, BlockHeight: end.Height, BlockHash: end.Hash, BlockTime: end.Time,
		From: from, Recipient: addr, Topics: []string{scanner.Transfer, topicAccount(from), topicAccount(addr)}, Data: data, RawAmount: value.String(),
		TxHash: "0x" + strings.Repeat("b", 64), Ordinal: 3, GlobalIndex: 57}
	k, err := eventKey(valid, old, end)
	if err != nil || k != (settlement.Key{ChainID: 56, TxHash: valid.TxHash, Ordinal: 3}) {
		t.Fatalf("uint256 or absolute receipt ordinal changed: %+v %v", k, err)
	}
	for name, mutate := range map[string]func(*scanner.Event){
		"wrong contract":       func(e *scanner.Event) { e.Contract = scanner.USDT },
		"unbound receiver":     func(e *scanner.Event) { e.Recipient = from },
		"out of range":         func(e *scanner.Event) { e.BlockHeight = old.Height },
		"wrong end time":       func(e *scanner.Event) { e.BlockTime-- },
		"wrong end hash":       func(e *scanner.Event) { e.BlockHash = old.Hash },
		"missing third topic":  func(e *scanner.Event) { e.Topics = e.Topics[:2] },
		"removed amount bits":  func(e *scanner.Event) { e.Data = "0x0" + e.Data[3:] },
		"noncanonical amount":  func(e *scanner.Event) { e.RawAmount = "0" + e.RawAmount },
		"overflow receipt key": func(e *scanner.Event) { e.Ordinal = 1 << 32 },
	} {
		t.Run(name, func(t *testing.T) {
			ev := valid
			mutate(&ev)
			if _, err := eventKey(ev, old, end); err == nil {
				t.Fatal("accepted malformed or mismatched receiving observation")
			}
		})
	}
}
