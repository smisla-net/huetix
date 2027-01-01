package tron

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPreviewRequiresRealIncludedReceivingExecution(t *testing.T) {
	for _, test := range []struct {
		method, mode string
		count        int
	}{
		{USDT, "", 2}, {TRX, "", 1}, {TRX, "empty", 0}, {TRX, "two txs", 2}, {TRX, "pending", 0}, {TRX, "reverted", 0},
		{USDT, "foreign token", 0}, {USDT, "wrong recipient", 0}, {USDT, "bad receipt", 0}, {USDT, "duplicate member", 0}, {USDT, "missing member", 0},
		{USDT, "time mismatch", 0}, {USDT, "wrong genesis", 0}, {USDT, "wrong id", 0}, {USDT, "already solid", 0}, {USDT, "solid time ahead", 0},
	} {
		t.Run(test.method+"/"+test.mode, func(t *testing.T) {
			tx, info := testTx(), testInfo()
			if test.method == TRX {
				tx, info = nativeTx(), nativeInfo()
			}
			g := hdr(0, 0, genesis)
			b := hdr(42, ms-3000, blockID)
			b["transactions"] = []any{tx}
			solid := hdr(41, ms-9000, "0000000000000029"+strings.Repeat("a", 48))
			secondID := strings.Repeat("8", 64)
			switch test.mode {
			case "two txs":
				other := maps.Clone(tx)
				other["txID"] = secondID
				b["transactions"] = []any{tx, other}
			case "pending":
				info = obj{}
			case "reverted":
				tx["ret"] = []any{obj{"contractRet": "REVERT"}}
			case "foreign token":
				l := logTo(receiveHex, 10000)
				l["address"] = secondHex[2:]
				info["log"] = []any{l}
			case "wrong recipient":
				info["log"] = []any{logTo(secondHex, 10000)}
			case "bad receipt":
				info["receipt"] = obj{"result": "REVERT"}
			case "duplicate member":
				b["transactions"] = []any{tx, tx}
			case "missing member":
				b["transactions"] = []any{}
			case "time mismatch":
				info["blockTimeStamp"] = ms - 4000
			case "wrong genesis":
				g = hdr(0, 0, "0000000000000000"+strings.Repeat("7", 48))
			case "wrong id":
				info["id"] = strings.Repeat("4", 64)
			case "solid time ahead":
				solid = hdr(41, ms-2999, "0000000000000029"+strings.Repeat("a", 48))
			case "already solid":
				solid = b
			}
			var sawHistory, sawLatest bool
			var wireStarts atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wireStarts.Add(1)
				if r.Method == "GET" {
					sawHistory = true
					q := r.URL.Query()
					if q.Get("only_unconfirmed") != "true" || q.Get("only_confirmed") != "" || q.Get("only_to") != "true" {
						t.Error(q)
					}
					if test.mode == "empty" {
						json.NewEncoder(w).Encode(obj{"success": true, "data": []any{}, "meta": obj{"at": ms, "page_size": 0}})
						return
					}
					row := obj{"block_timestamp": ms - 3000}
					if test.method == TRX {
						row["txID"] = txid
						row["raw_data"] = tx["raw_data"]
					} else {
						if q.Get("contract_address") != USDTContract {
							t.Error("no pinned history filter")
						}
						row["transaction_id"] = txid
						row["to"] = receiveHex
						row["token_info"] = obj{"address": USDTContract}
						row["type"] = "Transfer"
					}
					rows := []any{row}
					if test.mode == "two txs" {
						other := maps.Clone(row)
						other["txID"] = secondID
						rows = append(rows, other)
					}
					json.NewEncoder(w).Encode(obj{"success": true, "data": rows, "meta": obj{"at": ms, "page_size": len(rows)}})
					return
				}
				var params obj
				json.NewDecoder(r.Body).Decode(&params)
				var out obj
				switch r.URL.Path {
				case "/walletsolidity/getblock":
					if params["id_or_num"] == "0" {
						out = hdr(0, 0, genesis)
					} else {
						if !sawLatest {
							t.Error("solid boundary not checked after latest receipt")
						}
						out = solid
					}
				case "/wallet/getblock":
					if params["id_or_num"] == "0" && params["detail"] == false {
						out = g
					} else if params["id_or_num"] == "42" && params["detail"] == true {
						out = b
					} else {
						t.Error(params)
					}
				case "/wallet/gettransactioninfobyid":
					if params["value"] != txid && !(test.mode == "two txs" && params["value"] == secondID) {
						t.Error("wrong candidate")
					}
					sawLatest = true
					out = info
					if test.mode == "two txs" {
						out = maps.Clone(info)
						out["id"] = params["value"]
					}
				default:
					t.Error(r.URL.Path)
				}
				json.NewEncoder(w).Encode(out)
			}))
			defer srv.Close()
			c, _ := NewClient("")
			c.origin = srv.URL
			c.http.Transport = srv.Client().Transport
			c.pacer = newRequestPacer(0)
			c.now = func() time.Time { return time.UnixMilli(ms) }
			events, measured, e := c.PreviewMeasured(context.Background(), test.method, receiveHex, ms-60000, ms)
			if got := int(wireStarts.Load()); measured != got || test.mode == "two txs" && measured != 8 || test.mode == "" && measured != 6 || test.mode == "empty" && (e != nil || measured != 1) {
				t.Fatalf("wire=%d measured=%d error=%v", got, measured, e)
			}
			if len(events) != test.count || test.count > 0 && (e != nil || !sawHistory || !sawLatest) {
				t.Fatalf("events=%+v error=%v history=%v receipt=%v", events, e, sawHistory, sawLatest)
			}
			for _, v := range events {
				if v.Method != test.method || v.To != receiveHex || v.BlockID != blockID || v.TimeMS != ms-3000 || (v.TxID != txid && !(test.mode == "two txs" && v.TxID == secondID)) {
					t.Fatalf("bad hint: %+v", v)
				}
			}
		})
	}
}

