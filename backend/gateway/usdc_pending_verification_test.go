package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

func TestUSDCPendingRequiresExactColdReceivingProof(t *testing.T) {
	for _, variant := range []string{"exact", "wrong-chain", "anchor-hash", "numbered-head", "receipt-ordinal",
		"wrong-token", "wrong-recipient", "body", "failed", "missing"} {
		t.Run(variant, func(t *testing.T) {
			raw := func(c string) string { return "0x" + strings.Repeat(c, 64) }
			a := "0x" + strings.Repeat("a", 40)
			from := "0x" + strings.Repeat("d", 40)
			topic := func(a string) string { return "0x" + strings.Repeat("0", 24) + a[2:] }
			stamp := uint64(time.Now().Unix()) - 10
			e := scanner.Event{ChainID: 56, TxHash: raw("1"), Contract: scanner.USDC, From: from, Recipient: a, BlockHeight: 100,
				BlockHash: raw("a"), BlockTime: stamp, TxIndex: 2, Ordinal: 1, GlobalIndex: 6, Data: "0x" + strings.Repeat("0", 63) + "1",
				Topics: []string{scanner.Transfer, topic(from), topic(a)}, RawAmount: "1"}
			anchor := scanner.Header{Height: 101, Hash: raw("b"), Time: stamp + 1}
			head := scanner.Header{Height: 102, Hash: raw("c"), Time: stamp + 2}
			l := scanner.Log{Address: e.Contract, Topics: e.Topics, Data: e.Data, Tx: e.TxHash, BlockHash: e.BlockHash,
				Number: sourceQuantity(e.BlockHeight), TxIndex: sourceQuantity(e.TxIndex), Index: sourceQuantity(e.GlobalIndex)}
			other := l
			other.Address, other.Index = scanner.USDT, "0x5"
			receipt := scanner.Receipt{Tx: e.TxHash, BlockHash: e.BlockHash, Number: l.Number, TxIndex: l.TxIndex,
				Status: "0x1", Logs: []scanner.Log{other, l}}
			switch variant {
			case "receipt-ordinal":
				e.Ordinal = 0 // valid receipt contains another token at this ordinal
			case "wrong-token":
				receipt.Logs[1].Address = scanner.USDT
			case "wrong-recipient":
				receipt.Logs[1].Topics = []string{e.Topics[0], e.Topics[1], topic(from)}
			case "body":
				receipt.Logs[1].Data = raw("2")
			case "failed":
				receipt.Status = "0x0"
			case "missing":
				receipt.Logs = nil
			}
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				var q struct {
					ID     json.RawMessage   `json:"id"`
					Method string            `json:"method"`
					Params []json.RawMessage `json:"params"`
				}
				if json.NewDecoder(r.Body).Decode(&q) != nil {
					t.Error("invalid fixture request")
					w.WriteHeader(400)
					return
				}
				var out any
				switch q.Method {
				case "eth_chainId":
					out = "0x38"
					if variant == "wrong-chain" {
						out = "0x1"
					}
				case "eth_getBlockByNumber":
					h := head
					switch string(q.Params[0]) {
					case `"0x64"`:
						h = scanner.Header{Height: e.BlockHeight, Hash: e.BlockHash, Time: e.BlockTime}
					case `"0x65"`:
						h = anchor
						if variant == "anchor-hash" {
							h.Hash = raw("e")
						}
					case `"0x66"`:
						if variant == "numbered-head" {
							h.Hash = raw("e")
						}
					case `"finalized"`:
					default:
						t.Error("used unexpected chain boundary", string(q.Params[0]))
					}
					out = map[string]string{"number": sourceQuantity(h.Height), "hash": h.Hash, "timestamp": sourceQuantity(h.Time)}
				case "eth_getTransactionReceipt":
					if string(q.Params[0]) != `"`+e.TxHash+`"` {
						t.Error("wrong exact transaction")
					}
					out = receipt
				default:
					t.Error("unexpected request on cold verifier", q.Method)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": out})
			}))
			defer srv.Close()
			source, err := scanner.NewHTTP(srv.URL, 64)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			err = validateUSDCPending(t.Context(), source, usdcstore.PendingEvidence{Event: e, Anchor: anchor})
			if variant == "exact" {
				if err != nil || count.Load() != 6 {
					t.Fatal("exact pinned proof or read budget failed", count.Load(), err)
				}
			} else if err == nil {
				t.Fatal("noncanonical pending event accepted", variant)
			}
		})
	}
}
