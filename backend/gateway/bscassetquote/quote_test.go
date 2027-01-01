package bscassetquote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var quoteNow = time.Date(2026, 12, 4, 6, 15, 0, 0, time.UTC)

func dexFixture(rate, stamp string) string {
	return fmt.Sprintf(`{"id":%q,"chain":"bsc","decimals":18,"summary":{"price_usd":%s},"last_updated":%q}`,
		"0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d", rate, stamp)
}

func krakenFixture(rate, rawTime string) string {
	return fmt.Sprintf(`{"error":[],"result":{"BNBUSD":[[%q,"0.250000",%s,"b","l","",61044952]],"last":"1688671969993150842"}}`,
		rate, rawTime)
}

func asUnix(at time.Time) string {
	return fmt.Sprintf("%d.%09d", at.Unix(), at.Nanosecond())
}

type fixtureTrip func(*http.Request) (*http.Response, error)

func (f fixtureTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func oneReply(t *testing.T, method, body string) (http.RoundTripper, *int) {
	t.Helper()
	calls := 0
	return fixtureTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		want := "https://api.dexpaprika.com/networks/bsc/tokens/0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"
		if method == BNBMethod {
			want = "https://api.kraken.com/0/public/Trades?pair=BNBUSD&count=1"
		}
		if calls != 1 || req.Method != http.MethodGet || req.URL.String() != want {
			t.Fatalf("unexpected quote request %s %s (call %d)", req.Method, req.URL, calls)
		}
		return &http.Response{
			StatusCode: 200,
			Header: http.Header{
				"Content-Type": {"application/json"}, "Date": {quoteNow.Format(http.TimeFormat)},
			},
			Body: io.NopCloser(strings.NewReader(body)),
		}, nil
	}), &calls
}

func TestPinnedAssetQuotesAcrossLocalHTTPS(t *testing.T) {
	now := func() time.Time { return quoteNow }
	usdcTime := quoteNow.Add(-82*time.Second + 123456789*time.Nanosecond)
	bnbTime := quoteNow.Add(-32*time.Second + 412345600*time.Nanosecond)
	const usdc = "0.9997110000000000001"
	const bnb = "614.080000010000001"
	var total atomic.Int32
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		total.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Accept") != "application/json" ||
			r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("API-Key") != "" {
			t.Errorf("unexpected HTTP offer to %s", r.Host)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch {
		case r.Host == "api.dexpaprika.com" && r.URL.RequestURI() ==
			"/networks/bsc/tokens/0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d":
			body := dexFixture(usdc, usdcTime.Format(time.RFC3339Nano))
			// A checksummed/mixed case rendering is the same address.
			body = strings.Replace(body, USDCContract, "0x"+strings.ToUpper(USDCContract[2:]), 1)
			_, _ = io.WriteString(w, body)
		case r.Host == "api.kraken.com" && r.URL.RequestURI() == "/0/public/Trades?pair=BNBUSD&count=1":
			_, _ = io.WriteString(w, krakenFixture(bnb, strings.TrimSuffix(asUnix(bnbTime), "00")))
		default:
			t.Errorf("unexpected pinned path %s%s", r.Host, r.URL.RequestURI())
			w.WriteHeader(404)
		}
	}))
	defer web.Close()
	tr := web.Client().Transport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	// Keep the exact production URL and Host, but physically use only the
	// loopback TLS fixture and its explicit test certificate trust.
	tr.TLSClientConfig.ServerName = "127.0.0.1"
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, web.Listener.Addr().String())
	}
	for _, want := range []Quote{
		{"usdc.bep20", usdc, "dexpaprika-bsc-usdc-usd-v1", usdcTime},
		{"bsc.bnb", bnb, "kraken-spot-bnb-usd-v1", bnbTime},
	} {
		got, err := fetch(context.Background(), want.Method, tr, now)
		if err != nil || got != want {
			t.Fatalf("method %s quote %+v want %+v err %v", want.Method, got, want, err)
		}
	}
	if total.Load() != 2 {
		t.Fatalf("expected one pinned request per rail, got %d", total.Load())
	}
}

