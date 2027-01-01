package utxoquote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func marketReply(status int, wire string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(wire)),
	}
}

func coinbaseWire(rate, stamp string) string {
	return fmt.Sprintf(`{"trade_id":86326522,"price":%q,"size":"0.00698254","time":%q,"bid":"100.00"}`, rate, stamp)
}

func krakenWire(pair, rate, stamp string) string {
	return fmt.Sprintf(`{"error":[],"result":{%q:[[%q,"0.250000",%s,"b","l","",61044952]],"last":"1688671969993150842"}}`, pair, rate, stamp)
}

func TestFetchUTXOQuoteUsesPinnedMarketsAndExecutedTradeTime(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	primaryAt := now.Add(-25*time.Second + 123456789*time.Nanosecond)
	secondaryAt := now.Add(-50*time.Second + 123456789*time.Nanosecond)
	for _, tc := range []struct {
		name, method, primaryProduct, secondaryQuery, secondaryPair, sourceVersion string
		fallback                                                                   bool
	}{
		{"Bitcoin primary", "bitcoin.btc", "BTC-USD", "XBTUSD", "XXBTZUSD", "coinbase-exchange-btc-usd-ticker-v1", false},
		{"Litecoin primary", "litecoin.ltc", "LTC-USD", "LTCUSD", "XLTCZUSD", "coinbase-exchange-ltc-usd-ticker-v1", false},
		{"Bitcoin fallback", "bitcoin.btc", "BTC-USD", "XBTUSD", "XXBTZUSD", "kraken-spot-btc-usd-v1", true},
		{"Litecoin fallback", "litecoin.ltc", "LTC-USD", "LTCUSD", "XLTCZUSD", "kraken-spot-ltc-usd-v1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodGet || req.URL.User != nil || req.Header.Get("Accept") != "application/json" ||
					req.Header.Get("Accept-Encoding") != "identity" || req.Header.Get("Authorization") != "" ||
					req.Header.Get("Cookie") != "" || req.Header.Get("API-Key") != "" {
					t.Fatal("invalid public market request")
				}
				if _, ok := req.Context().Deadline(); !ok {
					t.Fatal("unbounded request")
				}
				switch {
				case calls == 1 && req.URL.String() == "https://api.exchange.coinbase.com/products/"+tc.primaryProduct+"/ticker":
					if tc.fallback {
						redirect := marketReply(http.StatusFound, "")
						redirect.Header.Set("Location", "https://other.invalid/spot")
						return redirect, nil
					}
					return marketReply(http.StatusOK, coinbaseWire("125.3000000000", primaryAt.Format(time.RFC3339Nano))), nil
				case calls == 2 && tc.fallback && req.URL.String() == "https://api.kraken.com/0/public/Trades?pair="+tc.secondaryQuery+"&count=1":
					stamp := fmt.Sprintf("%d.%09d", secondaryAt.Unix(), secondaryAt.Nanosecond())
					return marketReply(http.StatusOK, krakenWire(tc.secondaryPair, "126.0000000100", stamp)), nil
				default:
					t.Fatalf("unexpected request %d to %s", calls, req.URL)
					return nil, ErrUnavailable
				}
			})
			want := Quote{Method: tc.method, RateUSDPerAsset: "125.3", SourceVersion: tc.sourceVersion, ObservedAt: primaryAt}
			wantCalls := 1
			if tc.fallback {
				want.RateUSDPerAsset, want.ObservedAt = "126.00000001", secondaryAt
				wantCalls = 2
			}
			got, err := fetch(context.Background(), tc.method, tr, func() time.Time { return now })
			if err != nil || got != want || calls != wantCalls {
				t.Fatalf("quote %+v, want %+v, calls %d, err %v", got, want, calls, err)
			}
		})
	}
}

func TestFetchUTXOQuoteRejectsStaleFutureAndAmbiguousEvidence(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-MaxAge)
	oldestFresh := cutoff.Add(time.Nanosecond)
	krakenStamp := fmt.Sprintf("%d.%09d", oldestFresh.Unix(), oldestFresh.Nanosecond())
	valid := coinbaseWire("150.00", oldestFresh.Format(time.RFC3339Nano))
	for _, tc := range []struct {
		name, coinbase, kraken string
		wantVersion            string
	}{
		{"one nanosecond before expiration", valid, "", CoinbaseLTCSourceVersion},
		{"expired exactly at cutoff", coinbaseWire("150", cutoff.Format(time.RFC3339Nano)), krakenWire("XLTCZUSD", "151", fmt.Sprint(cutoff.Unix())), ""},
		{"stale primary", coinbaseWire("150", cutoff.Add(-time.Nanosecond).Format(time.RFC3339Nano)), krakenWire("XLTCZUSD", "151", krakenStamp), KrakenLTCSourceVersion},
		{"future primary", coinbaseWire("150", now.Add(time.Nanosecond).Format(time.RFC3339Nano)), "", ""},
		{"duplicate price", strings.Replace(valid, `"price":`, `"pric\u0065":"10","price":`, 1), "", ""},
		{"duplicate pair", "", strings.Replace(krakenWire("XLTCZUSD", "151", krakenStamp), `"XLTCZUSD":`, `"XLTCZUSD":[],"XLTCZUSD":`, 1), ""},
		{"wrong Kraken market", "", krakenWire("XXBTZUSD", "151", krakenStamp), ""},
		{"missing executed time", strings.Replace(valid, `"time":`, `"other":`, 1), krakenWire("XLTCZUSD", "151", "null"), ""},
		{"oversized body", valid + strings.Repeat(" ", bodyLimit), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				res := marketReply(http.StatusOK, tc.kraken)
				if req.URL.Host == "api.exchange.coinbase.com" {
					res = marketReply(http.StatusOK, tc.coinbase)
				}
				res.Header.Set("Date", now.Format(http.TimeFormat))
				return res, nil
			})
			got, err := fetch(context.Background(), "litecoin.ltc", tr, func() time.Time { return now })
			if tc.wantVersion == "" {
				if got != (Quote{}) || !errors.Is(err, ErrUnavailable) || calls != 2 {
					t.Fatalf("rejected evidence yielded %+v, calls %d, err %v", got, calls, err)
				}
			} else if err != nil || got.SourceVersion != tc.wantVersion || got.ObservedAt != oldestFresh {
				t.Fatalf("cutoff trade refused: %+v, calls %d, err %v", got, calls, err)
			}
		})
	}
}

func TestUTXOQuoteRateNeverRoundsOrUsesFloat(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"0.0000000100", "0.00000001"}, {"1000000000.000000000", "1000000000"}, {"999999999.99999999", "999999999.99999999"},
		{"1000000000.00000001", ""}, {"1000000001", ""}, {"0.000000001", ""}, {"1.3e-5", ""},
		{"0.00000", ""}, {"-3.00", ""}, {"0.3 ", ""}, {"+0.3", ""}, {"0.", ""}, {".3", ""},
	} {
		got, ok := canonicalRate(tc.raw)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("rate %q became %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestUTXOQuoteStopsAtParentCancellationAndRedactsErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		cancel()
		return nil, errors.New("synthetic provider body must stay private")
	})
	if _, err := fetch(ctx, "bitcoin.btc/other", tr, time.Now); !errors.Is(err, ErrMethod) || calls != 0 {
		t.Fatal("unknown method triggered network I/O")
	}
	got, err := fetch(ctx, "bitcoin.btc", tr, time.Now)
	if got != (Quote{}) || err != ErrUnavailable || calls != 1 {
		t.Fatalf("canceled request produced %+v, calls %d, err %v", got, calls, err)
	}
}
