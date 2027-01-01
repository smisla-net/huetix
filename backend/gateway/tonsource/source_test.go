package tonsource

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ta "github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const headLT uint64 = 9007199254741100
const testMemo = "48391726"

var fixtureClock = time.Unix(1796310000, 0).UTC()

func digest(n byte) [32]byte   { var b [32]byte; b[31] = n; return b }
func hashString(n byte) string { b := digest(n); return base64.StdEncoding.EncodeToString(b[:]) }
func fixtureAddress(t *testing.T) Address {
	t.Helper()
	a, e := ParseAddress("0:" + strings.Repeat("ab", 32))
	if e != nil {
		t.Fatal(e)
	}
	return a
}
func validBOC(memo string, snake bool) *cell.Cell {
	b := cell.BeginCell().MustStoreUInt(0, 32)
	if !snake {
		return b.MustStoreSlice([]byte(memo), uint(len(memo))*8).EndCell()
	}
	p := len(memo) / 2
	tail := cell.BeginCell().MustStoreSlice([]byte(memo[p:]), uint(len(memo)-p)*8).EndCell()
	return b.MustStoreSlice([]byte(memo[:p]), uint(p)*8).MustStoreRef(tail).EndCell()
}
func withBody(row map[string]any, root *cell.Cell) {
	msg := row["in_msg"].(map[string]any)
	msg["message_content"] = map[string]any{"body": base64.StdEncoding.EncodeToString(root.ToBOC()), "hash": base64.StdEncoding.EncodeToString(root.Hash()), "decoded": nil}
}
func rowFor(a Address, lt uint64, num byte, prev uint64, prevNum byte, active bool) map[string]any {
	branch := map[string]any{"type": "ord", "aborted": true, "destroyed": false, "credit_ph": map[string]any{"credit": "999999000"},
		"compute_ph": map[string]any{"skipped": true, "reason": "no_state"}}
	row := map[string]any{"account": a.Raw(), "hash": hashString(num), "lt": strconv.FormatUint(lt, 10),
		"prev_trans_lt": strconv.FormatUint(prev, 10), "prev_trans_hash": hashString(prevNum), "now": fixtureClock.Unix() - 1,
		"mc_block_seqno": 320, "block_ref": map[string]any{"workchain": 0, "shard": "8000000000000000", "seqno": 1100},
		"emulated": false, "finality": "finalized", "orig_status": "nonexist", "end_status": "uninit", "description": branch,
		"in_msg":   map[string]any{"hash": hashString(num + 30), "source": "-1:" + strings.Repeat("03", 32), "destination": a.Raw(), "value": "1000000000", "bounce": false, "bounced": false},
		"out_msgs": []any{}}
	withBody(row, validBOC(testMemo, active))
	if active {
		s, e := wallet.GetStateInit(make([]byte, 32), wallet.V4R2, wallet.DefaultSubwallet)
		if e != nil {
			panic(e)
		}
		code := base64.StdEncoding.EncodeToString(s.Code.Hash())
		row["account_state_before"] = map[string]any{"code_hash": code}
		row["account_state_after"] = map[string]any{"code_hash": code}
		row["orig_status"] = "active"
		row["end_status"] = "active"
		branch["aborted"] = false
		branch["compute_ph"] = map[string]any{"skipped": false, "success": true, "exit_code": 1}
		branch["action"] = map[string]any{"valid": true, "success": true, "no_funds": false, "result_code": 0}
		row["in_msg"].(map[string]any)["bounce"] = true
	}
	return row
}
func wireBoundary() map[string]any {
	return map[string]any{"last": map[string]any{"global_id": -239, "gen_utime": strconv.FormatInt(fixtureClock.Unix(), 10),
		"workchain": -1, "shard": "8000000000000000", "seqno": 322, "root_hash": hashString(100)}}
}
func fixture(t *testing.T, profile string, pageSize int, fn http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	c, e := NewClient(Config{Endpoint: srv.URL + "/api/v3", Profile: profile, PageSize: pageSize})
	if e != nil {
		t.Fatal(e)
	}
	c.now = func() time.Time { return fixtureClock }
	t.Cleanup(c.Close)
	return c
}
func fallbackBound() Boundary {
	return Boundary{MCSeqno: 322, Time: fixtureClock, Profile: ProfileFinalized}
}
func TestLiveShapeEntryPointAndNativeBranches(t *testing.T) {
	a := fixtureAddress(t)
	for _, active := range []bool{true, false} {
		t.Run(fmt.Sprint(active), func(t *testing.T) {
			c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/masterchainInfo":
					_ = json.NewEncoder(w).Encode(wireBoundary())
				case "/api/v3/transactions":
					if q := r.URL.Query(); q.Get("account") != a.Raw() || q.Get("sort") != "desc" || q.Get("limit") != "1" || q.Has("offset") {
						t.Errorf("unexpected address filter %v", q)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"transactions": []any{rowFor(a, headLT, 10, headLT-2, 9, active)}})
				default:
					t.Error(r.URL.Path)
					w.WriteHeader(404)
				}
			})
			ctx := context.Background()
			bound, e := c.Boundary(ctx)
			if e != nil || bound.MCSeqno != 322 || bound.Profile != ProfileFinalized || bound.RootHash != digest(100) {
				t.Fatal(bound, e)
			}
			tx, exists, e := c.Head(ctx, a, bound)
			if e != nil || !exists || tx.Cursor.LT != headLT || tx.Prev.LT != headLT-2 || tx.SupportsNativeWallet() != active || tx.Inbound.Source[:3] != "-1:" {
				t.Fatal(tx, e)
			}
			observation, e := DecodeNative(tx, a, tx.SupportsNativeWallet())
			if e != nil || !observation.Eligible() || observation.RawAmount != "1000000000" || string(observation.Memo) != testMemo {
				t.Fatal(observation.Mode, observation.Review, e)
			}
		})
	}
}

