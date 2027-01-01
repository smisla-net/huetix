package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func krakenBSCFixture(rate, utc string) string {
	return fmt.Sprintf(`{"error":[],"result":{"USDTZUSD":[[%q,"150.000",%s,"b","m","",61044952]],"last":"1688671969993150842"}}`, rate, utc)
}

func unixDecimal(at time.Time) string {
	return fmt.Sprintf("%d.%09d", at.Unix(), at.Nanosecond())
}

func TestBSCQuoteKrakenLosslessWireAndFreshness(t *testing.T) {
	const rate = "0.99800010000000000001"
	fresh := bscQuoteNow.Add(-19*time.Second + 123456789*time.Nanosecond)
	valid := krakenBSCFixture(rate, unixDecimal(fresh))
	for _, tc := range []struct {
		name string
		body string
		at   time.Time
	}{
		{"nanoseconds-not-last-cursor", valid, fresh},
		{"sell-limit-and-string-misc", strings.Replace(valid, `,"b","m","",`, `,"s","l","fixture-flag",`, 1), fresh},
		{"exact-cutoff", krakenBSCFixture(rate, unixDecimal(bscQuoteNow.Add(-bscQuoteMaxAge))), bscQuoteNow.Add(-bscQuoteMaxAge)},
		{"plain-integer", krakenBSCFixture(rate, fmt.Sprint(bscQuoteNow.Unix())), bscQuoteNow},
		{"short-fraction-padded-exactly", krakenBSCFixture(rate, fmt.Sprintf("%d.14", fresh.Unix())), time.Unix(fresh.Unix(), 140000000).UTC()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quote, err := parseBSCKraken([]byte(tc.body), bscQuoteNow)
			if err != nil || quote.RateUSDPerUSDT != rate || quote.ObservedAt != tc.at ||
				quote.SourceVersion != "kraken-spot-usdt-usd-bsc-reference-v1" {
				t.Fatalf("incorrect exact market reference: %+v expected UTC %s, %v", quote, tc.at, err)
			}
		})
	}
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"stale-by-a-nanosecond", krakenBSCFixture(rate, unixDecimal(bscQuoteNow.Add(-bscQuoteMaxAge-time.Nanosecond))), errBSCQuoteStale},
		{"future-by-a-nanosecond", krakenBSCFixture(rate, unixDecimal(bscQuoteNow.Add(time.Nanosecond))), errBSCQuoteEvidence},
		{"wrong-alias", strings.Replace(valid, "USDTZUSD", "USDCZUSD", 1), errBSCQuoteEvidence},
		{"wrong-display-alias", strings.Replace(valid, "USDTZUSD", "USDT/USD", 1), errBSCQuoteEvidence},
		{"extra-pair", strings.Replace(valid, `"last":`, `"USDCZUSD":[],"last":`, 1), errBSCQuoteEvidence},
		{"duplicate-alias", strings.Replace(valid, `"USDTZUSD":`, `"USDTZUSD":[],"USDTZUSD":`, 1), errBSCQuoteEvidence},
		{"duplicate-error", strings.Replace(valid, `"error":[]`, `"error":[],"error":[]`, 1), errBSCQuoteEvidence},
		{"multiple-trades", strings.Replace(valid, `61044952]]`, `61044952],[]]`, 1), errBSCQuoteEvidence},
		{"error-list", strings.Replace(valid, `"error":[]`, `"error":["EService:Unavailable"]`, 1), errBSCQuoteEvidence},
		{"null-error-list", strings.Replace(valid, `"error":[]`, `"error":null`, 1), errBSCQuoteEvidence},
		{"missing-trade-id", strings.Replace(valid, ",61044952", "", 1), errBSCQuoteEvidence},
		{"quoted-id", strings.Replace(valid, "61044952", `"61044952"`, 1), errBSCQuoteEvidence},
		{"quoted-time", krakenBSCFixture(rate, fmt.Sprintf("%q", unixDecimal(fresh))), errBSCQuoteEvidence},
		{"extra-precision-not-rounded", krakenBSCFixture(rate, unixDecimal(fresh)+"1"), errBSCQuoteEvidence},
		{"exponent-time", krakenBSCFixture(rate, unixDecimal(fresh)+"e0"), errBSCQuoteEvidence},
		{"negative-time", krakenBSCFixture(rate, "-"+unixDecimal(fresh)), errBSCQuoteEvidence},
		{"exponent-rate", krakenBSCFixture("1e0", unixDecimal(fresh)), errBSCQuoteEvidence},
		{"nontext-rate", strings.Replace(valid, `"`+rate+`"`, rate, 1), errBSCQuoteEvidence},
		{"zero-rate", krakenBSCFixture("0.000000000", unixDecimal(fresh)), errBSCQuoteEvidence},
		{"zero-volume", strings.Replace(valid, `"150.000"`, `"0.000"`, 1), errBSCQuoteEvidence},
		{"negative-volume", strings.Replace(valid, `"150.000"`, `"-1.5"`, 1), errBSCQuoteEvidence},
		{"nontext-volume", strings.Replace(valid, `"150.000"`, `150.000`, 1), errBSCQuoteEvidence},
		{"exponent-volume", strings.Replace(valid, `"150.000"`, `"1.5e2"`, 1), errBSCQuoteEvidence},
		{"null-side", strings.Replace(valid, `,"b",`, `,null,`, 1), errBSCQuoteEvidence},
		{"empty-side", strings.Replace(valid, `,"b",`, `,"",`, 1), errBSCQuoteEvidence},
		{"object-order-type", strings.Replace(valid, `,"m",`, `,{},`, 1), errBSCQuoteEvidence},
		{"empty-order-type", strings.Replace(valid, `,"m",`, `,"",`, 1), errBSCQuoteEvidence},
		{"null-misc", strings.Replace(valid, `,"",61044952`, `,null,61044952`, 1), errBSCQuoteEvidence},
		{"numeric-misc", strings.Replace(valid, `,"",61044952`, `,0,61044952`, 1), errBSCQuoteEvidence},
		{"body-limit", valid + strings.Repeat(" ", 4<<10), errBSCQuoteEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quote, err := parseBSCKraken([]byte(tc.body), bscQuoteNow)
			if !errors.Is(err, tc.want) || quote != (orderstore.Quote{}) {
				t.Fatalf("invalid evidence returned quote %+v %v, wanted %v", quote, err, tc.want)
			}
		})
	}
}

