package gateway

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestCoinbaseTONTickerPreservesExactRateAndTime(t *testing.T) {
	now := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	stamp := "2026-12-04T03:58:00.123456Z"
	for _, tc := range []struct {
		method, product, price, version, payableRaw string
	}{
		{orderstore.TONNativeMethod, "TON-USD", "2.500000000", "coinbase-exchange-ton-usd-ticker-v1", "4000000000"},
		{orderstore.TONUSDTMethod, "USDT-USD", "0.800000", "coinbase-exchange-usdt-usd-ticker-v1", "12500000"},
	} {
		t.Run(tc.product, func(t *testing.T) {
			p, ok := tonProduct(tc.method)
			if !ok || p.id != tc.product {
				t.Fatal("wrong exchange product")
			}
			raw := []byte(fmt.Sprintf(`{"trade_id":9007199254740993,"price":%q,"time":%q,"size":"1.25","bid":"0.1","ask":"3","volume":"1000"}`, tc.price, stamp))
			q, err := parseTONTicker(raw, now, p)
			if err != nil || q.RateUSDPerAsset != tc.price || q.SourceVersion != tc.version || q.ObservedAt.Format(time.RFC3339Nano) != stamp {
				t.Fatalf("quote %+v: %v", q, err)
			}
			if actual, _, e := p.calculate("10.00", q.RateUSDPerAsset); e != nil || actual != tc.payableRaw {
				t.Fatalf("changed invoice arithmetic: %s, %v", actual, e)
			}
		})
	}
}

func TestCoinbaseTONTickerFailsClosed(t *testing.T) {
	now := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	p, _ := tonProduct(orderstore.TONNativeMethod)
	ticker := func(price, stamp, rest string) string {
		return fmt.Sprintf(`{"trade_id":123,"price":%s,"time":%q%s}`, price, stamp, rest)
	}
	const good = "2026-12-04T03:58:00Z"
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"five minutes exactly", ticker(`"2"`, "2026-12-04T03:55:00Z", ""), nil},
		{"one minute ahead exactly", ticker(`"2"`, "2026-12-04T04:01:00Z", ""), nil},
		{"matching optional product", ticker(`"2"`, good, `,"product_id":"TON-USD"`), nil},
		{"stale", ticker(`"2"`, "2026-12-04T03:54:59.999999999Z", ""), errTONQuoteStale},
		{"future", ticker(`"2"`, "2026-12-04T04:01:00.000000001Z", ""), errTONQuoteStale},
		{"missing effective timestamp", ticker(`"2"`, "", ""), errTONQuoteUnavailable},
		{"non UTC", ticker(`"2"`, "2026-12-04T06:58:00+03:00", ""), errTONQuoteUnavailable},
		{"numeric price", ticker("2", good, ""), errTONQuoteUnavailable},
		{"float exponent", ticker(`"2e0"`, good, ""), errTONQuoteUnavailable},
		{"zero price", ticker(`"0.0000"`, good, ""), errTONQuoteUnavailable},
		{"negative price", ticker(`"-1.5"`, good, ""), errTONQuoteUnavailable},
		{"duplicate price", ticker(`"2"`, good, `,"price":"3"`), errTONQuoteUnavailable},
		{"duplicate time", ticker(`"2"`, good, `,"time":"2026-12-04T03:59:00Z"`), errTONQuoteUnavailable},
		{"wrong product", ticker(`"2"`, good, `,"product_id":"USDT-USD"`), errTONQuoteUnavailable},
		{"missing integer trade", `{"price":"2","time":"2026-12-04T03:58:00Z"}`, errTONQuoteUnavailable},
		{"numeric trade encoded as string", `{"trade_id":"123","price":"2","time":"2026-12-04T03:58:00Z"}`, errTONQuoteUnavailable},
		{"trailing content", ticker(`"2"`, good, "") + "{}", errTONQuoteUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTONTicker([]byte(tc.body), now, p)
			if !errors.Is(err, tc.want) || (tc.want != nil && got != (orderstore.TONQuote{})) {
				t.Fatalf("got %+v and %v, want %v", got, err, tc.want)
			}
		})
	}
}

type tonQuoteRoundTripFunc func(*http.Request) (*http.Response, error)

func (f tonQuoteRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCoinbaseTONQuoteFetchUsesPinnedRailWithoutFallback(t *testing.T) {
	calls := []string{}
	transport := tonQuoteRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != "api.exchange.coinbase.com" || r.Header.Get("Accept") != "application/json" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL)
		}
		calls = append(calls, r.URL.RequestURI())
		switch r.URL.RequestURI() {
		case "/products/TON-USD/ticker":
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(""))}, nil
		case "/products/USDT-USD/ticker":
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
				`{"trade_id":123,"price":"0.998000","time":%q}`, time.Now().UTC().Format(time.RFC3339Nano))))}, nil
		default:
			t.Fatalf("unexpected route %s", r.URL.RequestURI())
			return nil, errors.New("unexpected route")
		}
	})
	ctx := t.Context()
	if q, err := fetchTONRailQuote(ctx, orderstore.TONNativeMethod, transport); !errors.Is(err, errTONQuoteUnavailable) || q.RateUSDPerAsset != "" || len(calls) != 1 {
		t.Fatalf("failed GRAM tried a fallback: %+v %v %v", q, err, calls)
	}
	if q, err := fetchTONRailQuote(ctx, orderstore.TONUSDTMethod, transport); err != nil || q.RateUSDPerAsset != "0.998000" || len(calls) != 2 {
		t.Fatalf("GRAM failure affected USDT: %+v %v %v", q, err, calls)
	}
	if _, err := fetchTONRailQuote(ctx, "usdt.bep20", transport); !errors.Is(err, errTONQuoteUnavailable) || len(calls) != 2 {
		t.Fatalf("non-TON rail contacted Coinbase: %v %v", err, calls)
	}
}

func TestCoinbaseTONQuoteFetchRefusesRedirectAndOversize(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusOK} {
		calls := 0
		transport := tonQuoteRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Host != "api.exchange.coinbase.com" {
				t.Fatalf("followed redirect to %s", r.URL.Host)
			}
			return &http.Response{StatusCode: status,
				Header: http.Header{"Location": {"https://example.org/other"}},
				Body:   io.NopCloser(strings.NewReader(strings.Repeat(" ", maxTONTickerBytes+1)))}, nil
		})
		if _, err := fetchTONRailQuote(t.Context(), orderstore.TONNativeMethod, transport); !errors.Is(err, errTONQuoteUnavailable) || calls != 1 {
			t.Fatalf("status %d: calls %d, error %v", status, calls, err)
		}
	}
}