func TestStableInclusivePaginationAndMissingPredecessor(t *testing.T) {
	a := fixtureAddress(t)
	t0, t1, t2, t3 := headLT, headLT-7, headLT-17, headLT-30
	stop := Cursor{LT: t3, Hash: digest(7)}
	requestCount := 0
	c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		q := r.URL.Query()
		if q.Has("offset") || q.Get("account") != a.Raw() {
			t.Errorf("wrong query %v", q)
		}
		var rows []any
		switch {
		case q.Get("lt") == strconv.FormatUint(t1, 10):
			if q.Get("hash") != hashString(9) || q.Get("limit") != "1" {
				t.Errorf("not exact predecessor %v", q)
			}
			rows = []any{rowFor(a, t1, 9, t2, 8, false)}
		case q.Get("end_lt") == strconv.FormatUint(t0, 10):
			if q.Get("start_lt") != strconv.FormatUint(t3, 10) || q.Get("limit") != "2" {
				t.Errorf("not bounded frozen range %v", q)
			}
			rows = []any{rowFor(a, t0, 10, t1, 9, false), rowFor(a, t2, 8, t3, 7, false)}
		case q.Get("end_lt") == strconv.FormatUint(t2, 10):
			rows = []any{rowFor(a, t2, 8, t3, 7, false), rowFor(a, t3, 7, 0, 0, false)}
		default:
			t.Errorf("unexpected request %v", q)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"transactions": rows})
	})
	ctx := context.Background()
	b := fallbackBound()
	b = c.bindBoundary(b)
	p, e := c.Page(ctx, a, b, Cursor{LT: t0, Hash: digest(10)}, stop)
	if e != nil || p.Reached || p.Next != (Cursor{LT: t2, Hash: digest(8)}) || len(p.Transactions) != 2 || p.Transactions[0].Cursor.LT != t1 || p.Transactions[1].Cursor.LT != t0 {
		t.Fatal(p, e)
	}
	p, e = c.Page(ctx, a, b, p.Next, stop)
	if e != nil || !p.Reached || p.Next != stop || len(p.Transactions) != 1 || p.Transactions[0].Cursor.LT != t2 || requestCount != 3 {
		t.Fatal(p, e, requestCount)
	}
}

