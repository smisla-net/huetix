package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

const (
	bscQuoteURL       = "https://api.dexpaprika.com/networks/bsc/tokens/" + orderstore.TokenContract
	bscQuoteSource    = "dexpaprika-bsc-usdt-usd-v1"
	bscReserveURL     = "https://api.exchange.coinbase.com/products/USDT-USD/ticker"
	bscReserveSource  = "coinbase-exchange-usdt-usd-bsc-reference-v1"
	bscQuoteMaxAge    = 5 * time.Minute
	bscQuoteBudget    = 8 * time.Second
	bscPrimaryBudget  = 4 * time.Second
	bscCoinbaseBudget = 2 * time.Second
	bscKrakenBudget   = 2 * time.Second
	bscQuoteBodyLimit = 16 << 10
)

var (
	errBSCQuoteUnavailable = errors.New("fresh BSC USDT/USD quote unavailable")
	errBSCQuoteStale       = errors.New("BSC USDT/USD quote is stale")
	errBSCQuoteEvidence    = errors.New("BSC USDT/USD quote evidence refused")
)

// recentBSCMarketQuote contains one already-qualified, public USD/USDT
// sample for this stock HTTP instance, never project or invoice data.
// The order path still asks its ordinary source and receives its answer
// unchanged; only the read-only comparison uses this memory snapshot.
type recentBSCMarketQuote struct {
	quote atomic.Pointer[orderstore.Quote]
}

func (v *recentBSCMarketQuote) capture(next func(context.Context) (orderstore.Quote, error)) func(context.Context) (orderstore.Quote, error) {
	return func(ctx context.Context) (orderstore.Quote, error) {
		q, err := next(ctx)
		if err == nil && ctx != nil && ctx.Err() == nil && !q.ObservedAt.IsZero() && bscQuotePositiveDecimal(q.RateUSDPerUSDT) {
			switch q.SourceVersion {
			case bscQuoteSource, bscReserveSource, bscKrakenSource:
				candidate := q
				for {
					old := v.quote.Load()
					if (old != nil && !q.ObservedAt.After(old.ObservedAt)) || v.quote.CompareAndSwap(old, &candidate) {
						break
					}
				}
			}
		}
		return q, err
	}
}

func (v *recentBSCMarketQuote) snapshot(fiat fiatamount.Currency) (owner.ManualFiatMarketSample, bool) {
	if v == nil || fiat != fiatamount.USD {
		return owner.ManualFiatMarketSample{}, false
	}
	q := v.quote.Load()
	if q == nil {
		return owner.ManualFiatMarketSample{}, true
	}
	var source string
	switch q.SourceVersion {
	case bscQuoteSource:
		source = "dexpaprika"
	case bscReserveSource:
		source = "coinbase_exchange"
	case bscKrakenSource:
		source = "kraken_spot"
	default:
		return owner.ManualFiatMarketSample{}, false
	}
	return owner.ManualFiatMarketSample{
		Source: source, FiatPerUSDT: q.RateUSDPerUSDT,
		ObservedAt: q.ObservedAt.UTC(), ExpiresAt: q.ObservedAt.UTC().Add(bscQuoteMaxAge),
	}, true
}

// Prefer an exact BSC-token USD quote. Separately identified USDT/USD
// market references are reserves only for outages or stale valid snapshots.
// All retain the provider's decimal and time before cent allocation.
func currentQuote(ctx context.Context) (orderstore.Quote, error) {
	transport := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
	}
	defer transport.CloseIdleConnections()
	return fetchBSCQuote(ctx, transport, time.Now)
}

func fetchBSCQuote(ctx context.Context, transport http.RoundTripper, now func() time.Time) (orderstore.Quote, error) {
	if ctx == nil || ctx.Err() != nil {
		return orderstore.Quote{}, errBSCQuoteUnavailable
	}
	budget, cancel := context.WithTimeout(ctx, bscQuoteBudget)
	defer cancel()
	sources := [...]struct {
		endpoint string
		timeout  time.Duration
		parse    func([]byte, time.Time) (orderstore.Quote, error)
	}{
		{bscQuoteURL, bscPrimaryBudget, parseBSCQuote},
		{bscReserveURL, bscCoinbaseBudget, parseBSCReserve},
		{bscKrakenURL, bscKrakenBudget, parseBSCKraken},
	}
	var last error
	for _, source := range sources {
		if budget.Err() != nil {
			return orderstore.Quote{}, errBSCQuoteUnavailable
		}
		quote, err := fetchBSCQuoteFrom(budget, transport, source.endpoint, source.timeout, source.parse, now)
		if err == nil {
			return quote, nil
		}
		if !(errors.Is(err, errBSCQuoteUnavailable) || errors.Is(err, errBSCQuoteStale)) {
			return orderstore.Quote{}, err
		}
		last = err
	}
	return orderstore.Quote{}, last
}