func TestPreviewProviderDenialDoesNotStopHealthyFinancialReads(t *testing.T) {
	for _, status := range []int{403, 429} {
		w := newWire()
		w.history = func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(status) }
		c := w.start(t)
		_, measured, e := c.PreviewMeasured(context.Background(), TRX, receiveHex, ms-3000, ms)
		if measured != 1 {
			t.Fatalf("denial %d charged %d", status, measured)
		}
		var denied *HTTPError
		if !errors.As(e, &denied) || denied.Status != status {
			t.Fatalf("preview did not expose HTTP %d", status)
		}
		_, e = c.Head(context.Background())
		if status == 403 && e != nil || status == 429 && (!errors.As(e, &denied) || denied.Status != 429) {
			t.Fatalf("financial head following %d: %v", status, e)
		}
	}
}

func TestPreviewFullNode503RetryAfterDoesNotPauseFinancialRead(t *testing.T) {
	for _, tt := range []struct {
		name                string
		status, firstStarts int
		wantHead            bool
	}{
		{"full node outage", http.StatusServiceUnavailable, 2, true},
		{"shared history outage", http.StatusServiceUnavailable, 1, false},
		{"account limit from full node", http.StatusTooManyRequests, 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWire()
			denial := func(rw http.ResponseWriter, _ *http.Request) {
				rw.Header().Set("Retry-After", "3600")
				rw.WriteHeader(tt.status)
			}
			w.history = func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("only_unconfirmed") != "true" {
					t.Error("not the optional history query")
				}
				json.NewEncoder(rw).Encode(obj{
					"success": true, "data": []any{obj{"txID": txid, "raw_data": nativeTx()["raw_data"], "block_timestamp": ms - 3000}},
					"meta": obj{"at": ms, "page_size": 1},
				})
			}
			if tt.firstStarts == 1 {
				w.history = denial
			} else {
				w.fullNode = denial
			}
			c := w.start(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for _, want := range []int{tt.firstStarts, 0} {
				var denied *HTTPError
				events, starts, err := c.PreviewMeasured(ctx, TRX, receiveHex, ms-60000, ms)
				if len(events) != 0 || starts != want || !errors.As(err, &denied) ||
					denied.Status != tt.status || denied.RetryDelay() < 59*time.Minute || denied.RetryDelay() > time.Hour {
					t.Fatalf("preview starts=%d (want %d), error=%v", starts, want, err)
				}
			}
			h, err := c.Head(ctx)
			var denied *HTTPError
			if tt.wantHead {
				if (h != Header{Number: 43, TimeMS: ms, ID: "000000000000002b" + strings.Repeat("e", 48)}) || err != nil {
					t.Fatalf("healthy solidified read unavailable: %v", err)
				}
			} else if h != (Header{}) || !errors.As(err, &denied) || denied.Status != tt.status {
				t.Fatalf("shared backoff was lost: %v", err)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			a, err := ParseAddress(receiveHex)
			if err != nil {
				t.Fatal(err)
			}
			wantHeadStarts := 0
			if tt.wantHead {
				wantHeadStarts = 2 // solidified genesis and current boundary
			}
			if w.calls["/v1/accounts/"+a.Base58+"/transactions"] != 1 ||
				w.calls["/wallet/getblock"] != tt.firstStarts-1 ||
				w.calls["/walletsolidity/getblock"] != wantHeadStarts {
				t.Fatalf("unexpected wire starts: %v", w.calls)
			}
		})
	}
}

func TestPreviewMeasuredLocalDeferralCostsNoStart(t *testing.T) {
	w := newWire()
	c := w.start(t)
	if err := c.pacer.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.pacer.end()
	_, starts, err := c.PreviewMeasured(context.Background(), TRX, receiveHex, ms-3000, ms)
	if !errors.Is(err, errPreviewDeferred) || starts != 0 {
		t.Fatalf("starts=%d err=%v", starts, err)
	}
}