func TestWireCannotPromoteMissingPendingNumericOrForeignEvidence(t *testing.T) {
	a := fixtureAddress(t)
	cases := []struct {
		name, profile string
		alter         func(map[string]any)
		want          error
	}{
		{"missing finality", ProfileFinalized, func(d map[string]any) { delete(d, "finality") }, ErrUnfinalized},
		{"missing named historical profile", ProfileIndexedMC, func(d map[string]any) { delete(d, "finality") }, nil},
		{"pending despite historical profile", ProfileIndexedMC, func(d map[string]any) { d["finality"] = "confirmed" }, ErrUnfinalized},
		{"generated numeric example", ProfileFinalized, func(d map[string]any) { d["finality"] = 2 }, ErrWire},
		{"explicit null", ProfileIndexedMC, func(d map[string]any) { d["finality"] = nil }, ErrWire},
		{"missing emulated flag", ProfileFinalized, func(d map[string]any) { delete(d, "emulated") }, ErrWire},
		{"emulated", ProfileFinalized, func(d map[string]any) { d["emulated"] = true }, ErrUnfinalized},
		{"outside boundary", ProfileFinalized, func(d map[string]any) { d["mc_block_seqno"] = 323 }, ErrUnfinalized},
		{"imprecise numeric lt", ProfileFinalized, func(d map[string]any) { d["lt"] = headLT }, ErrWire},
		{"past transaction belongs to wrong shard", ProfileFinalized, func(d map[string]any) { d["block_ref"].(map[string]any)["shard"] = "4000000000000000" }, ErrWire},
		{"nil out_msgs not proven empty", ProfileFinalized, func(d map[string]any) { d["out_msgs"] = nil }, ErrWire},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, tc.profile, 2, func(w http.ResponseWriter, r *http.Request) {
				x := rowFor(a, headLT, 10, headLT-2, 9, false)
				tc.alter(x)
				_ = json.NewEncoder(w).Encode(map[string]any{"transactions": []any{x}})
			})
			b := fallbackBound()
			b.Profile = tc.profile
			b = c.bindBoundary(b)
			_, exists, e := c.Head(context.Background(), a, b)
			if !errors.Is(e, tc.want) || exists != (tc.want == nil) {
				t.Fatal(exists, e, tc.want)
			}
		})
	}
}

func TestShortTONCommentOnChain(t *testing.T) {
	a := fixtureAddress(t)
	row := rowFor(a, headLT, 10, headLT-1, 9, true)
	withBody(row, validBOC("48273160", true))
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := decodeTransaction(raw, a, fallbackBound())
	if err != nil {
		t.Fatal(err)
	}
	obs, err := DecodeNative(tx, a, tx.SupportsNativeWallet())
	if err != nil || !obs.Eligible() || string(obs.Memo) != "48273160" {
		t.Fatal(obs.Review, err)
	}
}