func fetchBSCQuoteFrom(ctx context.Context, transport http.RoundTripper, endpoint string, timeout time.Duration,
	parse func([]byte, time.Time) (orderstore.Quote, error), now func() time.Time) (orderstore.Quote, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	h := &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := h.Do(req)
	if err != nil {
		var badCertificate *tls.CertificateVerificationError
		if errors.As(err, &badCertificate) {
			return orderstore.Quote{}, errBSCQuoteEvidence
		}
		return orderstore.Quote{}, errBSCQuoteUnavailable
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusForbidden, res.StatusCode == http.StatusRequestTimeout,
		res.StatusCode == http.StatusTooManyRequests, res.StatusCode >= 500 && res.StatusCode <= 599:
		return orderstore.Quote{}, errBSCQuoteUnavailable
	case res.StatusCode != http.StatusOK:
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	types, encodings := res.Header.Values("Content-Type"), res.Header.Values("Content-Encoding")
	if len(types) != 1 || len(encodings) > 1 ||
		(len(encodings) == 1 && !strings.EqualFold(encodings[0], "identity")) ||
		res.Uncompressed || res.ContentLength > bscQuoteBodyLimit || res.Header.Get("Content-Range") != "" {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	mediaType, params, err := mime.ParseMediaType(types[0])
	if charset := params["charset"]; err != nil || mediaType != "application/json" ||
		(charset != "" && !strings.EqualFold(charset, "utf-8")) {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, bscQuoteBodyLimit+1))
	if ctx.Err() != nil {
		return orderstore.Quote{}, errBSCQuoteUnavailable
	}
	if err != nil {
		var timed net.Error
		if errors.As(err, &timed) && timed.Timeout() {
			return orderstore.Quote{}, errBSCQuoteUnavailable
		}
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return parse(body, now())
}

func parseBSCQuote(body []byte, observed time.Time) (orderstore.Quote, error) {
	envelope, ok := bscQuoteObject(body)
	if !ok || !strings.EqualFold(bscQuoteText(envelope["id"]), orderstore.TokenContract) ||
		bscQuoteText(envelope["chain"]) != "bsc" || string(envelope["decimals"]) != "18" {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	summary, ok := bscQuoteObject(envelope["summary"])
	if !ok {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	// The summary may repeat chain and contract. If present they must agree
	// with the required top-level coordinates.
	if id, ok := summary["id"]; ok && !strings.EqualFold(bscQuoteText(id), orderstore.TokenContract) {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	if chain, ok := summary["chain"]; ok && bscQuoteText(chain) != "bsc" {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return bscQuoteFromFields(string(summary["price_usd"]), bscQuoteText(envelope["last_updated"]), bscQuoteSource, observed)
}

func parseBSCReserve(body []byte, observed time.Time) (orderstore.Quote, error) {
	envelope, ok := bscQuoteObject(body)
	if !ok {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	// Exchange ticker identity is bound by its fixed path; the normal
	// response omits the product ID. Reject a contradiction if present.
	if product, ok := envelope["product_id"]; ok && bscQuoteText(product) != "USDT-USD" {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	if trade := string(envelope["trade_id"]); trade == "" || len(trade) > 20 || trade[0] < '1' || trade[0] > '9' ||
		strings.IndexFunc(trade, func(r rune) bool { return r < '0' || r > '9' }) != -1 {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return bscQuoteFromFields(bscQuoteText(envelope["price"]), bscQuoteText(envelope["time"]), bscReserveSource, observed)
}

func bscQuoteFromFields(rate, stamp, version string, observed time.Time) (orderstore.Quote, error) {
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || !strings.HasSuffix(stamp, "Z") || strings.Contains(stamp, ",") {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return bscQuoteAt(rate, version, at, observed)
}

func bscQuoteAt(rate, version string, at, observed time.Time) (orderstore.Quote, error) {
	if !bscQuotePositiveDecimal(rate) || at.IsZero() || at.After(observed) {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	if observed.Sub(at) > bscQuoteMaxAge {
		return orderstore.Quote{}, errBSCQuoteStale
	}
	return orderstore.Quote{RateUSDPerUSDT: rate, SourceVersion: version, ObservedAt: at.UTC()}, nil
}

func bscQuoteText(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func bscQuoteObject(raw []byte) (map[string]json.RawMessage, bool) {
	if len(raw) > bscQuoteBodyLimit {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	object := make(map[string]json.RawMessage)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, already := object[key]; already {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		object[key] = value
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return object, true
}

// Preserve the original decimal spelling, with identical grammar for a DEX
// JSON number and the Exchange decimal string.
func bscQuotePositiveDecimal(rate string) bool {
	if len(rate) == 0 || len(rate) > 64 {
		return false
	}
	integer, fractional, dot := strings.Cut(rate, ".")
	if integer == "" || (len(integer) > 1 && integer[0] == '0') || (dot && fractional == "") {
		return false
	}
	positive := false
	for _, digits := range []string{integer, fractional} {
		for _, r := range digits {
			if r < '0' || r > '9' {
				return false
			}
			positive = positive || r != '0'
		}
	}
	return positive
}