func TestAssetQuoteRejectionByExactIdentityAndEvidence(t *testing.T) {
	at := quoteNow.Add(-time.Second)
	dex := dexFixture("0.99900", at.Format(time.RFC3339Nano))
	kraken := krakenFixture("602.10", asUnix(at))
	for _, tt := range []struct {
		method, name, body string
	}{
		{USDCMethod, "other-chain", strings.Replace(dex, `"bsc"`, `"ethereum"`, 1)},
		{USDCMethod, "other-contract", strings.Replace(dex, USDCContract, "0x55d398326f99059ff775485246999027b3197955", 1)},
		{USDCMethod, "six-decimal-token", strings.Replace(dex, `"decimals":18`, `"decimals":6`, 1)},
		{USDCMethod, "summary-chain-mismatch", strings.Replace(dex, `"summary":{`, `"summary":{"chain":"eth",`, 1)},
		{USDCMethod, "summary-id-mismatch", strings.Replace(dex, `"summary":{`, `"summary":{"id":"wrong",`, 1)},
		{USDCMethod, "summary-decimals-mismatch", strings.Replace(dex, `"summary":{`, `"summary":{"decimals":6,`, 1)},
		{USDCMethod, "duplicate-id", strings.Replace(dex, `"id":`, `"id":"wrong","id":`, 1)},
		{USDCMethod, "duplicate-chain", strings.Replace(dex, `"chain":`, `"chain":"bsc","chain":`, 1)},
		{USDCMethod, "duplicate-decimals", strings.Replace(dex, `"decimals":`, `"decimals":18,"decimals":`, 1)},
		{USDCMethod, "duplicate-summary", strings.Replace(dex, `"summary":`, `"summary":{},"summary":`, 1)},
		{USDCMethod, "duplicate-time", strings.Replace(dex, `"last_updated":`, `"last_updated":"bogus","last_updated":`, 1)},
		{USDCMethod, "duplicate-escaped-rate-key", strings.Replace(dex, `"price_usd":`, `"price_usd":1,"price\u005fusd":`, 1)},
		{USDCMethod, "quoted-price", dexFixture(`"1.0"`, at.Format(time.RFC3339Nano))},
		{USDCMethod, "exponent-price", dexFixture("1e0", at.Format(time.RFC3339Nano))},
		{USDCMethod, "zero-price", dexFixture("0.00", at.Format(time.RFC3339Nano))},
		{USDCMethod, "missing-time-cannot-use-header-date", strings.Split(dex, `,"last_updated"`)[0] + "}"},
		{USDCMethod, "time-data-overprecision", dexFixture("0.999", "2026-12-04T06:14:59.1234567890Z")},
		{USDCMethod, "future-by-one-nanosecond", dexFixture("0.999", quoteNow.Add(time.Nanosecond).Format(time.RFC3339Nano))},
		{BNBMethod, "wrong-spot-pair", strings.Replace(kraken, "BNBUSD", "BNBUSDT", 1)},
		{BNBMethod, "duplicate-pair", strings.Replace(kraken, `"BNBUSD":`, `"BNBUSD":[],"BNBUSD":`, 1)},
		{BNBMethod, "duplicate-cursor", strings.Replace(kraken, `"last":`, `"last":"1","last":`, 1)},
		{BNBMethod, "duplicate-error", strings.Replace(kraken, `"error":[]`, `"error":[],"error":[]`, 1)},
		{BNBMethod, "extra-pair", strings.Replace(kraken, `"last":`, `"USDTZUSD":[],"last":`, 1)},
		{BNBMethod, "two-rows", strings.Replace(kraken, `61044952]]`, `61044952],[]]`, 1)},
		{BNBMethod, "provider-error", strings.Replace(kraken, `"error":[]`, `"error":["EService:Unavailable"]`, 1)},
		{BNBMethod, "missing-rate", krakenFixture("", asUnix(at))},
		{BNBMethod, "nontext-rate", strings.Replace(kraken, `"602.10"`, `602.10`, 1)},
		{BNBMethod, "missing-time-does-not-use-cursor", krakenFixture("602.10", "null")},
		{BNBMethod, "quoted-time", krakenFixture("602.10", fmt.Sprintf("%q", asUnix(at)))},
		{BNBMethod, "overprecision-time", krakenFixture("602.10", asUnix(at)+"0")},
		{BNBMethod, "future-by-one-nanosecond", krakenFixture("602.10", asUnix(quoteNow.Add(time.Nanosecond)))},
	} {
		t.Run(tt.method+"/"+tt.name, func(t *testing.T) {
			tr, calls := oneReply(t, tt.method, tt.body)
			q, err := fetch(context.Background(), tt.method, tr, func() time.Time { return quoteNow })
			if q != (Quote{}) || !errors.Is(err, ErrEvidence) || *calls != 1 {
				t.Fatalf("invalid response led to quote %+v / %v, calls %d", q, err, *calls)
			}
		})
	}
}