func TestNativeReceiptReviewAndDataFailures(t *testing.T) {
	a := fixtureAddress(t)
	for _, tc := range []struct {
		name   string
		active bool
		alter  func(map[string]any)
		want   string
		wire   bool
	}{
		{"aborted active", true, func(d map[string]any) { d["description"].(map[string]any)["aborted"] = true }, "compute_failed", false},
		{"unknown active code", true, func(d map[string]any) { d["account_state_before"] = map[string]any{"code_hash": hashString(88)} }, "unsupported_active_wallet", false},
		{"exit 2 active", true, func(d map[string]any) {
			d["description"].(map[string]any)["compute_ph"].(map[string]any)["exit_code"] = 2
		}, "compute_failed", false},
		{"action failure", true, func(d map[string]any) {
			d["description"].(map[string]any)["action"].(map[string]any)["no_funds"] = true
		}, "action_failed", false},
		{"bounced", false, func(d map[string]any) { d["in_msg"].(map[string]any)["bounced"] = true }, "bounced", false},
		{"bounceable undeployed", false, func(d map[string]any) { d["in_msg"].(map[string]any)["bounce"] = true }, "unsupported_execution", false},
		{"uninit absent credit", false, func(d map[string]any) { delete(d["description"].(map[string]any), "credit_ph") }, "no_positive_credit", false},
		{"uninit no gas", false, func(d map[string]any) {
			d["description"].(map[string]any)["compute_ph"].(map[string]any)["reason"] = "no_gas"
		}, "unsupported_uninit_compute", false},
		{"return outgoing", false, func(d map[string]any) { d["out_msgs"] = []any{map[string]any{"hash": hashString(15)}} }, "outgoing_or_bounce_phase", false},
		{"invalid BOC transport", false, func(d map[string]any) {
			d["in_msg"].(map[string]any)["message_content"].(map[string]any)["body"] = "dGVzdA=="
		}, "", true},
		{"wrong raw hash", false, func(d map[string]any) {
			d["in_msg"].(map[string]any)["message_content"].(map[string]any)["hash"] = hashString(16)
		}, "", true},
		{"missing body", false, func(d map[string]any) { delete(d["in_msg"].(map[string]any), "message_content") }, "", true},
		{"service opcode", false, func(d map[string]any) { withBody(d, cell.BeginCell().MustStoreUInt(0x7362d09c, 32).EndCell()) }, "unsupported_opcode", false},
		{"empty raw BOC", false, func(d map[string]any) { withBody(d, cell.BeginCell().EndCell()) }, "missing_memo", false},
		{"obsolete comment is not accepted", false, func(d map[string]any) { withBody(d, validBOC("HX-"+strings.Repeat("ab", 16), false)) }, "not_invoice_memo", false},
		{"provider decoded mismatch", false, func(d map[string]any) {
			d["in_msg"].(map[string]any)["message_content"].(map[string]any)["decoded"] = map[string]any{"type": "text_comment", "comment": "arbitrary"}
		}, "decoded_body_mismatch", false},
		{"snake branch", false, func(d map[string]any) {
			b := cell.BeginCell().MustStoreUInt(0, 32).MustStoreRef(cell.BeginCell().MustStoreUInt(1, 8).EndCell()).MustStoreRef(cell.BeginCell().MustStoreUInt(2, 8).EndCell()).EndCell()
			withBody(d, b)
		}, "invalid_snake", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := rowFor(a, headLT, 10, headLT-1, 9, tc.active)
			tc.alter(data)
			raw, _ := json.Marshal(data)
			tx, e := decodeTransaction(raw, a, fallbackBound())
			if e != nil {
				if tc.wire && errors.Is(e, ErrWire) {
					return
				}
				t.Fatal(e)
			}
			got, e := DecodeNative(tx, a, tx.SupportsNativeWallet())
			if got.Eligible() || !errors.Is(e, func() error {
				if tc.wire {
					return ErrWire
				}
				return nil
			}()) || got.Review != tc.want {
				t.Fatal(got.Mode, got.Review, e)
			}
		})
	}
}
func TestAddressMainnetAndEndpointLimits(t *testing.T) {
	a := fixtureAddress(t)
	for _, s := range []string{a.Raw(), a.Friendly(true), a.Friendly(false), strings.ToUpper(a.Raw())} {
		p, e := ParseAddress(s)
		if p != a || e != nil {
			t.Fatal(s, p, e)
		}
	}
	data, err := base64.RawURLEncoding.DecodeString(a.Friendly(true))
	if err != nil {
		t.Fatal(err)
	}
	if p, e := ParseAddress(base64.RawStdEncoding.EncodeToString(data)); e != nil || p != a {
		t.Fatal(p, e)
	}
	testnet := ta.NewAddress(0, 0, a.account[:]).Testnet(true).String()
	if _, e := ParseAddress(testnet); !errors.Is(e, ErrAddress) {
		t.Fatal(e)
	}
	if _, e := ParseAddress("-1:" + hex.EncodeToString(a.account[:])); !errors.Is(e, ErrAddress) {
		t.Fatal(e)
	}
	c := fixture(t, "", 2, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(429)
		_, _ = w.Write([]byte("no-secret-leak"))
	})
	_, e := c.Boundary(context.Background())
	var httpErr *HTTPError
	if !errors.As(e, &httpErr) || !httpErr.HasRetryAfter || httpErr.RetryAfter != 2*time.Second || strings.Contains(e.Error(), "no-secret-leak") {
		t.Fatal(e)
	}
}

