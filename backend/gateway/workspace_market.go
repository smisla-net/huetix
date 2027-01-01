package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
	"github.com/smisla-net/huetix/backend/gateway/utxoquote"
	"github.com/shopspring/decimal"
)

// Workspace estimates and link pricing share these snapshots. Issuers
// still acquire and validate their own quotes.
var estimates struct {
	sync.Mutex
	snapshot *workspaceMarketSnapshot
}

const workspaceTRXCooldown = 10 * time.Second

type workspaceMarketSnapshot struct {
	until time.Time
	fiat  map[string]decimal.Decimal

	mu         sync.Mutex
	rates      map[string]owner.MarketRate
	trxAfter   time.Time
	trxPending chan struct{}
}

func workspaceMarket(parent context.Context) map[string]owner.MarketRate {
	return loadWorkspaceMarket(parent).current()
}

func workspaceInvoiceMarket(ctx context.Context, method, currency string) map[string]owner.MarketRate {
	return loadWorkspaceMarket(ctx).invoiceRates(ctx, method, currency, func(ctx context.Context) (tronquote.Quote, error) {
		return workspaceTRXQuote(ctx, tronquote.New())
	})
}

func loadWorkspaceMarket(parent context.Context) *workspaceMarketSnapshot {
	estimates.Lock()
	defer estimates.Unlock()
	if estimates.snapshot != nil && time.Now().Before(estimates.snapshot.until) {
		return estimates.snapshot
	}
	ctx, cancel := context.WithTimeout(parent, 7*time.Second)
	defer cancel()
	out := make(map[string]owner.MarketRate)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var fiat map[string]decimal.Decimal
	wg.Go(func() {
		fiat, _ = workspaceFiatRates(ctx, workspaceFiatClient)
	})
	put := func(rate, source string, at time.Time, err error, keys ...string) {
		if err != nil || rate == "" || at.IsZero() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, key := range keys {
			q := owner.MarketRate{Rate: rate, Source: source, Observed: at}
			out[key] = q
			if provider := owner.WorkspaceProvider(source); provider != "" {
				out[key+"@"+provider] = q
			}
		}
	}
	wg.Go(func() {
		var fetches sync.WaitGroup
		sources := []struct {
			endpoint string
			budget   time.Duration
			parse    func([]byte, time.Time) (orderstore.Quote, error)
			sample   orderstore.Quote
			err      error
		}{
			{endpoint: bscQuoteURL, budget: bscPrimaryBudget, parse: parseBSCQuote},
			{endpoint: bscReserveURL, budget: bscCoinbaseBudget, parse: parseBSCReserve},
			{endpoint: bscKrakenURL, budget: bscKrakenBudget, parse: parseBSCKraken},
		}
		for i := range sources {
			source := &sources[i]
			fetches.Go(func() {
				source.sample, source.err = fetchBSCQuoteFrom(ctx, nil, source.endpoint, source.budget, source.parse, time.Now)
			})
		}
		fetches.Wait()
		pickDefault := true
		for _, source := range sources {
			q := source.sample
			if source.err == nil {
				key := "usdt.bep20"
				if pickDefault {
					put(q.RateUSDPerUSDT, q.SourceVersion, q.ObservedAt, nil, key)
				} else if provider := owner.WorkspaceProvider(q.SourceVersion); provider != "" {
					mu.Lock()
					out[key+"@"+provider] = owner.MarketRate{Rate: q.RateUSDPerUSDT, Source: q.SourceVersion, Observed: q.ObservedAt}
					mu.Unlock()
				}
				pickDefault = false
			} else if !errors.Is(source.err, errBSCQuoteStale) && !errors.Is(source.err, errBSCQuoteUnavailable) {
				pickDefault = false
			}
		}
	})
	wg.Go(func() {
		q, e := currentUSDCQuote(ctx)
		put(q.RateUSDPerUSDC, q.SourceVersion, q.ObservedAt, e, "usdc.bep20")
	})
	wg.Go(func() {
		q, e := currentBNBQuote(ctx)
		put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, e, "bsc.bnb")
	})
	wg.Go(func() {
		q, e := CurrentTONNativeQuote(ctx)
		put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, e, "ton.gram")
	})
	wg.Go(func() {
		q, e := CurrentTONUSDTQuote(ctx)
		put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, e, "usdt.ton", "usdt.trc20", "usdt.erc20")
	})
	wg.Go(func() {
		q, e := currentEthereumUSDCQuote(ctx)
		put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, e, "usdc.erc20")
	})
	wg.Go(func() {
		q, e := currentEthereumNativeQuote(ctx)
		put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, e, "ethereum.eth")
	})
	var staleTRX bool
	wg.Go(func() {
		q, e := workspaceTRXQuote(ctx, tronquote.New())
		staleTRX = errors.Is(e, tronquote.ErrStale)
		put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, e, "tron.trx")
	})
	for _, method := range []string{"bitcoin.btc", "litecoin.ltc"} {
		wg.Go(func() {
			first := true
			for _, q := range utxoquote.WorkspaceQuotes(ctx, method) {
				if q.RateUSDPerAsset == "" {
					continue
				}
				if first {
					put(q.RateUSDPerAsset, q.SourceVersion, q.ObservedAt, nil, method)
					first = false
				} else if provider := owner.WorkspaceProvider(q.SourceVersion); provider != "" {
					mu.Lock()
					out[method+"@"+provider] = owner.MarketRate{Rate: q.RateUSDPerAsset, Source: q.SourceVersion, Observed: q.ObservedAt}
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	snapshot := &workspaceMarketSnapshot{rates: workspaceFiatCrossRates(out, fiat), fiat: fiat, until: time.Now().Add(time.Minute)}
	if staleTRX {
		snapshot.trxAfter = time.Now().Add(workspaceTRXCooldown)
	}
	if parent.Err() == nil {
		estimates.snapshot = snapshot
	}
	return snapshot
}

func (s *workspaceMarketSnapshot) current() map[string]owner.MarketRate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rates
}

// Only a stale trade can leave a retryable gap. Estimate requests share one
// read per cooldown. Display and history readers keep the published map.
func (s *workspaceMarketSnapshot) invoiceRates(ctx context.Context, method, currency string, fetch func(context.Context) (tronquote.Quote, error)) map[string]owner.MarketRate {
	if method != "tron.trx" || currency == "USD" {
		return s.current()
	}
	s.refreshTRX(ctx, fetch)
	rates := s.current()
	// A waiter can resume after this snapshot was replaced.
	if ctx.Err() != nil || !time.Now().Before(s.until) {
		return nil
	}
	return rates
}

func (s *workspaceMarketSnapshot) refreshTRX(ctx context.Context, fetch func(context.Context) (tronquote.Quote, error)) {
	const method = "tron.trx"
	s.mu.Lock()
	now := time.Now()
	if ctx.Err() != nil || s.trxAfter.IsZero() || now.Before(s.trxAfter) || !now.Before(s.until) {
		s.mu.Unlock()
		return
	}
	if pending := s.trxPending; pending != nil {
		s.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
		}
		return
	}
	s.trxPending = make(chan struct{})
	s.mu.Unlock()

	deadline := now.Add(4 * time.Second)
	if s.until.Before(deadline) {
		deadline = s.until
	}
	read, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	q, err := fetch(read)

	s.mu.Lock()
	published := false
	defer func() {
		// The transport reports caller cancellation as ErrUnavailable.
		// Decide only after we know whether a valid replacement was published.
		s.trxAfter = time.Time{}
		disconnected := ctx.Err() != nil && (err == nil || errors.Is(err, tronquote.ErrUnavailable))
		if !published && (errors.Is(err, tronquote.ErrStale) || disconnected) {
			s.trxAfter = time.Now().Add(workspaceTRXCooldown)
		}
		close(s.trxPending)
		s.trxPending = nil
		s.mu.Unlock()
	}()
	now = time.Now()
	if err != nil || read.Err() != nil || !now.Before(deadline) || q.SourceVersion != tronquote.SourceVersion ||
		q.ObservedAt.Before(now.Add(-time.Minute)) || q.ObservedAt.After(now.Add(5*time.Second)) {
		return
	}
	if price, e := decimal.NewFromString(q.RateUSDPerAsset); e != nil || !price.IsPositive() {
		return
	}
	// Copy before publishing. Keep the FX sample and original expiry even
	// when a new trade fills all of the TRX cross rates at once.
	rate := owner.MarketRate{Rate: q.RateUSDPerAsset, Source: q.SourceVersion, Observed: q.ObservedAt}
	trx := map[string]owner.MarketRate{method: rate, method + "@" + owner.WorkspaceProvider(rate.Source): rate}
	next := maps.Clone(s.rates)
	maps.Copy(next, workspaceFiatCrossRates(trx, s.fiat))
	if read.Err() == nil && ctx.Err() == nil && time.Now().Before(deadline) {
		s.rates = next
		published = true
	}
}

func workspaceTRXQuote(ctx context.Context, source tronTRXMarket) (tronquote.Quote, error) {
	// Qualification belongs to this source, not to the separate TRX issuer.
	if err := source.Qualify(ctx); err != nil {
		return tronquote.Quote{}, err
	}
	return source.Quote(ctx)
}

// The demo uses a USD/USDT reference only for displaying saved invoice USD
// prices. Its reader is independent of the owner's multi-market refresh.
type demoUSDTRateCache struct {
	sample atomic.Pointer[owner.MarketRate]
}

func (c *demoUSDTRateCache) read() owner.MarketRate {
	if c != nil {
		if rate := c.sample.Load(); rate != nil {
			return *rate
		}
	}
	return owner.MarketRate{}
}

func (c *demoUSDTRateCache) run(ctx context.Context, quote func(context.Context) (orderstore.TONQuote, error)) {
	ticker := time.NewTicker(90 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sampleCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		q, err := quote(sampleCtx)
		if err == nil && sampleCtx.Err() == nil {
			c.sample.Store(&owner.MarketRate{Rate: q.RateUSDPerAsset, Source: q.SourceVersion, Observed: q.ObservedAt})
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

const workspaceFiatSource = "coinbase-usd-fx-v2"
const workspaceFiatURL = "https://api.coinbase.com/v2/exchange-rates?currency=USD"

var workspaceFiatClient = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func workspaceFiatRates(ctx context.Context, client *http.Client) (map[string]decimal.Decimal, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, workspaceFiatURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("USD currency rates unavailable")
	}
	const limit = 256 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil, errors.New("invalid USD rate response length")
	}
	return parseWorkspaceFiatRates(body)
}

func parseWorkspaceFiatRates(body []byte) (map[string]decimal.Decimal, error) {
	var document struct {
		Data struct {
			Currency string            `json:"currency"`
			Rates    map[string]string `json:"rates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &document); err != nil || document.Data.Currency != "USD" || len(document.Data.Rates) == 0 {
		return nil, errors.New("invalid USD rate response")
	}
	rates := make(map[string]decimal.Decimal)
	for _, denomination := range fiatamount.ManualDenominationsV2() {
		code := string(denomination.Currency)
		if code == "USD" {
			continue
		}
		raw := document.Data.Rates[code]
		if raw == "" || len(raw) > 72 || strings.Trim(raw, "0123456789.") != "" {
			continue
		}
		rate, err := decimal.NewFromString(raw)
		if err == nil && rate.IsPositive() {
			rates[code] = rate
		}
	}
	return rates, nil
}

func workspaceFiatCrossRates(usd map[string]owner.MarketRate, fiats map[string]decimal.Decimal) map[string]owner.MarketRate {
	quotes := make(map[string]owner.MarketRate, len(usd)*(1+len(fiats)))
	for method, observation := range usd {
		quotes[method] = observation
		rate, err := decimal.NewFromString(observation.Rate)
		if err != nil || !rate.IsPositive() {
			continue
		}
		for code, fx := range fiats {
			value := rate.Mul(fx).Round(36)
			if !value.IsPositive() {
				continue
			}
			rail, provider, providerPresent := strings.Cut(method, "@")
			key := rail + "/" + code
			if providerPresent {
				key += "@" + provider
			}
			quotes[key] = owner.MarketRate{Rate: value.String(), Source: observation.Source + "/" + workspaceFiatSource, Observed: observation.Observed}
		}
	}
	return quotes
}
