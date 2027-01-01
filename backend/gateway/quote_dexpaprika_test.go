package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

var bscQuoteNow = time.Date(2026, 12, 4, 6, 15, 0, 0, time.UTC)

func dexBSCFixture(rate string, at time.Time) string {
	return fmt.Sprintf(`{"id":%q,"chain":"bsc","decimals":18,"summary":{"price_usd":%s},"last_updated":%q}`,
		orderstore.TokenContract, rate, at.Format(time.RFC3339Nano))
}

func exchangeBSCFixture(rate string, at time.Time) string {
	return fmt.Sprintf(`{"trade_id":981234,"price":%q,"time":%q,"bid":"0.9998","ask":"1.0000"}`,
		rate, at.Format(time.RFC3339Nano))
}

type bscQuoteResponse struct {
	status int
	body   string
	err    error
}

type bscQuoteRoundTripper func(*http.Request) (*http.Response, error)

func (f bscQuoteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func bscFixtureTransport(t *testing.T, replies []bscQuoteResponse) (http.RoundTripper, *int) {
	t.Helper()
	var n int
	tr := bscQuoteRoundTripper(func(req *http.Request) (*http.Response, error) {
		t.Helper()
		paths := []string{
			"https://api.dexpaprika.com/networks/bsc/tokens/0x55d398326f99059ff775485246999027b3197955",
			"https://api.exchange.coinbase.com/products/USDT-USD/ticker",
			"https://api.kraken.com/0/public/Trades?pair=USDTUSD&count=1",
		}
		if n >= len(replies) || n >= len(paths) {
			t.Fatalf("unexpected request %s", req.URL)
		}
		if req.URL.String() != paths[n] || req.Method != http.MethodGet ||
			req.Header.Get("Accept") != "application/json" || req.Header.Get("Accept-Encoding") != "identity" ||
			req.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		reply := replies[n]
		n++
		if reply.err != nil {
			return nil, reply.err
		}
		return &http.Response{
			StatusCode: reply.status,
			Header:     http.Header{"Content-Type": {"application/json"}, "Location": {"https://untrusted.example/quote"}},
			Body:       io.NopCloser(strings.NewReader(reply.body)),
		}, nil
	})
	return tr, &n
}

func TestBSCQuoteUsesPrimaryWithoutConversionOrReserve(t *testing.T) {
	const rate = "0.9992330000000000000001"
	at := bscQuoteNow.Add(-77*time.Second - 321*time.Millisecond)
	tr, calls := bscFixtureTransport(t, []bscQuoteResponse{{status: 200, body: dexBSCFixture(rate, at)}})
	q, err := fetchBSCQuote(context.Background(), tr, func() time.Time { return bscQuoteNow })
	if err != nil || *calls != 1 || q.RateUSDPerUSDT != rate || q.SourceVersion != "dexpaprika-bsc-usdt-usd-v1" ||
		q.ObservedAt != at {
		t.Fatalf("unexpected primary quote: %+v, calls %d, err %v", q, *calls, err)
	}
}

func TestBSCQuoteCoinbasePriorityAndNoUnsafeFallback(t *testing.T) {
	fresh := bscQuoteNow.Add(-40 * time.Second)
	reserve := bscQuoteResponse{status: 200, body: exchangeBSCFixture("1.00009000000000000001", fresh)}
	for _, tc := range []struct {
		name    string
		primary bscQuoteResponse
	}{
		{"403", bscQuoteResponse{status: 403}},
		{"429", bscQuoteResponse{status: 429}},
		{"503", bscQuoteResponse{status: 503}},
		{"timeout", bscQuoteResponse{err: context.DeadlineExceeded}},
		{"stale", bscQuoteResponse{status: 200, body: dexBSCFixture("0.99", bscQuoteNow.Add(-5*time.Minute-time.Nanosecond))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, calls := bscFixtureTransport(t, []bscQuoteResponse{tc.primary, reserve})
			q, err := fetchBSCQuote(context.Background(), tr, func() time.Time { return bscQuoteNow })
			if err != nil || *calls != 2 || q.RateUSDPerUSDT != "1.00009000000000000001" ||
				q.SourceVersion != "coinbase-exchange-usdt-usd-bsc-reference-v1" || q.ObservedAt != fresh {
				t.Fatalf("unexpected fallback quote: %+v, calls %d, err %v", q, *calls, err)
			}
		})
	}
	for _, tc := range []struct {
		name        string
		reserve     bscQuoteResponse
		recoverable bool
	}{
		{"503", bscQuoteResponse{status: 503}, true},
		{"stale", bscQuoteResponse{status: 200, body: exchangeBSCFixture("1.02", bscQuoteNow.Add(-6*time.Minute))}, true},
		{"future", bscQuoteResponse{status: 200, body: exchangeBSCFixture("1.02", bscQuoteNow.Add(time.Second))}, false},
		{"wrong-pair", bscQuoteResponse{status: 200, body: strings.Replace(reserve.body, `"trade_id"`, `"product_id":"TON-USD","trade_id"`, 1)}, false},
		{"bad-exact-rate", bscQuoteResponse{status: 200, body: exchangeBSCFixture("1e0", fresh)}, false},
	} {
		t.Run("reserve-refused/"+tc.name, func(t *testing.T) {
			replies := []bscQuoteResponse{{status: 403}, tc.reserve}
			if tc.recoverable {
				replies = append(replies, bscQuoteResponse{status: 503})
			}
			tr, calls := bscFixtureTransport(t, replies)
			q, err := fetchBSCQuote(context.Background(), tr, func() time.Time { return bscQuoteNow })
			if err == nil || *calls != len(replies) || q != (orderstore.Quote{}) {
				t.Fatalf("unsafe issuance: %+v, calls %d, err %v", q, *calls, err)
			}
		})
	}
}

func TestBSCQuoteDoesNotMaskContradictoryEvidence(t *testing.T) {
	fresh := dexBSCFixture("0.999233", bscQuoteNow)
	for _, tc := range []struct {
		name string
		r    bscQuoteResponse
	}{
		{"wrong-contract", bscQuoteResponse{status: 200, body: strings.Replace(fresh, "0x55d3", "0x1111", 1)}},
		{"wrong-chain", bscQuoteResponse{status: 200, body: strings.Replace(fresh, `"bsc"`, `"ton"`, 1)}},
		{"wrong-scale", bscQuoteResponse{status: 200, body: strings.Replace(fresh, `"decimals":18`, `"decimals":6`, 1)}},
		{"duplicate-rate", bscQuoteResponse{status: 200, body: strings.Replace(fresh, `"price_usd":`, `"price_usd":1,"price_usd":`, 1)}},
		{"quoted-rate", bscQuoteResponse{status: 200, body: dexBSCFixture(`"1.00"`, bscQuoteNow)}},
		{"zero-rate", bscQuoteResponse{status: 200, body: dexBSCFixture("0.00", bscQuoteNow)}},
		{"exponent-rate", bscQuoteResponse{status: 200, body: dexBSCFixture("1e0", bscQuoteNow)}},
		{"future", bscQuoteResponse{status: 200, body: dexBSCFixture("0.99", bscQuoteNow.Add(time.Nanosecond))}},
		{"trailing-json", bscQuoteResponse{status: 200, body: fresh + `{"summary":{}}`}},
		{"oversized", bscQuoteResponse{status: 200, body: fresh + strings.Repeat(" ", bscQuoteBodyLimit)}},
		{"redirect", bscQuoteResponse{status: 302}},
		{"invalid-TLS", bscQuoteResponse{err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, calls := bscFixtureTransport(t, []bscQuoteResponse{tc.r})
			q, err := fetchBSCQuote(context.Background(), tr, func() time.Time { return bscQuoteNow })
			if !errors.Is(err, errBSCQuoteEvidence) || *calls != 1 || q != (orderstore.Quote{}) {
				t.Fatalf("invalid primary did not fail closed: %+v, calls %d, err %v", q, *calls, err)
			}
		})
	}
}

func TestBSCQuoteDoesNotStartFallbackAfterCallerDeadline(t *testing.T) {
	n := 0
	tr := bscQuoteRoundTripper(func(req *http.Request) (*http.Response, error) {
		n++
		if n != 1 {
			t.Fatal("started fallback after caller deadline")
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	quote, err := fetchBSCQuote(ctx, tr, func() time.Time { return bscQuoteNow })
	if n != 1 || err == nil || quote != (orderstore.Quote{}) {
		t.Fatalf("unexpected expiry result: %+v, calls %d, err %v", quote, n, err)
	}
}

func TestBSCQuoteFallbackAfterActualPrimaryTimeout(t *testing.T) {
	t.Parallel()
	const fallback = `{"trade_id":42,"price":"0.99000000000000000001","time":"2026-12-04T06:14:50Z"}`
	n := 0
	tr := bscQuoteRoundTripper(func(req *http.Request) (*http.Response, error) {
		n++
		switch req.URL.String() {
		case bscQuoteURL:
			<-req.Context().Done()
			return nil, req.Context().Err()
		case bscReserveURL:
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(fallback)),
			}, nil
		default:
			t.Fatal("unexpected quote endpoint")
			return nil, errors.New("unexpected quote endpoint")
		}
	})
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	q, err := fetchBSCQuote(ctx, tr, func() time.Time { return bscQuoteNow })
	elapsed := time.Since(start)
	if elapsed < bscPrimaryBudget || elapsed >= 7*time.Second || n != 2 ||
		err != nil || q.SourceVersion != bscReserveSource || q.RateUSDPerUSDT != "0.99000000000000000001" {
		t.Fatalf("fallback lost its budget: quote %+v, requests %d, elapsed %s, err %v", q, n, elapsed, err)
	}
}
