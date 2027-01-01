package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
)

type workspaceTRXSource struct {
	qualified, quoted bool
	metadata, trade   error
	sample            tronquote.Quote
}

func (s *workspaceTRXSource) Qualify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.qualified = s.metadata == nil
	return s.metadata
}

func (s *workspaceTRXSource) Quote(ctx context.Context) (tronquote.Quote, error) {
	s.quoted = true
	if !s.qualified {
		return tronquote.Quote{}, tronquote.ErrUnqualified
	}
	if s.trade != nil {
		return tronquote.Quote{}, s.trade
	}
	return s.sample, ctx.Err()
}

func TestWorkspaceTRXQuote(t *testing.T) {
	want := tronquote.Quote{RateUSDPerAsset: "0.253005", SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now().UTC()}
	src := &workspaceTRXSource{sample: want}
	if q, err := workspaceTRXQuote(t.Context(), src); err != nil || q != want || owner.WorkspaceProvider(q.SourceVersion) != "kraken" {
		t.Fatalf("qualified market lost its trade: %+v, %v", q, err)
	}
	src.trade = tronquote.ErrStale
	if q, err := workspaceTRXQuote(t.Context(), src); err != tronquote.ErrStale || q != (tronquote.Quote{}) {
		t.Fatalf("stale trade returned a price: %+v, %v", q, err)
	}
	src.metadata, src.quoted = tronquote.ErrEvidence, false
	if _, err := workspaceTRXQuote(t.Context(), src); err != tronquote.ErrEvidence || src.quoted {
		t.Fatal("attempted a trade after failed requalification")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := workspaceTRXQuote(ctx, src); err != context.Canceled || src.quoted {
		t.Fatal("market refresh ignored cancellation")
	}
}

func TestWorkspaceFiatCrossRates(t *testing.T) {
	if _, err := parseWorkspaceFiatRates([]byte(`{"data":{"currency":"EUR","rates":{"USD":"1.2"}}}`)); err == nil {
		t.Fatal("accepted wrong base currency")
	}
	rates, err := parseWorkspaceFiatRates([]byte(`{"data":{"currency":"USD","rates":{"EUR":"0.9","KWD":"0.31","JPY":"1e6","GBP":"-3","CLP":"0","BTC":"1"}}}`))
	if err != nil || len(rates) != 2 {
		t.Fatal(rates, err)
	}
	sample := owner.MarketRate{Rate: "1.005", Source: "fixture", Observed: time.Now().UTC()}
	quotes := workspaceFiatCrossRates(map[string]owner.MarketRate{"usdt.bep20": sample}, rates)
	eur := quotes["usdt.bep20/EUR"]
	if len(quotes) != 3 || quotes["usdt.bep20"] != sample || eur.Rate != "0.9045" || eur.Source != "fixture/"+workspaceFiatSource || eur.Observed != sample.Observed {
		t.Fatal(quotes)
	}
}

func TestDemoUSDTBackgroundReadDoesNotWaitForProvider(t *testing.T) {
	var cache demoUSDTRateCache
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	start, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		cache.run(ctx, func(quoteCtx context.Context) (orderstore.TONQuote, error) {
			close(start)
			select {
			case <-release:
				return orderstore.TONQuote{RateUSDPerAsset: "0.97", SourceVersion: "fixture", ObservedAt: time.Now()}, nil
			case <-quoteCtx.Done():
				return orderstore.TONQuote{}, quoteCtx.Err()
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-start:
	case <-ctx.Done():
		t.Fatal("background cache did not sample on startup")
	}

	result := make(chan owner.MarketRate, 1)
	go func() { result <- cache.read() }()
	select {
	case current := <-result:
		if current.Rate != "" {
			t.Fatal("invented a rate before the first observation")
		}
	case <-ctx.Done():
		t.Fatal("cache read waited on the provider")
	}
	close(release)
	refresh := time.NewTicker(time.Millisecond)
	defer refresh.Stop()
	for {
		if got := cache.read(); got.Rate == "0.97" && got.Source == "fixture" && !got.Observed.IsZero() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("first observed rate was not published")
		case <-refresh.C:
		}
	}
}
