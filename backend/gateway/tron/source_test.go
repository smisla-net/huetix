package tron

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

const receiveHex = "411111111111111111111111111111111111111111"
const secondHex = "412222222222222222222222222222222222222222"
const senderHex = "413333333333333333333333333333333333333333"
const ms int64 = 1800000000000

var txid = strings.Repeat("7", 64)
var blockID = "000000000000002a" + strings.Repeat("d", 48)

type obj = map[string]any

func hdr(n, t int64, id string) obj {
	return obj{"blockID": id, "block_header": obj{"raw_data": obj{"number": n, "timestamp": t}}}
}
func testTx() obj {
	return obj{"txID": txid, "ret": []any{obj{"contractRet": "SUCCESS"}}, "raw_data": obj{"timestamp": ms - 999999, "contract": []any{obj{"type": "TriggerSmartContract", "parameter": obj{"value": obj{"contract_address": senderHex, "data": "deadbeef"}}}}}}
}
func logTo(dest string, amount uint64) obj {
	return obj{"address": usdtEmitter, "topics": []any{transferTopic, strings.Repeat("0", 24) + senderHex[2:], strings.Repeat("0", 24) + dest[2:]}, "data": fmt.Sprintf("%064x", amount)}
}
func testInfo() obj {
	return obj{"id": txid, "blockNumber": int64(42), "blockTimeStamp": ms - 3000, "receipt": obj{"result": "SUCCESS"}, "log": []any{
		obj{"address": secondHex[2:], "topics": []any{transferTopic}, "data": "00"},
		logTo(receiveHex, 10000), logTo(receiveHex, 10000), logTo(secondHex, 20000), logTo(senderHex, 42), logTo(receiveHex, 0),
	}}
}
func nativeTx() obj {
	v := testTx()
	v["raw_data"].(obj)["contract"] = []any{obj{"type": "TransferContract", "parameter": obj{"type_url": "type.googleapis.com/protocol.TransferContract", "value": obj{"owner_address": senderHex, "to_address": receiveHex, "amount": 1234567}}}}
	return v
}
func nativeInfo() obj {
	v := testInfo()
	delete(v, "log")
	v["receipt"] = obj{"net_usage": 275}
	return v
}

type wire struct {
	expectedID                 string
	tx, info, block, head, gen obj
	history                    func(http.ResponseWriter, *http.Request)
	fullNode                   func(http.ResponseWriter, *http.Request)
	query                      func(*http.Request)
	mu                         sync.Mutex
	calls                      map[string]int
}