func TestBothAssetsUseExactFiveMinuteCutoff(t *testing.T) {
	for _, method := range []string{USDCMethod, BNBMethod} {
		t.Run(method, func(t *testing.T) {
			for _, delta := range []time.Duration{0, -time.Nanosecond} {
				at := quoteNow.Add(-5*time.Minute + delta)
				body := dexFixture("0.9950", at.Format(time.RFC3339Nano))
				if method == BNBMethod {
					body = krakenFixture("615.21", asUnix(at))
				}
				tr, _ := oneReply(t, method, body)
				q, err := fetch(context.Background(), method, tr, func() time.Time { return quoteNow })
				if delta == 0 && (err != nil || q.ObservedAt != at || q.Method != method) {
					t.Fatalf("valid exact cutoff failed: %+v %v", q, err)
				}
				if delta < 0 && (!errors.Is(err, ErrStale) || q != (Quote{})) {
					t.Fatalf("stale price was admitted: %+v %v", q, err)
				}
			}
		})
	}
}

func TestBoundedTransportNeverRedirectsOrSubstitutesOtherMethod(t *testing.T) {
	tr := fixtureTrip(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("unsupported or canceled method requested %s", req.URL)
		return nil, ErrUnavailable
	})
	for _, method := range []string{"", "usdt.bep20", "usdt.ton", "BNB", "https://untrusted.example"} {
		q, err := fetch(context.Background(), method, tr, time.Now)
		if q != (Quote{}) || !errors.Is(err, ErrMethod) {
			t.Fatalf("unsupported method did not fail closed: %+v %v", q, err)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fetch(cancelled, BNBMethod, tr, time.Now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("wrong canceled error: %v", err)
	}

	for _, tt := range []struct {
		name   string
		status int
		header http.Header
		body   string
		want   error
	}{
		{"redirect", 302, http.Header{"Location": {"https://other.example/quote"}}, "", ErrUnavailable},
		{"provider-429", 429, http.Header{}, "", ErrUnavailable},
		{"provider-503", 503, http.Header{}, "", ErrUnavailable},
		{"wrong-mime", 200, http.Header{"Content-Type": {"text/plain"}}, "", ErrEvidence},
		{"compression", 200, http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}, "", ErrEvidence},
		{"partial", 200, http.Header{"Content-Type": {"application/json"}, "Content-Range": {"bytes 0-1/17"}}, "", ErrEvidence},
		{"body-limit", 200, http.Header{"Content-Type": {"application/json"}}, strings.Repeat(" ", 4<<10+1), ErrEvidence},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests := 0
			server := fixtureTrip(func(req *http.Request) (*http.Response, error) {
				requests++
				if req.URL.String() != bnbURL || requests != 1 {
					t.Fatalf("unexpected retry, redirect, or other asset: %s", req.URL)
				}
				return &http.Response{
					StatusCode: tt.status, Header: tt.header, Body: io.NopCloser(strings.NewReader(tt.body)),
				}, nil
			})
			q, err := fetch(context.Background(), BNBMethod, server, func() time.Time { return quoteNow })
			if q != (Quote{}) || !errors.Is(err, tt.want) || requests != 1 {
				t.Fatalf("transport did not fail closed: %+v %v / %d", q, err, requests)
			}
		})
	}
	t.Run("caller-budget-and-redaction", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		requests := 0
		server := fixtureTrip(func(req *http.Request) (*http.Response, error) {
			requests++
			<-req.Context().Done()
			return nil, errors.New("synthetic upstream credential must not be leaked")
		})
		q, err := fetch(ctx, BNBMethod, server, func() time.Time { return quoteNow })
		if q != (Quote{}) || !errors.Is(err, ErrUnavailable) || requests != 1 || strings.Contains(err.Error(), "credential") {
			t.Fatalf("transport did not time out safely: %+v %v / %d", q, err, requests)
		}
	})
}
