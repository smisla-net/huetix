package tronquote

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const market = `{"error":[],"result":{"TRX/USD":{"altname":"TRXUSD","wsname":"TRX/USD","base":"TRX","quote":"USD","aclass_base":"currency","aclass_quote":"currency","status":"online","fees":[]}}}`
const trade = `{"error":[],"result":{"TRX/USD":[["0.2550280","2197.67200000",1796483998.1684082,"s","l","",5481748]],"last":"1796483998168408188"}}`

var tradeTime = time.Date(2026, 12, 5, 15, 19, 58, 168408200, time.UTC)

type rt func(*http.Request) (*http.Response, error)

func (f rt) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func jsonBody(raw string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(raw)), ContentLength: int64(len(raw))}
}
func TestQualifiedFreshQuote(t *testing.T) {
	urls := []string{}
	metadata := market
	sample := trade
	s := newSource(rt(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected request")
		}
		urls = append(urls, r.URL.String())
		switch r.URL.String() {
		case "https://api.kraken.com/0/public/Trades?pair=TRXUSD&count=1&assetVersion=1":
			return jsonBody(sample), nil
		case "https://api.kraken.com/0/public/AssetPairs?pair=TRXUSD&assetVersion=1":
			return jsonBody(metadata), nil
		}
		t.Fatalf("unexpected URL %s", r.URL)
		return nil, nil
	}), func() time.Time { return tradeTime.Add(2 * time.Second) })
	ctx := context.Background()
	if _, err := s.Quote(ctx); err != ErrUnqualified || len(urls) != 0 {
		t.Fatal(err, urls)
	}
	if err := s.Qualify(ctx); err != nil {
		t.Fatal(err)
	}
	q, err := s.Quote(ctx)
	if err != nil || q.SourceVersion != SourceVersion || q.RateUSDPerAsset != "0.2550280" || !q.ObservedAt.Equal(tradeTime) {
		t.Fatal(q, err)
	}
	sample = strings.Replace(trade, "0.2550280", "0.2550291", 1)
	q2, err := s.Quote(ctx)
	if err != nil || q2.RateUSDPerAsset != "0.2550291" || q.RateUSDPerAsset != "0.2550280" {
		t.Fatal(q, q2, err)
	}
	metadata = strings.Replace(market, `"quote":"USD"`, `"quote":"USDT"`, 1)
	if err := s.Qualify(ctx); err != ErrEvidence {
		t.Fatal(err)
	}
	if _, err := s.Quote(ctx); err != ErrUnqualified || len(urls) != 4 {
		t.Fatal(err, urls)
	}
}

func TestPairQualification(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"wrong key", `"TRX/USD":`, `"TRXUSD":`},
		{"wrong base", `"base":"TRX"`, `"base":"WTRX"`},
		{"altname", "TRXUSD", "TRXUSDT"},
		{"wsname", `"wsname":"TRX/USD"`, `"wsname":"TRX/USDT"`},
		{"status", "online", "cancel_only"},
		{"class", `"aclass_base":"currency"`, `"aclass_base":"tokenized_asset"`},
		{"duplicate", `"base":"TRX"`, `"base":"BTT","base":"TRX"`},
		{"wrapper", `"error":[]`, `"error":null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSource(rt(func(r *http.Request) (*http.Response, error) {
				return jsonBody(strings.Replace(market, tc.from, tc.to, 1)), nil
			}), time.Now)
			if err := s.Qualify(context.Background()); err != ErrEvidence {
				t.Fatal(err)
			}
		})
	}
}

func TestTradeShapeAndFreshness(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"cursor is not time", "1796483998.1684082", "1796483998168408188"},
		{"wrong pair", "TRX/USD", "TRXUSD"},
		{"API errors", `"error":[]`, `"error":["market paused"]`},
		{"bad cursor", "1796483998168408188", "abc"},
		{"zero price", "0.2550280", "0.00000"},
		{"numeric price", `"0.2550280"`, `0.2550280`},
		{"exponent", "0.2550280", "2.550280e-1"},
		{"bad volume", "2197.67200000", "0.00000000"},
		{"numeric volume", `"2197.67200000"`, "1.0"},
		{"wrong side", `"s"`, `"SELL"`},
		{"order type", `"l"`, `null`},
		{"flags", `""`, `null`},
		{"id", `5481748`, `"5481748"`},
		{"fraction precision", "1796483998.1684082", "1796483998.1684082001"},
		{"timestamp string", "1796483998.1684082", `"1796483998.1684082"`},
		{"duplicate pair", `"TRX/USD":`, `"TRX/USD":[],"TRX/USD":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(trade, tc.from, tc.to, 1)
			if _, err := parseTrade([]byte(body), tradeTime); err != ErrEvidence {
				t.Fatal(err)
			}
		})
	}
	if _, err := parseTrade([]byte(trade+"{}"), tradeTime); err != ErrEvidence {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		age  time.Duration
		want error
	}{{60 * time.Second, nil}, {60*time.Second + 1, ErrStale}, {-5 * time.Second, nil}, {-5*time.Second - 1, ErrEvidence}} {
		_, err := parseTrade([]byte(trade), tradeTime.Add(tc.age))
		if err != tc.want {
			t.Fatalf("%v got %v", tc.age, err)
		}
	}
	stale := strings.Replace(trade, "1796483998.1684082", "1796483000", 1)
	if _, err := parseTrade([]byte(stale), tradeTime); err != ErrStale {
		t.Fatal(err)
	}
}

func TestRefuseBadHTTP(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*http.Response)
		want   error
	}{
		{"429", func(r *http.Response) { r.StatusCode = 429 }, ErrUnavailable},
		{"redirect", func(r *http.Response) { r.StatusCode = 302; r.Header.Set("Location", "https://irrelevant.invalid") }, ErrUnavailable},
		{"media", func(r *http.Response) { r.Header.Set("Content-Type", "text/html") }, ErrEvidence},
		{"compressed", func(r *http.Response) { r.Header.Set("Content-Encoding", "gzip") }, ErrEvidence},
		{"partial", func(r *http.Response) { r.Header.Set("Content-Range", "bytes 1-10/42") }, ErrEvidence},
		{"oversize", func(r *http.Response) {
			r.ContentLength = -1
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", 1+(16<<10))))
		}, ErrEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			s := newSource(rt(func(r *http.Request) (*http.Response, error) { n++; v := jsonBody(market); tc.mutate(v); return v, nil }), time.Now)
			if err := s.Qualify(context.Background()); err != tc.want || n != 1 {
				t.Fatal(err, n)
			}
		})
	}
}

// Explicitly opt in from the intended egress for a bounded, public read.
// A single passing spot sample is not an availability SLA or a wallet test.
func TestLivePublicTRXQuote(t *testing.T) {
	if os.Getenv("HUETIX_TEST_PUBLIC_TRX_QUOTE") != "1" {
		t.Skip("live public quote not requested")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 13*time.Second)
	defer cancel()
	s := New()
	if err := s.Qualify(ctx); err != nil {
		t.Fatalf("pair metadata: %v", err)
	}
	q, err := s.Quote(ctx)
	if err != nil {
		t.Fatalf("recent trade: %v", err)
	}
	t.Logf("%s exact=%s trade_utc=%s age=%s", q.SourceVersion, q.RateUSDPerAsset, q.ObservedAt.Format(time.RFC3339Nano), time.Since(q.ObservedAt))
}