func TestBOCCounterBudgetAndTrailingData(t *testing.T) {
	// Sane envelope length, but declared bodies across more than 16 cells
	// are refused before a general library parser ever sees such counts.
	oversized := []byte{0xb5, 0xee, 0x9c, 0x72, 1, 1, 17, 1, 0, 34, 0}
	oversized = append(oversized, make([]byte, 34)...)
	if ok, e := preflightBOC(oversized); ok || e != nil {
		t.Fatal("counter budget ignored", ok, e)
	}
	claim := []byte{0xb5, 0xee, 0x9c, 0x72, 4, 1, 0x00, 0x0f, 0xff, 0xff, 0, 0, 0, 1, 0, 0, 0, 0, 33}
	if ok, e := preflightBOC(claim); ok || !errors.Is(e, ErrWire) {
		t.Fatal("impossible allocation claim accepted", ok, e)
	}
	b := append(validBOC(testMemo, true).ToBOC(), 0x99)
	m := &Message{Body: base64.StdEncoding.EncodeToString(b)}
	if _, _, e := nativeComment(m); !errors.Is(e, ErrWire) {
		t.Fatal("trailing BOC bytes not rejected", e)
	}
}

func TestEmptyHeadDoesNotCompleteUnknownBackfill(t *testing.T) {
	a := fixtureAddress(t)
	ctx := context.Background()
	c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/masterchainInfo" {
			_ = json.NewEncoder(w).Encode(wireBoundary())
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"transactions": []any{}})
	})
	b, e := c.Boundary(ctx)
	if e != nil {
		t.Fatal(e)
	}
	_, found, e := c.Head(ctx, a, b)
	if found || e != nil {
		t.Fatal("healthy empty address", found, e)
	}
	p, e := c.Page(ctx, a, b, Cursor{LT: headLT, Hash: digest(90)}, Cursor{})
	if !errors.Is(e, ErrHistoryGap) || p.Reached || len(p.Transactions) != 0 {
		t.Fatal("empty response completed unresolved history", p, e)
	}
	if _, _, e = c.Head(ctx, a, fallbackBound()); !errors.Is(e, ErrConfig) {
		t.Fatal("unverified boundary accepted", e)
	}
}

