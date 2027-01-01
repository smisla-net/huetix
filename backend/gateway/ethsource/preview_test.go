package ethsource

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Use the same complete, ordered receipt fixture as Scan; its two genuine
// sibling transfers belong to different token/recipient pairs. Latest is never
// a proof that may be reused by the settlement reader.
func TestBuyerObservationsRequireCoherentMinedEvidence(t *testing.T) {
	for _, tc := range []string{"two tokens", "wrong chain", "reverted", "removed", "latest replaced", "receipt wrong height", "stale tip", "already finalized", "false finalized pin", "over budget"} {
		t.Run(tc, func(t *testing.T) {
			f := initial(t)
			if tc == "reverted" {
				f.rc.Status = "0x0"
			}
			if tc == "removed" {
				f.logs[1].Removed = json.RawMessage("true")
			}
			if tc == "receipt wrong height" {
				f.rc.BlockNumber = "0x1"
			}
			if tc == "stale tip" {
				f.base -= 600
			}
			if tc == "over budget" {
				f.logs = nil
				for i := 0; i < 9; i++ {
					l := f.rc.Logs[1]
					l.TransactionIndex = tag(int64(i))
					l.LogIndex = tag(int64(i))
					l.TransactionHash = hash(100 + i)
					f.logs = append(f.logs, l)
				}
			}
			f.override = func(m string, p []json.RawMessage) (int, string, bool) {
				reply := func(v any) (int, string, bool) {
					raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": v})
					return 200, string(raw), true
				}
				if m == "eth_getLogs" {
					var q struct{ FromBlock, ToBlock string }
					if json.Unmarshal(p[0], &q) != nil || q.ToBlock != "0x3" {
						t.Fatal("preview range", q)
					}
					if tc == "already finalized" {
						if q.FromBlock != "0x3" {
							t.Fatal("already-finalized range", q)
						}
						return reply([]wireLog{})
					}
					if q.FromBlock != "0x2" {
						t.Fatal("finalized floor not respected", q)
					}
					return reply(f.logs)
				}
				if m == "eth_chainId" && tc == "wrong chain" {
					return reply("0x38")
				}
				if m == "eth_getBlockByNumber" && string(p[0]) == `"finalized"` {
					h := f.header(1)
					if tc == "already finalized" {
						h = f.header(2)
					}
					if tc == "false finalized pin" {
						h.Hash = hash(404)
					}
					return reply(map[string]string{"number": tag(h.Height), "hash": h.Hash, "timestamp": tag(h.Time)})
				}
				if m == "eth_getBlockByNumber" && (string(p[0]) == `"latest"` || tc == "latest replaced" && string(p[0]) == `"0x3"`) {
					h := f.header(3)
					if string(p[0]) != `"latest"` {
						h.Hash = hash(909)
					}
					return reply(map[string]string{"number": tag(h.Height), "hash": h.Hash, "timestamp": tag(h.Time)})
				}
				return 0, "", false
			}
			got, err := f.client.ObserveRecent(t.Context(), 0, f.scopes)
			if f.client.proven.Load() != nil {
				t.Fatal("unfinalized pin contaminated settlement")
			}
			if tc == "two tokens" {
				if err != nil || len(got) != 2 || got[0] != (Observation{USDT, a, "110000", 2, f.header(2).Time}) || got[1] != (Observation{USDC, b, "110000", 2, f.header(2).Time}) || f.counts["eth_getTransactionReceipt"] != 1 {
					t.Fatal(got, err, f.counts)
				}
			} else if tc == "already finalized" {
				if err != nil || len(got) != 0 {
					t.Fatal("network-confirming after finality", got, err)
				}
			} else if err == nil || len(got) != 0 {
				t.Fatal("invalid evidence", got, err)
			}
			if tc == "over budget" && (!errors.Is(err, ErrRangeLimit) || f.counts["eth_getTransactionReceipt"] != 0) {
				t.Fatal("unbounded preview RPCs", err, f.counts)
			}
		})
	}
}

// Reproduce the DEV provider limit: while an old B invoice's fence is far
// behind, a fresh A payment must still be found in a single valid request.
// A recent finalized boundary or younger fence narrows that window further.
func TestOldFenceCannotSuppressYoungerBuyerOnHundredBlockProvider(t *testing.T) {
	for _, tc := range []struct {
		name               string
		floor, final, from int64
	}{{"old B and new A", 4, 95, 121}, {"finalized narrows", 4, 202, 203}, {"invoice fence narrows", 210, 202, 211}} {
		t.Run(tc.name, func(t *testing.T) {
			f := initial(t)
			f.base = time.Now().Unix() - 440
			moved := f.rc.Logs[1]
			moved.BlockNumber = tag(219)
			moved.BlockHash = hash(219)
			f.logs = []wireLog{moved}
			f.rc.BlockNumber = moved.BlockNumber
			f.rc.BlockHash = moved.BlockHash
			f.rc.Logs = []wireLog{moved}
			var gates []string
			queries := 0
			f.override = func(m string, p []json.RawMessage) (int, string, bool) {
				send := func(v any) (int, string, bool) {
					raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": v})
					return 200, string(raw), true
				}
				if m == "eth_getBlockByNumber" {
					var arg string
					json.Unmarshal(p[0], &arg)
					gates = append(gates, arg)
					var n int64
					switch arg {
					case "latest":
						n = 220
					case "finalized":
						n = tc.final
					default:
						return 0, "", false
					}
					h := f.header(int(n))
					return send(map[string]string{"number": tag(n), "hash": h.Hash, "timestamp": tag(h.Time)})
				}
				if m == "eth_getLogs" {
					queries++
					var q struct {
						FromBlock, ToBlock string
						Address            []string
						Topics             []json.RawMessage
					}
					if json.Unmarshal(p[0], &q) != nil || len(q.Address) != 2 || len(q.Topics) != 3 {
						t.Fatal("scopes missing", q)
					}
					lo, _ := quantity(q.FromBlock)
					hi, _ := quantity(q.ToBlock)
					if hi-lo+1 > 100 {
						return 400, `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"range limit"}}`, true
					}
					if lo != tc.from || hi != 220 {
						t.Fatal("unexpected logs range", lo, hi, tc.from)
					}
					return send(f.logs)
				}
				return 0, "", false
			}
			obs, e := f.client.ObserveRecent(t.Context(), tc.floor, f.scopes)
			if e != nil || queries != 1 || len(obs) != 1 || obs[0] != (Observation{USDT, a, "110000", 219, f.header(219).Time}) || f.counts["eth_getTransactionReceipt"] != 1 || gates[len(gates)-1] != tag(220) {
				t.Fatal(obs, e, gates)
			}
		})
	}
}
