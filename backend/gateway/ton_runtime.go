package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
)

// ConfigureTON is applied once before Payments/Run. Keeping issuance false
// leaves prior TON reads, history catch-up and callback drain enabled.
func (w *Workers) ConfigureTON(source tonworker.Source, quote func(context.Context) (orderstore.TONQuote, error)) error {
	if w == nil {
		return errors.New("TON workers unavailable")
	}
	if source == nil {
		if quote != nil {
			return errors.New("TON quote requires a configured source")
		}
		return nil
	}
	scanner, err := tonworker.New(w.db, source)
	if err != nil {
		return err
	}
	w.tonScanner, w.tonQuote = scanner, quote
	return nil
}

// ConfigureTONSharedRetry is the explicit startup path; any failure leaves
// the optional TON source unavailable, not an unguarded stock scanner.
func (w *Workers) ConfigureTONSharedRetry(source tonworker.Source, quote func(context.Context) (orderstore.TONQuote, error), scope tonworker.SharedRetryScope) error {
	if w == nil {
		return errors.New("TON workers unavailable")
	}
	scanner, err := tonworker.NewWithPostgresSharedRetry(w.db, source, scope)
	if err != nil {
		return err
	}
	w.tonScanner, w.tonQuote = scanner, quote
	return nil
}

// ConfigureTONUSDT is independent from native issuance. The historical
// jetton watches remain active with flags off; only new binding discovery
// and quote/issuance require this additional deployment authorization.
func (w *Workers) ConfigureTONUSDT(quote func(context.Context) (orderstore.TONQuote, error)) error {
	if w == nil || w.tonScanner == nil || quote == nil {
		return errors.New("TON USDT issuance unavailable")
	}
	if err := w.tonScanner.EnableUSDTDiscovery(); err != nil {
		return err
	}
	w.tonUSDTQuote = quote
	return nil
}

func (w *Workers) runTONSettlement(ctx context.Context) {
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		worked, err := settlement.SettleTONNext(attempt, w.db)
		cancel()
		delay := 500 * time.Millisecond
		if err != nil {
			delay = 3 * time.Second
		}
		if worked {
			delay = 10 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func LoadTONSource(path string) (*tonsource.Client, error) {
	return tonsource.LoadConfiguredSource(path)
}

const tonQuoteHost = "https://api.exchange.coinbase.com"
const maxTONTickerBytes = 8192

var errTONQuoteUnavailable = errors.New("TON quote unavailable")
var errTONQuoteStale = errors.New("TON quote stale")

type tonSpotProduct struct {
	id, version string
	calculate   func(string, string) (string, string, error)
}

func tonProduct(method string) (tonSpotProduct, bool) {
	switch method {
	case orderstore.TONNativeMethod:
		return tonSpotProduct{"TON-USD", "coinbase-exchange-ton-usd-ticker-v1", orderstore.CalculateTONNativeQuote}, true
	case orderstore.TONUSDTMethod:
		return tonSpotProduct{"USDT-USD", "coinbase-exchange-usdt-usd-ticker-v1", orderstore.CalculateTONUSDTQuote}, true
	default:
		return tonSpotProduct{}, false
	}
}

func CurrentTONNativeQuote(ctx context.Context) (orderstore.TONQuote, error) {
	return fetchTONRailQuote(ctx, orderstore.TONNativeMethod, nil)
}

func CurrentTONUSDTQuote(ctx context.Context) (orderstore.TONQuote, error) {
	return fetchTONRailQuote(ctx, orderstore.TONUSDTMethod, nil)
}

// Coinbase Exchange identifies the ticker by its product-specific request
// path, not by a required field in the response. Pin the origin/pairs here;
// don't redirect, accept an arbitrary endpoint, or assume a USD peg.
func fetchTONRailQuote(ctx context.Context, method string, transport http.RoundTripper) (orderstore.TONQuote, error) {
	p, ok := tonProduct(method)
	if !ok {
		return orderstore.TONQuote{}, errTONQuoteUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tonQuoteHost+"/products/"+p.id+"/ticker", nil)
	if err != nil {
		return orderstore.TONQuote{}, errTONQuoteUnavailable
	}
	req.Header.Set("Accept", "application/json")
	client := http.Client{Transport: transport, Timeout: 6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return orderstore.TONQuote{}, errTONQuoteUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return orderstore.TONQuote{}, errTONQuoteUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxTONTickerBytes+1))
	if err != nil || len(raw) > maxTONTickerBytes {
		return orderstore.TONQuote{}, errTONQuoteUnavailable
	}
	return parseTONTicker(raw, time.Now().UTC(), p)
}

func parseTONTicker(raw []byte, now time.Time, p tonSpotProduct) (orderstore.TONQuote, error) {
	var out orderstore.TONQuote
	if len(raw) > maxTONTickerBytes || p.calculate == nil || now.IsZero() {
		return out, errTONQuoteUnavailable
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	read := func(want json.Token) bool { actual, err := d.Token(); return err == nil && actual == want }
	if !read(json.Delim('{')) {
		return out, errTONQuoteUnavailable
	}
	seen := make(map[string]bool)
	var price, stamp string
	var tradeID uint64
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return out, errTONQuoteUnavailable
		}
		seen[name] = true
		switch name {
		case "price", "time", "product_id":
			v, err := d.Token()
			value, ok := v.(string)
			if err != nil || !ok || value == "" {
				return out, errTONQuoteUnavailable
			}
			switch name {
			case "price":
				price = value
			case "time":
				stamp = value
			case "product_id":
				if value != p.id {
					return out, errTONQuoteUnavailable
				}
			}
		case "trade_id":
			v, err := d.Token()
			n, ok := v.(json.Number)
			if err != nil || !ok {
				return out, errTONQuoteUnavailable
			}
			tradeID, err = strconv.ParseUint(n.String(), 10, 64)
			if err != nil || tradeID == 0 {
				return out, errTONQuoteUnavailable
			}
		default:
			var other json.RawMessage
			if err := d.Decode(&other); err != nil {
				return out, errTONQuoteUnavailable
			}
		}
	}
	if !read(json.Delim('}')) || price == "" || stamp == "" || tradeID == 0 {
		return out, errTONQuoteUnavailable
	}
	if _, err := d.Token(); err != io.EOF {
		return out, errTONQuoteUnavailable
	}
	// Require the exchange's explicit UTC wire, optionally fractional.
	if n := len(stamp); n < 20 || n > 30 || stamp[n-1] != 'Z' || (n > 20 && (n < 22 || stamp[19] != '.')) {
		return out, errTONQuoteUnavailable
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || at.IsZero() {
		return out, errTONQuoteUnavailable
	}
	if d := now.Sub(at); d > 5*time.Minute || d < -time.Minute {
		return out, errTONQuoteStale
	}
	if _, _, err := p.calculate("1.00", price); err != nil {
		return out, errTONQuoteUnavailable
	}
	return orderstore.TONQuote{RateUSDPerAsset: price, SourceVersion: p.version, ObservedAt: at.UTC()}, nil
}
