// Package utxoquote reads timestamped USD spot trades for Bitcoin and Litecoin.
package utxoquote

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	MaxAge = 5 * time.Minute

	CoinbaseBTCSourceVersion = "coinbase-exchange-btc-usd-ticker-v1"
	CoinbaseLTCSourceVersion = "coinbase-exchange-ltc-usd-ticker-v1"
	KrakenBTCSourceVersion   = "kraken-spot-btc-usd-v1"
	KrakenLTCSourceVersion   = "kraken-spot-ltc-usd-v1"

	coinbaseProducts = "https://api.exchange.coinbase.com/products/"
	krakenTrades     = "https://api.kraken.com/0/public/Trades"
	requestBudget    = 4 * time.Second
	bodyLimit        = 4 << 10
)

var (
	ErrMethod      = errors.New("unsupported UTXO quote method")
	ErrUnavailable = errors.New("UTXO market quote unavailable")
)

// Quote is the exact USD rate per whole asset and the execution time of the
// public trade used as evidence.
type Quote struct {
	Method, RateUSDPerAsset, SourceVersion string
	ObservedAt                             time.Time
}

type source struct {
	url, pair, version string
	parse              func([]byte, string) (string, time.Time, bool)
}

func sourcesFor(method string) ([2]source, bool) {
	switch method {
	case "bitcoin.btc":
		return [2]source{
			{coinbaseProducts + "BTC-USD/ticker", "BTC-USD", CoinbaseBTCSourceVersion, parseCoinbase},
			{krakenTrades + "?pair=XBTUSD&count=1", "XXBTZUSD", KrakenBTCSourceVersion, parseKraken},
		}, true
	case "litecoin.ltc":
		return [2]source{
			{coinbaseProducts + "LTC-USD/ticker", "LTC-USD", CoinbaseLTCSourceVersion, parseCoinbase},
			{krakenTrades + "?pair=LTCUSD&count=1", "XLTCZUSD", KrakenLTCSourceVersion, parseKraken},
		}, true
	default:
		return [2]source{}, false
	}
}

// Fetch attempts Coinbase Exchange, then Kraken if Coinbase cannot supply
// a valid fresh trade. Each exchange has its own timeout within ctx.
func Fetch(ctx context.Context, method string) (Quote, error) {
	tr := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
	}
	defer tr.CloseIdleConnections()
	return fetch(ctx, method, tr, time.Now)
}

func fetch(ctx context.Context, method string, tr http.RoundTripper, now func() time.Time) (Quote, error) {
	sources, ok := sourcesFor(method)
	if !ok {
		return Quote{}, ErrMethod
	}
	if ctx == nil {
		return Quote{}, ErrUnavailable
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for _, s := range sources {
		if ctx.Err() != nil {
			break
		}
		if rate, at, ok := fetchSource(ctx, client, s, now); ok {
			return Quote{Method: method, RateUSDPerAsset: rate, SourceVersion: s.version, ObservedAt: at}, nil
		}
	}
	return Quote{}, ErrUnavailable
}

func fetchSource(parent context.Context, client *http.Client, s source, now func() time.Time) (string, time.Time, bool) {
	ctx, cancel := context.WithTimeout(parent, requestBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return "", time.Time{}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	res, err := client.Do(req)
	if err != nil {
		return "", time.Time{}, false
	}
	defer res.Body.Close()
	types, encodings := res.Header.Values("Content-Type"), res.Header.Values("Content-Encoding")
	if res.StatusCode != http.StatusOK || len(types) != 1 || len(encodings) > 1 ||
		(len(encodings) == 1 && !strings.EqualFold(encodings[0], "identity")) ||
		res.Uncompressed || len(res.Header.Values("Content-Range")) != 0 || res.ContentLength > bodyLimit {
		return "", time.Time{}, false
	}
	media, params, err := mime.ParseMediaType(types[0])
	if charset := params["charset"]; err != nil || media != "application/json" ||
		(charset != "" && !strings.EqualFold(charset, "utf-8")) {
		return "", time.Time{}, false
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, bodyLimit+1))
	if err != nil || len(body) > bodyLimit || ctx.Err() != nil {
		return "", time.Time{}, false
	}
	rate, at, ok := s.parse(body, s.pair)
	observed := now()
	if !ok || ctx.Err() != nil || at.After(observed) || observed.Sub(at) >= MaxAge {
		return "", time.Time{}, false
	}
	return rate, at, true
}
