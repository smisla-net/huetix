// Package bscassetquote provides fixed, on-demand USD quotes for the new
// USDC and native BNB BSC methods. It does not enable either payment method.
package bscassetquote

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
	USDCMethod        = "usdc.bep20"
	BNBMethod         = "bsc.bnb"
	USDCContract      = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"
	USDCSourceVersion = "dexpaprika-bsc-usdc-usd-v1"
	BNBSourceVersion  = "kraken-spot-bnb-usd-v1"

	usdcURL = "https://api.dexpaprika.com/networks/bsc/tokens/" + USDCContract
	bnbURL  = "https://api.kraken.com/0/public/Trades?pair=BNBUSD&count=1"

	requestBudget = 6 * time.Second
	maxQuoteAge   = 5 * time.Minute
)

var (
	ErrMethod      = errors.New("unsupported BSC quote method")
	ErrUnavailable = errors.New("BSC asset quote unavailable")
	ErrEvidence    = errors.New("BSC asset quote evidence refused")
	ErrStale       = errors.New("BSC asset quote is stale")
)

// Quote contains the original positive decimal in USD per whole asset and
// the provider's UTC observation time, before any invoice rounding.
type Quote struct {
	Method          string
	RateUSDPerAsset string
	SourceVersion   string
	ObservedAt      time.Time
}

type source struct {
	url, version string
	bodyLimit    int64
	parse        func([]byte) (string, time.Time, bool)
}

func sourceFor(method string) (source, bool) {
	switch method {
	case USDCMethod:
		return source{usdcURL, USDCSourceVersion, 16 << 10, parseUSDC}, true
	case BNBMethod:
		return source{bnbURL, BNBSourceVersion, 4 << 10, parseBNB}, true
	default:
		return source{}, false
	}
}

// Fetch requests only the method's pinned endpoint over verified HTTPS.
// Unknown methods never issue a request. No fallback, retry, or peg is used.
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
	s, ok := sourceFor(method)
	if !ok {
		return Quote{}, ErrMethod
	}
	if ctx == nil || ctx.Err() != nil {
		return Quote{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return Quote{}, ErrEvidence
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	h := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := h.Do(req)
	if err != nil {
		return Quote{}, ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Quote{}, ErrUnavailable
	}
	types, encodings := res.Header.Values("Content-Type"), res.Header.Values("Content-Encoding")
	if len(types) != 1 || len(encodings) > 1 ||
		(len(encodings) == 1 && !strings.EqualFold(encodings[0], "identity")) ||
		res.Uncompressed || res.Header.Get("Content-Range") != "" ||
		res.ContentLength > s.bodyLimit {
		return Quote{}, ErrEvidence
	}
	media, params, err := mime.ParseMediaType(types[0])
	if charset := params["charset"]; err != nil || media != "application/json" ||
		(charset != "" && !strings.EqualFold(charset, "utf-8")) {
		return Quote{}, ErrEvidence
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, s.bodyLimit+1))
	if err != nil || ctx.Err() != nil {
		return Quote{}, ErrUnavailable
	}
	if int64(len(body)) > s.bodyLimit {
		return Quote{}, ErrEvidence
	}
	rate, at, ok := s.parse(body)
	observed := now()
	if ctx.Err() != nil {
		return Quote{}, ErrUnavailable
	}
	if !ok || at.IsZero() || at.After(observed) {
		return Quote{}, ErrEvidence
	}
	if observed.Sub(at) > maxQuoteAge {
		return Quote{}, ErrStale
	}
	return Quote{Method: method, RateUSDPerAsset: rate, SourceVersion: s.version, ObservedAt: at}, nil
}
