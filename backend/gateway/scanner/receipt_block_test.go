package scanner

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorkspaceReceiptBlock(t *testing.T) {
	for _, tc := range []struct {
		name           string
		blocks, single int32
		success        bool
	}{
		{"normal", 0, 2, true},
		{"usdt", 1, 2, true},
		{"usdc", 1, 2, true},
		{"legacy", 0, 1, false},
		{"missing-result", 0, 1, false},
		{"error-and-result", 0, 1, false},
		{"wrong-id", 0, 1, false},
		{"unavailable", 0, 1, false},
		{"retried-null", 0, 2, false},
		{"wrong-receipt", 0, 1, false},
		{"wrong-block", 1, 1, false},
		{"wrong-number", 1, 1, false},
		{"wrong-order", 1, 1, false},
		{"duplicate", 1, 1, false},
		{"missing-target", 1, 1, false},
		{"wrong-target", 1, 1, false},
		{"conflicting-transfer", 1, 1, false},
		{"failed-status", 1, 1, false},
		{"too-large", 1, 1, false},
		{"throttle", 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, token := USDTOnly, USDT
			if tc.name == "usdc" {
				scope, token = USDCOnly, USDC
			}
			h := hd(11)
			extra, first, second := logAt(11, 0, b), logAt(11, 1, a), logAt(11, 2, a)
			extra.Address = otherToken
			extra.TxIndex, first.TxIndex, second.TxIndex = "0x0", "0x0", "0x1"
			first.Address, second.Address = token, token
			second.Tx = "0x" + strings.Repeat("9", 64)
			list := []Receipt{
				{Tx: first.Tx, BlockHash: h.Hash, Number: "0xb", TxIndex: "0x0", Status: "0x1", Logs: []Log{extra, first}},
				{Tx: second.Tx, BlockHash: h.Hash, Number: "0xb", TxIndex: "0x1", Status: "0x1", Logs: []Log{second}},
			}
			var single, blocks atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var q struct {
					Method string
					Params []json.RawMessage
				}
				if json.NewDecoder(r.Body).Decode(&q) != nil || len(q.Params) == 0 {
					t.Error("request")
					return
				}
				var result any
				switch q.Method {
				case "eth_getBlockByNumber":
					header := h
					if string(q.Params[0]) == `"0xa"` {
						header = hd(10)
					}
					result = rpcHeaderFields{Number: hexQ(header.Height), Hash: header.Hash, Timestamp: hexQ(header.Time)}
				case "eth_getLogs":
					result = []Log{second, first}
				case "eth_getTransactionReceipt":
					n := single.Add(1)
					switch tc.name {
					case "normal":
						result = list[0]
						if string(q.Params[0]) == `"`+second.Tx+`"` {
							result = list[1]
						}
					case "missing-result":
						fmt.Fprint(w, `{"jsonrpc":"2.0","id":1}`)
						return
					case "error-and-result":
						fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":null,"error":null}`)
						return
					case "wrong-id":
						fmt.Fprint(w, `{"jsonrpc":"2.0","id":2,"result":null}`)
						return
					case "unavailable":
						w.WriteHeader(429)
						return
					case "retried-null":
						if n == 1 {
							w.WriteHeader(503)
							return
						}
					case "wrong-receipt":
						result = Receipt{Tx: txh, Status: "0x0"}
					}
				case "eth_getBlockReceipts":
					blocks.Add(1)
					if len(q.Params) != 1 || string(q.Params[0]) != `"0xb"` {
						t.Error("unexpected receipt range")
					}
					switch tc.name {
					case "wrong-block":
						list[0].BlockHash = hd(12).Hash
					case "wrong-number":
						list[1].Number = "0xa"
					case "wrong-order":
						list[0], list[1] = list[1], list[0]
					case "duplicate":
						list[1].Tx = list[0].Tx
					case "missing-target":
						list = nil
					case "wrong-target":
						list[0].Tx, list[1].Tx = hd(17).Hash, hd(18).Hash
					case "conflicting-transfer":
						list[0].Logs[1].Data = hd(17).Hash
						list[1].Logs[0].Data = hd(18).Hash
					case "failed-status":
						list[0].Status, list[1].Status = "0x0", "0x0"
					case "too-large":
						result = strings.Repeat("x", maxBody)
						_ = json.NewEncoder(w).Encode(result)
						return
					case "throttle":
						w.Header().Set("Retry-After", "7")
						w.WriteHeader(429)
						return
					}
					result = list
				default:
					t.Error("unexpected request", q.Method)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
			}))
			defer srv.Close()
			rpc, err := NewHTTP(srv.URL, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer rpc.Close()
			rpc.workspace = tc.name != "legacy"
			m := &scopedMem{mem: &mem{cur: []Cursor{{a, 10, hd(10).Hash}}}, scope: scope}
			scan := &Scanner{MaxBlocks: 64, GroupSize: 16, TokenScope: scope}
			ok, err := runPinnedRange(t.Context(), scan, rpc, h, m, PinnedPass{})
			if (err == nil) != tc.success || ok != tc.success || single.Load() != tc.single || blocks.Load() != tc.blocks {
				t.Fatalf("advance=%t err=%v single=%d blocks=%d", ok, err, single.Load(), blocks.Load())
			}
			if !tc.success {
				var cooldown *rpcCooldownError
				if tc.name == "throttle" && !errors.As(err, &cooldown) {
					t.Fatal("lost cooldown")
				}
				if m.commits != 0 || m.cur[0].Height != 10 || len(m.evs) != 0 {
					t.Fatal("advanced through an unverified block")
				}
				return
			}
			if m.commits != 1 || m.cur[0].Height != 11 || len(m.evs) != 2 || m.evs[0].Ordinal != 1 || m.evs[1].Ordinal != 0 ||
				m.evs[0].TxHash != first.Tx || m.evs[1].TxHash != second.Tx || m.evs[1].Contract != token || m.evs[0].RawAmount != "123" {
				t.Fatal("receipt identity, ordinals, raw amount or coverage changed")
			}
		})
	}
}
