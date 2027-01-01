package tron

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHistoryFingerprintCycleNeedsValidPage(t *testing.T) {
	const saved = "saved-history-page"
	const origin = "https://tron.example.invalid"
	a, err := ParseAddress(receiveHex)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{TRX, USDT} {
		path := "/v1/accounts/" + a.Base58 + "/transactions"
		row := obj{"txID": txid, "raw_data": obj{}, "block_timestamp": ms}
		if method == USDT {
			path += "/trc20"
			row = obj{"transaction_id": txid, "type": "Transfer", "to": a.Base58,
				"token_info": obj{"address": USDTContract}, "block_timestamp": ms}
		}
		for _, tc := range []struct {
			name   string
			status int
			edit   func([]any, obj) ([]any, obj)
			cycle  bool
		}{
			{"validated repeat", 200, nil, true},
			{"changed filter", 200, func(rows []any, meta obj) ([]any, obj) {
				meta["links"] = obj{"next": origin + path + "?fingerprint=" + saved + "&only_to=false"}
				return rows, meta
			}, false},
			{"malformed row", 200, func(_ []any, meta obj) ([]any, obj) {
				return []any{obj{"block_timestamp": ms}}, meta
			}, false},
			{"ambiguous empty page", 200, func(_ []any, meta obj) ([]any, obj) {
				meta["page_size"] = 0
				return []any{}, meta
			}, false},
			{"truncated envelope", 200, nil, false},
			{"transport failure", 0, nil, false},
			{"auth denial", 401, nil, false},
			{"quota denial", 429, nil, false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				c, err := NewClient("")
				if err != nil {
					t.Fatal(err)
				}
				c.origin = origin
				c.now = func() time.Time { return time.UnixMilli(ms) }
				c.genesisAt = c.now()
				c.pacer = newRequestPacer(0)
				calls := 0
				c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
					calls++
					q := r.URL.Query()
					if r.Method != http.MethodGet || r.URL.Path != path || q.Get("fingerprint") != saved ||
						q.Get("min_timestamp") != "1799999999999" || q.Get("max_timestamp") != "1800000000001" ||
						q.Get("only_confirmed") != "true" || q.Get("only_to") != "true" {
						t.Fatal("changed saved history query")
					}
					if tc.status == 0 {
						return nil, io.ErrUnexpectedEOF
					}
					rows := []any{row}
					meta := obj{"at": ms, "page_size": 1, "fingerprint": saved,
						"links": obj{"next": origin + path + "?fingerprint=" + saved}}
					if tc.edit != nil {
						rows, meta = tc.edit(rows, meta)
					}
					body, err := json.Marshal(obj{"success": true, "data": rows, "meta": meta})
					if err != nil {
						t.Fatal(err)
					}
					if tc.name == "truncated envelope" {
						body = body[:len(body)-1]
					}
					headers := make(http.Header)
					if tc.status == 429 {
						headers.Set("Retry-After", "7")
					}
					return &http.Response{StatusCode: tc.status, Header: headers,
						Body: io.NopCloser(strings.NewReader(string(body)))}, nil
				})
				page, err := c.HistoryPage(context.Background(), method, receiveHex, ms, ms+1, saved)
				if calls != 1 || len(page.TxIDs) != 0 || page.Next != "" || !errors.Is(err, ErrSource) ||
					errors.Is(err, ErrFingerprintCycle) != tc.cycle || errors.Is(err, ErrFingerprintExpired) {
					t.Fatalf("unproven coverage or wrong recovery decision: %#v %v", page, err)
				}
				if tc.status != 200 && tc.status != 0 {
					var failure *HTTPError
					if !errors.As(err, &failure) || failure.Status != tc.status ||
						(tc.status == 429 && failure.RetryDelay() != 7*time.Second) {
						t.Fatal("HTTP retry policy changed")
					}
				}
			})
		}
	}
}