func TestMalformedTransactionsHistoryCannotAdvanceSavedPage(t *testing.T) {
	a, ctx := fixtureAddress(t), context.Background()
	for _, tc := range []struct{ name, body string }{
		{"absent history", `{"address_book":{}}`},
		{"null history", `{"transactions":null}`},
		{"provider error with empty rows", `{"transactions":[],"error":"history unavailable"}`},
		{"negative wrapper with empty rows", `{"transactions":[],"ok":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var historyReads atomic.Int32
			c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/masterchainInfo":
					_ = json.NewEncoder(w).Encode(wireBoundary())
				case "/api/v3/transactions":
					historyReads.Add(1)
					_, _ = w.Write([]byte(tc.body))
				default:
					http.NotFound(w, r)
				}
			})
			b, err := c.Boundary(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, found, err := c.Head(ctx, a, b); found || !errors.Is(err, ErrWire) {
				t.Fatal("bad reply treated as empty history", found, err)
			}
			next, saved := Cursor{LT: headLT, Hash: digest(90)}, Cursor{LT: headLT - 1, Hash: digest(89)}
			page, err := c.Page(ctx, a, b, next, saved)
			if !errors.Is(err, ErrWire) || page.Reached || !page.Next.Empty() || len(page.Transactions) != 0 ||
				historyReads.Load() != 2 {
				t.Fatal("fault advanced or retried the page", page, err)
			}
		})
	}
}

func TestNativeMemoCanStartInSnakeRefWithNoRootText(t *testing.T) {
	r := cell.BeginCell().MustStoreSlice([]byte(testMemo), uint(len(testMemo)*8)).EndCell()
	root := cell.BeginCell().MustStoreUInt(0, 32).MustStoreRef(r).EndCell()
	m := &Message{Body: base64.StdEncoding.EncodeToString(root.ToBOC())}
	got, reason, e := nativeComment(m)
	if string(got) != testMemo || reason != "" || e != nil {
		t.Fatal(string(got), reason, e)
	}
}

func TestMissingSourceIsNotAnExternalMessage(t *testing.T) {
	a := fixtureAddress(t)
	for _, mode := range []string{"missing source", "missing destination", "null destination", "null source with internal flags", "actual external"} {
		t.Run(mode, func(t *testing.T) {
			row := rowFor(a, headLT, 10, headLT-1, 9, true)
			msg := row["in_msg"].(map[string]any)
			switch mode {
			case "missing source":
				delete(msg, "source")
			case "missing destination":
				delete(msg, "destination")
			case "null destination":
				msg["destination"] = nil
			case "null source with internal flags":
				msg["source"] = nil
			default:
				msg["source"] = nil
				msg["value"] = nil
				msg["bounce"] = nil
				msg["bounced"] = nil
			}
			raw, _ := json.Marshal(row)
			tx, e := decodeTransaction(raw, a, fallbackBound())
			if mode != "actual external" {
				if !errors.Is(e, ErrWire) {
					t.Fatal("incomplete internal wire accepted", e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			got, e := DecodeNative(tx, a, false)
			if e != nil || got.Eligible() || got.Review != "not_internal_payment" {
				t.Fatal(got.Review, e)
			}
		})
	}
}

func TestOnlyPotentialActivePaymentNeedsCompleteCodeHashes(t *testing.T) {
	a := fixtureAddress(t)
	for _, kind := range []string{"missing before", "missing after", "zero after", "valid service opcode despite missing"} {
		t.Run(kind, func(t *testing.T) {
			row := rowFor(a, headLT, 10, headLT-1, 9, true)
			switch kind {
			case "missing before":
				delete(row, "account_state_before")
			case "missing after":
				row["account_state_after"] = nil
			case "zero after":
				row["account_state_after"] = map[string]any{"code_hash": hashString(0)}
			default:
				delete(row, "account_state_before")
				delete(row, "account_state_after")
				withBody(row, cell.BeginCell().MustStoreUInt(0x7362d09c, 32).EndCell())
			}
			raw, _ := json.Marshal(row)
			tx, e := decodeTransaction(raw, a, fallbackBound())
			if e != nil {
				t.Fatal(e)
			}
			observed, e := DecodeNative(tx, a, tx.SupportsNativeWallet())
			if observed.Eligible() {
				t.Fatal("incomplete transaction eligible")
			}
			if kind == "valid service opcode despite missing" {
				if e != nil || observed.Review != "unsupported_opcode" {
					t.Fatal(observed.Review, e)
				}
			} else if !errors.Is(e, ErrWire) {
				t.Fatal(observed.Review, e)
			}
		})
	}
}

func TestAdapterCannotLiftItsOwnObservedMasterchainBoundary(t *testing.T) {
	a := fixtureAddress(t)
	ctx := context.Background()
	records := 0
	c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/masterchainInfo" {
			_ = json.NewEncoder(w).Encode(wireBoundary())
			return
		}
		records++
		x := rowFor(a, headLT, 10, 0, 0, false)
		x["mc_block_seqno"] = 323
		_ = json.NewEncoder(w).Encode(map[string]any{"transactions": []any{x}})
	})
	b, e := c.Boundary(ctx)
	if e != nil || b.MCSeqno != 322 {
		t.Fatal(b, e)
	}
	if _, _, e = c.Head(ctx, a, b); !errors.Is(e, ErrUnfinalized) || records != 1 {
		t.Fatal("too recent receiving row promoted", e, records)
	}
	for _, mutate := range []func(*Boundary){
		func(x *Boundary) { x.MCSeqno = 324 }, func(x *Boundary) { x.Time = x.Time.Add(time.Second) },
		func(x *Boundary) { x.Profile = ProfileIndexedMC }, func(x *Boundary) { x.RootHash = digest(77) },
	} {
		altered := b
		mutate(&altered)
		if _, _, e = c.Head(ctx, a, altered); !errors.Is(e, ErrConfig) {
			t.Fatal("mutable boundary accepted", e)
		}
	}
	if records != 1 {
		t.Fatal("altered boundary performed requests", records)
	}
}

// A refused v3 reply cannot mint a Boundary, even when it contains a
// plausible current last block. The next valid reply can authorize history.
func TestStockBoundaryRefusalDoesNotAuthorizeTONHistory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		envelope map[string]any
		refused  bool
	}{
		{"bare", nil, false},
		{"explicit_success", map[string]any{"ok": true, "error": nil}, false},
		{"rejected", map[string]any{"ok": false}, true},
		{"contradictory", map[string]any{"ok": true, "error": "unavailable"}, true},
		{"error_only", map[string]any{"error": map[string]string{"reason": "unavailable"}}, true},
		{"unknown_status", map[string]any{"ok": nil}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c, err := NewClient(Config{Endpoint: "https://stock-source.example.test/api/v3"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.Close)
			c.now = func() time.Time { return fixtureClock }
			envelope := wireBoundary()
			for key, val := range tc.envelope {
				envelope[key] = val
			}
			var boundaries, history int
			c.http.Transport = authTestTransport(func(req *http.Request) (*http.Response, error) {
				var payload string
				switch req.URL.Path {
				case "/api/v3/masterchainInfo":
					boundaries++
					body, err := json.Marshal(envelope)
					if err != nil {
						t.Fatal(err)
					}
					payload = string(body)
				case "/api/v3/transactions":
					history++
					payload = "{\"transactions\":[]}"
				default:
					t.Fatal("unexpected stock TON request", req.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
			})
			a := fixtureAddress(t)
			wantBoundaries := 1
			accepted, err := c.Boundary(ctx)
			if tc.refused {
				if !errors.Is(err, ErrWire) || accepted != (Boundary{}) {
					t.Fatalf("provider refusal admitted a boundary: seqno=%d err=%v", accepted.MCSeqno, err)
				}
				if _, _, err := c.Head(ctx, a, accepted); !errors.Is(err, ErrConfig) || history != 0 {
					t.Fatalf("rejected boundary reached account history: calls=%d err=%v", history, err)
				}
				envelope = wireBoundary()
				wantBoundaries++
				accepted, err = c.Boundary(ctx)
			}
			if err != nil || accepted.MCSeqno != 322 || !accepted.Time.Equal(fixtureClock) {
				t.Fatalf("healthy stock boundary unavailable: seqno=%d err=%v", accepted.MCSeqno, err)
			}
			if _, exists, err := c.Head(ctx, a, accepted); err != nil || exists ||
				history != 1 || boundaries != wantBoundaries {
				t.Fatalf("healthy stock history route: boundaries=%d history=%d exists=%t err=%v", boundaries, history, exists, err)
			}
		})
	}
}