func newWire() *wire {
	return &wire{tx: testTx(), info: testInfo(), block: hdr(42, ms-3000, blockID), head: hdr(43, ms, "000000000000002b"+strings.Repeat("e", 48)), gen: hdr(0, 0, genesis), calls: map[string]int{}}
}
func (w *wire) start(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.calls[r.URL.Path]++
		w.mu.Unlock()
		if r.Header.Get("TRON-PRO-API-KEY") != "fixture-key" {
			t.Error("lost provider key")
		}
		rw.Header().Set("Content-Type", "application/json")
		if w.query != nil {
			w.query(r)
		}
		if r.Method == "GET" {
			if w.history == nil {
				t.Error("unexpected GET")
				rw.WriteHeader(500)
				return
			}
			w.history(rw, r)
			return
		}
		if w.fullNode != nil && (r.URL.Path == "/wallet/getblock" || r.URL.Path == "/wallet/gettransactioninfobyid") {
			w.fullNode(rw, r)
			return
		}
		var body obj
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("bad request body")
		}
		switch r.URL.Path {
		case "/walletsolidity/getblock":
			if body["detail"] != false {
				t.Error("full block requested")
			}
			switch body["id_or_num"] {
			case "0":
				json.NewEncoder(rw).Encode(w.gen)
			case "42":
				json.NewEncoder(rw).Encode(w.block)
			case nil:
				json.NewEncoder(rw).Encode(w.head)
			default:
				t.Error("bad height")
			}
		case "/walletsolidity/gettransactionbyid", "/walletsolidity/gettransactioninfobyid":
			expect := w.expectedID
			if expect == "" {
				expect = txid
			}
			if body["value"] != expect || body["visible"] != false {
				t.Error("bad tx request")
			}
			if strings.HasSuffix(r.URL.Path, "gettransactionbyid") {
				json.NewEncoder(rw).Encode(w.tx)
			} else {
				json.NewEncoder(rw).Encode(w.info)
			}
		default:
			t.Errorf("unexpected API %s", r.URL.Path)
			rw.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	c, e := NewClient("fixture-key")
	if e != nil {
		t.Fatal(e)
	}
	c.origin = srv.URL
	c.http.Transport = srv.Client().Transport
	c.now = func() time.Time { return time.UnixMilli(ms) }
	c.pacer = newRequestPacer(0) // wire/parser fixtures do not measure scheduling
	return c
}
func TestMainnetAndAddress(t *testing.T) {
	u, e := ParseAddress(USDTContract)
	if e != nil || u.Hex != "41"+usdtEmitter {
		t.Fatal(u, e)
	}
	for _, s := range []string{u.Hex, strings.ToUpper(u.Hex), u.Base58} {
		if a, e := ParseAddress(s); e != nil || a != u {
			t.Fatal(s, a, e)
		}
	}
	for _, s := range []string{strings.ToLower(u.Base58), u.Base58[:33] + "1", " " + u.Base58, u.Hex[2:], "41" + strings.Repeat("0", 40), "42" + u.Hex[2:], strings.Repeat("x", 260)} {
		if _, e := ParseAddress(s); e == nil {
			t.Fatalf("accepted %s", s)
		}
	}
	for _, tt := range []struct {
		name string
		mut  func(*wire)
	}{
		{"full genesis, not short chain ID", func(w *wire) { w.gen["blockID"] = "0000000000000000" + strings.Repeat("a", 40) + "2b6653dc" }},
		{"wrong block height encoded in ID", func(w *wire) { w.head["blockID"] = blockID }},
		{"stuck", func(w *wire) { w.head["block_header"].(obj)["raw_data"].(obj)["timestamp"] = ms - 600000 }},
		{"future", func(w *wire) { w.head["block_header"].(obj)["raw_data"].(obj)["timestamp"] = ms + 60000 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWire()
			tt.mut(w)
			c := w.start(t)
			if _, e := c.Head(context.Background()); e == nil {
				t.Fatal("invalid head accepted")
			}
		})
	}
}
func TestSolidifiedReceivingLogs(t *testing.T) {
	for _, result := range []string{"", "SUCESS"} {
		t.Run("result="+result, func(t *testing.T) {
			w := newWire()
			if result != "" {
				w.info["result"] = result
			}
			c := w.start(t)
			ctx := context.Background()
			h, e := c.Head(ctx)
			if e != nil {
				t.Fatal(e)
			}
			for j, to := range []string{receiveHex, secondHex} {
				r, e := c.Resolve(ctx, USDT, to, txid, h)
				if e != nil {
					t.Fatal(e)
				}
				want := []int{1, 2}
				amount := "10000"
				if j == 1 {
					want = []int{3}
					amount = "20000"
				}
				if len(r.Events) != len(want) {
					t.Fatal(r)
				}
				for i, ev := range r.Events {
					if ev.Index != want[i] || ev.From != senderHex || ev.To != to || ev.TimeMS != ms-3000 || ev.BlockNumber != 42 || ev.BlockID != blockID || ev.AmountRaw != amount || ev.TxID != txid || ev.Network != Network || ev.Kind != "trc20_log" || ev.Method != USDT {
						t.Fatal(ev)
					}
				}
			}
			for _, p := range []string{"/walletsolidity/gettransactionbyid", "/walletsolidity/gettransactioninfobyid"} {
				if w.calls[p] != 1 {
					t.Fatalf("re-read same tx: %v", w.calls)
				}
			}
		})
	}
}
func TestCannotPayFromWrapperOrCalldata(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mut    func(*wire)
		target error
		reason string
	}{
		{"pending body", func(w *wire) { w.tx = obj{} }, ErrPending, ""},
		{"pending receipt", func(w *wire) { w.info = obj{} }, ErrPending, ""},
		{"provider Error", func(w *wire) { w.info["Error"] = "redacted" }, ErrSource, ""},
		{"wrong body ID", func(w *wire) { w.tx["txID"] = strings.Repeat("0", 64) }, ErrConflict, ""},
		{"wrong receipt ID", func(w *wire) { w.info["id"] = strings.Repeat("0", 64) }, ErrConflict, ""},
		{"wrong serialized hash", func(w *wire) { w.tx["raw_data_hex"] = "deadbeef" }, ErrConflict, ""},
		{"future height", func(w *wire) { w.info["blockNumber"] = 44 }, ErrPending, ""},
		{"receipt/header time conflict", func(w *wire) { w.info["blockTimeStamp"] = ms - 100 }, ErrConflict, ""},
		{"top API success not execution", func(w *wire) { w.info["result"] = true }, ErrSource, ""},
		{"top failed", func(w *wire) { w.info["result"] = "FAILED" }, nil, "failed_execution"},
		{"failed TVM", func(w *wire) { w.info["receipt"] = obj{"result": "REVERT"} }, nil, "failed_tvm_execution"},
		{"absent TVM result", func(w *wire) { w.info["receipt"] = obj{} }, ErrSource, ""},
		{"null TVM result", func(w *wire) { w.info["receipt"] = nil }, ErrSource, ""},
		{"failed body/success receipt", func(w *wire) { w.tx["ret"] = []any{obj{"contractRet": "REVERT"}} }, ErrConflict, ""},
		{"no receiving logs", func(w *wire) { delete(w.info, "log") }, nil, "no_receiving_log"},
		{"all foreign/self", func(w *wire) {
			w.info["log"] = []any{logTo(senderHex, 5), logTo(secondHex, 5), obj{"address": secondHex[2:], "topics": []any{transferTopic}, "data": "00"}}
		}, nil, "no_receiving_log"},
		{"ABI padding", func(w *wire) { w.info["log"].([]any)[1].(obj)["topics"].([]any)[2] = strings.Repeat("1", 64) }, ErrSource, ""},
		{"non-uint256 amount", func(w *wire) { w.info["log"].([]any)[1].(obj)["data"] = strings.Repeat("f", 65) }, ErrSource, ""},
		{"wrong topic count", func(w *wire) { w.info["log"].([]any)[1].(obj)["topics"] = []any{transferTopic} }, ErrSource, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWire()
			tt.mut(w)
			c := w.start(t)
			ctx := context.Background()
			h, e := c.Head(ctx)
			if e != nil {
				t.Fatal(e)
			}
			v, e := c.Resolve(ctx, USDT, receiveHex, txid, h)
			if !errors.Is(e, tt.target) || len(v.Events) != 0 || v.Reason != tt.reason {
				t.Fatal(v, e)
			}
		})
	}
}
func TestDirectNativeEvidence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mut    func(*wire)
		accept bool
	}{
		{"ordinary empty TVM success field", func(w *wire) {}, true}, {"without receipt field", func(w *wire) { delete(w.info, "receipt") }, true},
		{"self", func(w *wire) {
			w.tx["raw_data"].(obj)["contract"].([]any)[0].(obj)["parameter"].(obj)["value"].(obj)["owner_address"] = receiveHex
		}, false},
		{"TRC10", func(w *wire) { w.tx["raw_data"].(obj)["contract"].([]any)[0].(obj)["type"] = "TransferAssetContract" }, false},
		{"internal payout", func(w *wire) { w.tx = testTx(); w.info["internal_transactions"] = []any{obj{"value": 1000}} }, false},
		{"wrong URL", func(w *wire) {
			w.tx["raw_data"].(obj)["contract"].([]any)[0].(obj)["parameter"].(obj)["type_url"] = "type.googleapis.com/protocol.TriggerSmartContract"
		}, false},
		{"empty ret", func(w *wire) { w.tx["ret"] = []any{} }, false},
		{"failed ret", func(w *wire) { w.tx["ret"] = []any{obj{"contractRet": "REVERT"}} }, false},
		{"unexpected TVM", func(w *wire) { w.info["receipt"] = obj{"result": "SUCCESS"} }, false},
		{"many contracts", func(w *wire) {
			k := w.tx["raw_data"].(obj)["contract"].([]any)
			w.tx["raw_data"].(obj)["contract"] = append(k, k...)
		}, false},
		{"overflow", func(w *wire) {
			w.tx["raw_data"].(obj)["contract"].([]any)[0].(obj)["parameter"].(obj)["value"].(obj)["amount"] = json.Number("9223372036854775808")
		}, false},
		{"noninteger", func(w *wire) {
			w.tx["raw_data"].(obj)["contract"].([]any)[0].(obj)["parameter"].(obj)["value"].(obj)["amount"] = json.Number("1.2345")
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWire()
			w.tx = nativeTx()
			w.info = nativeInfo()
			tt.mut(w)
			c := w.start(t)
			ctx := context.Background()
			h, e := c.Head(ctx)
			if e != nil {
				t.Fatal(e)
			}
			r, e := c.Resolve(ctx, TRX, receiveHex, txid, h)
			if (len(r.Events) == 1) != tt.accept {
				t.Fatal(r, e)
			}
			if tt.accept {
				ev := r.Events[0]
				if e != nil || ev.Index != 0 || ev.Kind != "native_transfer" || ev.Method != TRX || ev.AmountRaw != "1234567" || ev.TimeMS != ms-3000 {
					t.Fatal(r, e)
				}
			}
		})
	}
}
func TestExactHistoryContinuation(t *testing.T) {
	w := newWire()
	a, _ := ParseAddress(receiveHex)
	b, _ := ParseAddress(secondHex)
	row := func(id string, to string) obj {
		return obj{"transaction_id": id, "type": "Transfer", "to": to, "token_info": obj{"address": USDTContract, "decimals": 2}, "value": "999", "block_timestamp": ms}
	}
	var got []string
	w.history = func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/v1/accounts/"+a.Base58+"/transactions/trc20" || q.Get("order_by") != "block_timestamp,asc" || q.Get("min_timestamp") != "1799999999999" || q.Get("max_timestamp") != "1800000020000" || q.Get("limit") != "200" || q.Get("contract_address") != USDTContract || q.Get("only_confirmed") != "true" || q.Get("only_to") != "true" {
			t.Error("wrong fixed query", r.URL)
		}
		got = append(got, q.Get("fingerprint"))
		d := []any{}
		m := obj{"at": ms, "page_size": 0}
		if q.Get("fingerprint") == "" {
			for i := 0; i < 197; i++ {
				d = append(d, row(txid, a.Base58))
			}
			s := row(txid, a.Base58)
			s["type"] = "Approval"
			d = append(d, s, row(txid, b.Base58), row(txid, a.Base58))
			m["page_size"] = 200
			m["fingerprint"] = "a+v/="
			q.Set("fingerprint", "a+v/=")
			m["links"] = obj{"next": "https://" + r.Host + r.URL.Path + "?" + q.Encode()}
		} else {
			d = append(d, row(strings.Repeat("9", 64), a.Base58))
			m["page_size"] = 1
		}
		json.NewEncoder(rw).Encode(obj{"success": true, "data": d, "meta": m})
	}
	c := w.start(t)
	ctx := context.Background()
	p, e := c.HistoryPage(ctx, USDT, receiveHex, ms, ms+20000, "")
	if e != nil || len(p.TxIDs) != 1 || p.TxIDs[0] != txid || p.Next != "a+v/=" {
		t.Fatal(p, e)
	}
	p, e = c.HistoryPage(ctx, USDT, receiveHex, ms, ms+20000, p.Next)
	if e != nil || len(p.TxIDs) != 1 || p.Next != "" || !reflect.DeepEqual(got, []string{"", "a+v/="}) {
		t.Fatal(p, e, got)
	}
}
func TestHistoryErrorsNotEmpty(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		expect error
		delay  time.Duration
	}{
		{"missing envelope", 200, "{}", ErrSource, 0},
		{"empty unknown", 200, `{"success":true,"data":[],"meta":{}}`, ErrSource, 0},
		{"200 error", 200, `{"Error":"oops","success":true,"data":[],"meta":{"at":1,"page_size":0}}`, ErrSource, 0},
		{"null rows", 200, `{"success":true,"data":null,"meta":{"at":3,"page_size":0}}`, ErrSource, 0},
		{"duplicate", 200, `{"success":false,"success":true,"data":[],"meta":{"at":1,"page_size":0}}`, ErrSource, 0},
		{"contradictory next", 200, `{"success":true,"data":[],"meta":{"at":1,"page_size":0,"links":{"next":"https://elsewhere.invalid/"}}}`, ErrSource, 0},
		{"repeat cursor", 200, `{"success":true,"data":[],"meta":{"at":1,"page_size":0,"fingerprint":"prior"}}`, ErrSource, 0},
		{"expired", 400, `{"error":"Invalid fingerprint"}`, ErrFingerprintExpired, 0},
		{"429", 429, "{}", ErrSource, 7 * time.Second}, {"403", 403, "{}", ErrSource, time.Minute}, {"other 400", 400, "{}", ErrSource, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWire()
			w.history = func(rw http.ResponseWriter, r *http.Request) {
				if tt.status == 429 {
					rw.Header().Set("Retry-After", "7")
				}
				rw.WriteHeader(tt.status)
				fmt.Fprint(rw, tt.body)
			}
			c := w.start(t)
			p, e := c.HistoryPage(context.Background(), USDT, receiveHex, ms, ms+20000, "prior")
			if !errors.Is(e, tt.expect) || len(p.TxIDs) != 0 || p.Next != "" {
				t.Fatal(p, e)
			}
			if tt.delay != 0 {
				var h *HTTPError
				if !errors.As(e, &h) || h.RetryDelay() != tt.delay {
					t.Fatal(e)
				}
			}
		})
	}
}
func TestFingerprintExpiryRequiresCompleteBoundedBody(t *testing.T) {
	const verdict = `{"error":"Invalid fingerprint"}`
	const limit = 2048
	withinLimit := verdict + strings.Repeat(" ", limit-len(verdict))
	for _, tc := range []struct {
		name   string
		body   io.Reader
		expiry bool
	}{
		{"complete-at-limit", strings.NewReader(withinLimit), true},
		{"interrupted-read", io.MultiReader(strings.NewReader(verdict), iotest.ErrReader(io.ErrUnexpectedEOF)), false},
		{"too-large", strings.NewReader(withinLimit + " "), false},
		{"malformed", strings.NewReader(verdict[:len(verdict)-1]), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient("")
			if err != nil {
				t.Fatal(err)
			}
			c.origin = "https://tron.example.invalid"
			c.now = func() time.Time { return time.UnixMilli(ms) }
			c.genesisAt = c.now()
			c.pacer = newRequestPacer(0)
			calls := 0
			c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Query().Get("fingerprint") != "saved-page" {
					t.Fatal("unexpected provider request")
				}
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     make(http.Header),
					Body:       io.NopCloser(tc.body),
				}, nil
			})
			page, err := c.HistoryPage(t.Context(), USDT, receiveHex, ms, ms+1, "saved-page")
			if calls != 1 || len(page.TxIDs) != 0 || page.Next != "" {
				t.Fatal("provider failure returned coverage or retried in the source")
			}
			if tc.expiry {
				if !errors.Is(err, ErrFingerprintExpired) {
					t.Fatalf("complete expiry response not recognized: %v", err)
				}
				return
			}
			var failure *HTTPError
			if errors.Is(err, ErrFingerprintExpired) || !errors.Is(err, ErrSource) ||
				!errors.As(err, &failure) || failure.Status != http.StatusBadRequest {
				t.Fatalf("unproven expiry did not remain the original provider error: %v", err)
			}
		})
	}
}
func TestRequestNoRedirectOrKeyLeak(t *testing.T) {
	visited := false
	sink := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { visited = true }))
	defer sink.Close()
	w := newWire()
	w.history = func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, sink.URL, http.StatusFound) }
	c := w.start(t)
	_, e := c.HistoryPage(context.Background(), TRX, receiveHex, ms, ms+1, "private-page")
	if e == nil || visited || strings.Contains(e.Error(), "private-page") || strings.Contains(e.Error(), "fixture-key") {
		t.Fatal(visited, e)
	}
	_, e = NewClient("key\r\ncorrupt")
	if e == nil {
		t.Fatal("control in header accepted")
	}
}
func TestTypedHistoryInput(t *testing.T) {
	c, _ := NewClient("")
	for _, s := range []string{"usdc.trc20", "USDT", ""} {
		if _, e := c.HistoryPage(context.Background(), s, receiveHex, ms, ms+5, ""); !errors.Is(e, ErrSource) {
			t.Fatal(s, e)
		}
	}
}
func TestExactUnsigned256(t *testing.T) {
	x := testInfo()
	x["log"].([]any)[1].(obj)["data"] = strings.Repeat("f", 64)
	a, _ := ParseAddress(receiveHex)
	v, e := receivingLogs(txid, a, x, Header{42, ms, blockID})
	if e != nil || v.Events[0].AmountRaw != "115792089237316195423570985008687907853269984665640564039457584007913129639935" {
		t.Fatal(v, e)
	}
}
func TestSHA256BodyCheck(t *testing.T) {
	w := newWire()
	sum := sha256.Sum256([]byte{0xde, 0xad})
	id := hex.EncodeToString(sum[:])
	w.expectedID = id
	w.tx["txID"] = id
	w.tx["raw_data_hex"] = "dead"
	w.info["id"] = id
	c := w.start(t)
	ctx := context.Background()
	h, e := c.Head(ctx)
	if e != nil {
		t.Fatal(e)
	}
	v, e := c.Resolve(ctx, USDT, receiveHex, id, h)
	if e != nil || len(v.Events) != 2 || v.Events[0].TxID != id {
		t.Fatal(v, e)
	}
}
func TestNativeContradictoryExecutionBytesAndInternalMoves(t *testing.T) {
	for _, tc := range []struct {
		k  string
		v  any
		ok bool
	}{
		{"contractResult", []any{""}, true}, {"contractResult", []any{}, true}, {"contractResult", []any{"deadbeef"}, false},
		{"internal_transactions", []any{obj{"note": "63616c6c"}}, false}, {"contract_address", receiveHex, false},
	} {
		w := newWire()
		w.tx = nativeTx()
		w.info = nativeInfo()
		w.info[tc.k] = tc.v
		c := w.start(t)
		ctx := context.Background()
		h, e := c.Head(ctx)
		if e != nil {
			t.Fatal(e)
		}
		r, e := c.Resolve(ctx, TRX, receiveHex, txid, h)
		if (e == nil && len(r.Events) == 1) != tc.ok {
			t.Fatalf("field %s: events=%d err=%v", tc.k, len(r.Events), e)
		}
	}
}
func TestNextLinkContradictionsAreNotCoverage(t *testing.T) {
	for _, suffix := range []string{"&only_to=false", "&fingerprint=other", "&min_timestamp=%GG", "&contract_address=other"} {
		w := newWire()
		w.history = func(rw http.ResponseWriter, r *http.Request) {
			row := obj{"type": "Approval", "block_timestamp": ms, "transaction_id": txid}
			json.NewEncoder(rw).Encode(obj{"success": true, "data": []any{row}, "meta": obj{"at": ms, "page_size": 1, "fingerprint": "tok", "links": obj{"next": "https://" + r.Host + r.URL.Path + "?fingerprint=tok" + suffix}}})
		}
		c := w.start(t)
		if _, e := c.HistoryPage(context.Background(), USDT, receiveHex, ms, ms+1, ""); !errors.Is(e, ErrSource) {
			t.Fatalf("%s: %v", suffix, e)
		}
	}
}
