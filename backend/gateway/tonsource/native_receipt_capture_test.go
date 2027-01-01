package tonsource

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUniqueNativeReceiptJSONASCIIKeyScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"distinct ASCII keys and Unicode value", `{"Metadata":[{"One":"текст","Two":1}],"ONE":null}`, true},
		{"ASCII escaped key", `{"\u0041":1}`, true},
		{"nested ASCII case alias", `{"Metadata":[{"Case":0,"cASE":1}]}`, false},
		{"nested non-ASCII key", `{"Metadata":[{"буква":1}]}`, false},
		{"nested escaped Unicode fold alias", `{"Metadata":[{"Case":0,"Ca\u017fe":1}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := uniqueReceiptJSON(tc.raw); got != tc.want {
				t.Fatalf("strict optional key policy: got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNativeReceiptOptionalProofPreservesAuthenticatedPage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		size         int
		unicodeAlias bool
		memo         string
		proof        bool
	}{
		{name: "ordinary valid small proof", proof: true},
		{name: "upper bound inclusive", size: maxNativeReceiptWire, proof: true},
		{name: "one byte oversized", size: maxNativeReceiptWire + 1},
		{name: "Unicode alias in ignored nested metadata", unicodeAlias: true},
		{name: "stock financial memo unchanged", memo: testMemo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixtureAddress(t)
			next := Cursor{LT: headLT, Hash: digest(10)}
			stop := Cursor{LT: headLT - 1, Hash: digest(9)}
			row := rowFor(a, next.LT, 10, stop.LT, 9, true)
			withBody(row, validBOC(tc.memo, false))
			row["extension"] = map[string]any{"Case": 1, "UnicodeValue": "текст"}
			if tc.unicodeAlias {
				row["extension"].(map[string]any)["Caſe"] = 2
			}
			if tc.size != 0 {
				row["padding"] = ""
				initial, err := json.Marshal(row)
				if err != nil || len(initial) > tc.size {
					t.Fatal("cannot represent exact fixture row size")
				}
				row["padding"] = strings.Repeat("x", tc.size-len(initial))
			}
			wire, err := json.Marshal(row)
			if err != nil || tc.size != 0 && len(wire) != tc.size {
				t.Fatal("unexpected fixture row encoding")
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var boundaryReads, pageReads atomic.Int64
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || r.Method != http.MethodGet || r.Header.Get("X-API-Key") != authTestKey {
					t.Error("fixture expected the trusted synthetic TLS account history request")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/api/v3/masterchainInfo":
					boundaryReads.Add(1)
					reply := wireBoundary()
					reply["last"].(map[string]any)["file_hash"] = hashString(101)
					if err := json.NewEncoder(w).Encode(reply); err != nil {
						t.Error("fixture boundary write failed")
					}
				case "/api/v3/transactions":
					pageReads.Add(1)
					q := r.URL.Query()
					if q.Get("account") != a.Raw() || q.Get("start_lt") != strconv.FormatUint(stop.LT, 10) ||
						q.Get("end_lt") != strconv.FormatUint(next.LT, 10) || q.Get("limit") != "2" || q.Get("sort") != "desc" ||
						q.Has("lt") || q.Has("offset") {
						t.Error("fixture expected only the ordinary bounded Page request")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if err := json.NewEncoder(w).Encode(map[string]any{"transactions": []json.RawMessage{wire}}); err != nil {
						t.Error("fixture history write failed")
					}
				default:
					t.Error("unexpected source request")
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c, err := NewClient(Config{Endpoint: srv.URL + "/api/v3", APIKey: authTestKey, PageSize: 2})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.http.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			c.now = func() time.Time { return fixtureClock }
			pin, err := c.Boundary(ctx)
			if err != nil || pin.FileHash != digest(101) || boundaryReads.Load() != 1 {
				t.Fatal("fixture boundary unavailable", err)
			}
			stock, err := c.Page(ctx, a, pin, next, stop)
			if err != nil || !stock.Reached || stock.Next != stop || len(stock.Transactions) != 1 ||
				len(stock.Transactions[0].Raw) != len(wire) || pageReads.Load() != 1 {
				t.Fatal("ordinary fixture Page did not return exact row", err)
			}
			page, witness, err := c.PageWithNativeReceipt(ctx, a, pin, next, stop)
			if err != nil || !reflect.DeepEqual(page, stock) || pageReads.Load() != 2 || boundaryReads.Load() != 1 {
				t.Fatal("opt-in call changed ordinary Page result or request count", err)
			}
			material, fact, ok := witness.CanonicalMaterial()
			if ok != tc.proof {
				t.Fatalf("optional proof: got %v, want %v", ok, tc.proof)
			}
			if ok && (material.Raw != nil || material.Cursor != next || fact.Receiving != next ||
				fact.Receiver != a || fact.Amount != "1000000000" || !witness.MatchesReceiver(a.Raw())) {
				t.Fatal("valid proof lost sealed identity or amount")
			}
			if tc.size > maxNativeReceiptWire {
				// Also exercise the inner capture: discarding a completed
				// oversized copy/hash only in the outer wrapper is too late.
				innerPage, inner, err := c.pageWithNativeRowWitness(ctx, a, pin, next, stop, next)
				if err != nil || inner != (nativePageRowWitness{}) || witness != (NativeReceiptWitness{}) ||
					!reflect.DeepEqual(innerPage, stock) || pageReads.Load() != 3 || boundaryReads.Load() != 1 {
					t.Fatal("oversized row must never be copied/hashed into an optional witness", err)
				}
			}
			tx := page.Transactions[0]
			observation, err := DecodeNative(tx, a, tx.SupportsNativeWallet())
			if err != nil || (tc.memo != "" && (!observation.Eligible() || string(observation.Memo) != tc.memo)) ||
				(tc.memo == "" && (observation.Eligible() || observation.Review != "missing_memo")) {
				t.Fatal("stock memo rule changed", observation.Review, err)
			}
		})
	}
}