func TestBSCQuoteKrakenOnlyAfterRecoverablePriorSources(t *testing.T) {
	const rate = "0.999234"
	quoteAt := bscQuoteNow.Add(-5*time.Second + time.Nanosecond)
	kraken := bscQuoteResponse{status: 200, body: krakenBSCFixture(rate, unixDecimal(quoteAt))}
	coinbaseStale := bscQuoteResponse{status: 200, body: exchangeBSCFixture("1.002", bscQuoteNow.Add(-bscQuoteMaxAge-time.Second))}
	for _, tc := range []struct {
		name    string
		replies []bscQuoteResponse
		want    error
	}{
		{"403-then-stale", []bscQuoteResponse{{status: 403}, coinbaseStale, kraken}, nil},
		{"stale-then-429", []bscQuoteResponse{
			{status: 200, body: dexBSCFixture("1.001", bscQuoteNow.Add(-bscQuoteMaxAge-time.Second))}, {status: 429}, kraken,
		}, nil},
		{"two-outages-then-latest", []bscQuoteResponse{{status: 503}, {err: context.DeadlineExceeded}, kraken}, nil},
		{"all-sources-down", []bscQuoteResponse{{status: 403}, {status: 503}, {status: 503}}, errBSCQuoteUnavailable},
		{"last-source-is-stale", []bscQuoteResponse{
			{status: 403}, {status: 503}, {status: 200, body: krakenBSCFixture(rate, unixDecimal(bscQuoteNow.Add(-6*time.Minute)))},
		}, errBSCQuoteStale},
		{"bad-coinbase-stops-before-kraken", []bscQuoteResponse{
			{status: 503}, {status: 200, body: strings.Replace(exchangeBSCFixture("1.002", quoteAt), `"trade_id"`, `"product_id":"TON-USD","trade_id"`, 1)},
		}, errBSCQuoteEvidence},
		{"bad-kraken-has-no-peg-or-retry", []bscQuoteResponse{
			{status: 503}, {status: 503}, {status: 200, body: krakenBSCFixture(rate, `"1700000000"`)},
		}, errBSCQuoteEvidence},
		{"zero-volume-kraken-has-no-peg-or-retry", []bscQuoteResponse{
			{status: 503}, {status: 503}, {status: 200, body: strings.Replace(kraken.body, `"150.000"`, `"0.000"`, 1)},
		}, errBSCQuoteEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, calls := bscFixtureTransport(t, tc.replies)
			quote, err := fetchBSCQuote(context.Background(), tr, func() time.Time { return bscQuoteNow })
			wantQuote := orderstore.Quote{}
			if tc.want == nil {
				wantQuote = orderstore.Quote{RateUSDPerUSDT: rate, SourceVersion: bscKrakenSource, ObservedAt: quoteAt}
			}
			if !errors.Is(err, tc.want) || quote != wantQuote || *calls != len(tc.replies) {
				t.Fatalf("unexpected three-source resolution: %+v requests %d err %v", quote, *calls, err)
			}
		})
	}
}

func TestBSCQuoteKrakenHasTimeAfterTwoActualTimeouts(t *testing.T) {
	t.Parallel()
	var calls []string
	tr := bscQuoteRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.URL.String())
		if req.URL.String() != bscKrakenURL {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(krakenBSCFixture("0.991", unixDecimal(bscQuoteNow)))),
		}, nil
	})
	start := time.Now()
	quote, err := fetchBSCQuote(context.Background(), tr, func() time.Time { return bscQuoteNow })
	elapsed := time.Since(start)
	if err != nil || quote.SourceVersion != bscKrakenSource || quote.RateUSDPerUSDT != "0.991" ||
		strings.Join(calls, ",") != strings.Join([]string{bscQuoteURL, bscReserveURL, bscKrakenURL}, ",") ||
		elapsed < bscPrimaryBudget+bscCoinbaseBudget || elapsed >= bscQuoteBudget {
		t.Fatalf("third venue lost bounded budget: %+v elapsed %s calls %v: %v", quote, elapsed, calls, err)
	}
}

func TestBSCQuoteNeverStartsKrakenAfterCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests := 0
	tr := bscQuoteRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		switch req.URL.String() {
		case bscQuoteURL:
			return nil, context.DeadlineExceeded
		case bscReserveURL:
			cancel()
			return nil, context.Canceled
		default:
			t.Fatal("contacted third venue after caller cancellation")
			return nil, context.Canceled
		}
	})
	quote, err := fetchBSCQuote(ctx, tr, func() time.Time { return bscQuoteNow })
	if !errors.Is(err, errBSCQuoteUnavailable) || requests != 2 || quote != (orderstore.Quote{}) {
		t.Fatalf("canceled request unexpectedly finished: %+v calls %d err %v", quote, requests, err)
	}
}
