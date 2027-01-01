package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const (
	krakenEthereumPair     = "USDC/USD"
	krakenEthereumMetadata = "https://api.kraken.com/0/public/AssetPairs?pair=USDCUSD&assetVersion=1"
	krakenEthereumTrades   = "https://api.kraken.com/0/public/Trades?pair=USDCUSD&count=1&assetVersion=1"
)

func krakenEthereumResult(body []byte) (map[string]json.RawMessage, bool) {
	if len(body) > 4<<10 {
		return nil, false
	}
	top, ok := bscQuoteObject(body)
	var failures []json.RawMessage
	if !ok || len(top) != 2 || json.Unmarshal(top["error"], &failures) != nil || failures == nil || len(failures) != 0 {
		return nil, false
	}
	return bscQuoteObject(top["result"])
}
func verifyKrakenEthereumUSDC(body []byte, _ time.Time) (orderstore.Quote, error) {
	return verifyKrakenEthereumMarket(body, "USDC", "USDC/USD")
}
func verifyKrakenEthereumMarket(body []byte, base, pairName string) (orderstore.Quote, error) {
	result, ok := krakenEthereumResult(body)
	if !ok || len(result) != 1 {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	pair, ok := bscQuoteObject(result[pairName])
	if !ok || bscQuoteText(pair["base"]) != base || bscQuoteText(pair["quote"]) != "USD" || bscQuoteText(pair["status"]) != "online" ||
		bscQuoteText(pair["wsname"]) != pairName || bscQuoteText(pair["altname"]) != base+"USD" {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return orderstore.Quote{}, nil
}
func parseKrakenEthereumUSDC(body []byte, now time.Time) (orderstore.Quote, error) {
	return parseKrakenEthereumMarket(body, now, krakenEthereumPair, ethrail.USDCQuote)
}
func parseKrakenEthereumMarket(body []byte, now time.Time, pairName, source string) (orderstore.Quote, error) {
	result, ok := krakenEthereumResult(body)
	var rows, trade []json.RawMessage
	if !ok || len(result) != 2 || !krakenPositiveID(bscQuoteText(result["last"])) ||
		json.Unmarshal(result[pairName], &rows) != nil || len(rows) != 1 || json.Unmarshal(rows[0], &trade) != nil || len(trade) != 7 || !krakenPositiveID(string(trade[6])) {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	rate := bscQuoteText(trade[0])
	side, kind := bscQuoteText(trade[3]), bscQuoteText(trade[4])
	if !bscQuotePositiveDecimal(rate) || !bscQuotePositiveDecimal(bscQuoteText(trade[1])) || (side != "s" && side != "b") || (kind != "l" && kind != "m") || len(trade[5]) == 0 || trade[5][0] != '"' {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	at, ok := krakenTradeUTC(string(trade[2]))
	if !ok || at.Before(now.Add(-time.Minute)) || at.After(now.Add(5*time.Second)) {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return orderstore.Quote{RateUSDPerUSDT: rate, SourceVersion: source, ObservedAt: at}, nil
}

// Use the same strict, bounded HTTPS transport as existing market sources,
// with a pinned ETH/USDC market, no price fallback and independent expiry.
func fetchEthereumUSDCQuote(ctx context.Context, transport http.RoundTripper, now func() time.Time) (orderstore.TONQuote, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, e := fetchBSCQuoteFrom(ctx, transport, krakenEthereumMetadata, 3*time.Second, verifyKrakenEthereumUSDC, now); e != nil {
		return orderstore.TONQuote{}, e
	}
	q, e := fetchBSCQuoteFrom(ctx, transport, krakenEthereumTrades, 3*time.Second, parseKrakenEthereumUSDC, now)
	return orderstore.TONQuote{RateUSDPerAsset: q.RateUSDPerUSDT, SourceVersion: q.SourceVersion, ObservedAt: q.ObservedAt}, e
}
func currentEthereumUSDCQuote(ctx context.Context) (orderstore.TONQuote, error) {
	return fetchEthereumUSDCQuote(ctx, nil, time.Now)
}

func currentEthereumNativeQuote(ctx context.Context) (orderstore.TONQuote, error) {
	return fetchEthereumNativeQuote(ctx, nil, time.Now)
}
func fetchEthereumNativeQuote(ctx context.Context, transport http.RoundTripper, now func() time.Time) (orderstore.TONQuote, error) {
	const meta = "https://api.kraken.com/0/public/AssetPairs?pair=ETHUSD&assetVersion=1"
	const trades = "https://api.kraken.com/0/public/Trades?pair=ETHUSD&count=1&assetVersion=1"
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, e := fetchBSCQuoteFrom(ctx, transport, meta, 3*time.Second, func(v []byte, _ time.Time) (orderstore.Quote, error) {
		return verifyKrakenEthereumMarket(v, "ETH", "ETH/USD")
	}, now)
	if e != nil {
		return orderstore.TONQuote{}, e
	}
	q, e := fetchBSCQuoteFrom(ctx, transport, trades, 3*time.Second, func(v []byte, t time.Time) (orderstore.Quote, error) {
		return parseKrakenEthereumMarket(v, t, "ETH/USD", ethrail.NativeQuote)
	}, now)
	return orderstore.TONQuote{RateUSDPerAsset: q.RateUSDPerUSDT, SourceVersion: q.SourceVersion, ObservedAt: q.ObservedAt}, e
}
