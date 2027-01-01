// Package tronquote supplies the TRON pilot's pinned, read-only TRX/USD price.
// It does not enable issuance or modify an existing invoice.
package tronquote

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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	SourceVersion = "kraken-spot-trx-usd-trade-v1"
	pair          = "TRX/USD"
	metadataURL   = "https://api.kraken.com/0/public/AssetPairs?pair=TRXUSD&assetVersion=1"
	tradesURL     = "https://api.kraken.com/0/public/Trades?pair=TRXUSD&count=1&assetVersion=1"
)

var (
	ErrUnqualified = errors.New("TRX/USD market not qualified")
	ErrUnavailable = errors.New("TRX/USD source unavailable")
	ErrEvidence    = errors.New("invalid TRX/USD evidence")
	ErrStale       = errors.New("stale TRX/USD trade")
	decimal        = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	uintText       = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
)

type Quote struct {
	RateUSDPerAsset string
	SourceVersion   string
	ObservedAt      time.Time // Kraken trade time (UTC), never result.last or HTTP time.
}

// Source is safe for concurrent calls. Construct with New; do not copy.
type Source struct {
	mu     sync.RWMutex
	ready  bool
	client *http.Client
	now    func() time.Time
}

func New() *Source {
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression: true, MaxResponseHeaderBytes: 16 << 10, IdleConnTimeout: 30 * time.Second}
	return newSource(tr, time.Now)
}

func newSource(tr http.RoundTripper, now func() time.Time) *Source {
	return &Source{client: &http.Client{Transport: tr, Timeout: 6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, now: now}
}

// Qualify checks current market metadata. A failed requalification revokes
// this instance's qualification; the caller can retry when the source heals.
func (s *Source) Qualify(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = false
	body, err := s.read(ctx, metadataURL, 16<<10)
	if err != nil {
		return err
	}
	result, ok := envelope(body)
	p, valid := object(result[pair])
	if !ok || len(result) != 1 || !valid ||
		txt(p["base"]) != "TRX" || txt(p["quote"]) != "USD" ||
		txt(p["wsname"]) != pair || txt(p["altname"]) != "TRXUSD" ||
		txt(p["aclass_base"]) != "currency" || txt(p["aclass_quote"]) != "currency" ||
		txt(p["status"]) != "online" {
		return ErrEvidence
	}
	s.ready = true
	return nil
}

// Quote obtains exactly one current spot trade, with no peg, fallback or cached rate.
func (s *Source) Quote(ctx context.Context) (Quote, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.ready {
		return Quote{}, ErrUnqualified
	}
	body, err := s.read(ctx, tradesURL, 4<<10)
	if err != nil {
		return Quote{}, err
	}
	return parseTrade(body, s.now())
}

func parseTrade(body []byte, now time.Time) (Quote, error) {
	result, ok := envelope(body)
	var rows, tuple []json.RawMessage
	if !ok || len(result) != 2 || !positiveID(txt(result["last"])) ||
		json.Unmarshal(result[pair], &rows) != nil || len(rows) != 1 ||
		json.Unmarshal(rows[0], &tuple) != nil || len(tuple) != 7 {
		return Quote{}, ErrEvidence
	}
	rate := txt(tuple[0])
	side, order := txt(tuple[3]), txt(tuple[4])
	if !positiveDecimal(rate) || !positiveDecimal(txt(tuple[1])) || (side != "s" && side != "b") ||
		(order != "l" && order != "m") || len(tuple[5]) == 0 || tuple[5][0] != '"' || !positiveID(string(tuple[6])) {
		return Quote{}, ErrEvidence
	}
	// Use the original numeric lexeme; reject excess precision rather than truncate at the age boundary.
	raw := string(tuple[2])
	sec, frac, _ := strings.Cut(raw, ".")
	if !positiveDecimal(raw) || len(sec) > 10 || len(frac) > 9 {
		return Quote{}, ErrEvidence
	}
	epoch, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || epoch <= 0 {
		return Quote{}, ErrEvidence
	}
	nanos, err := strconv.ParseInt(frac+strings.Repeat("0", 9-len(frac)), 10, 64)
	if err != nil {
		return Quote{}, ErrEvidence
	}
	at := time.Unix(epoch, nanos).UTC()
	if at.After(now.Add(5 * time.Second)) {
		return Quote{}, ErrEvidence
	}
	if at.Before(now.Add(-60 * time.Second)) {
		return Quote{}, ErrStale
	}
	return Quote{RateUSDPerAsset: rate, SourceVersion: SourceVersion, ObservedAt: at}, nil
}

func (s *Source) read(ctx context.Context, url string, limit int64) ([]byte, error) {
	if ctx == nil || ctx.Err() != nil || s.client == nil {
		return nil, ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	types, enc := res.Header.Values("Content-Type"), res.Header.Values("Content-Encoding")
	if len(types) != 1 || len(enc) > 1 || len(enc) == 1 && !strings.EqualFold(enc[0], "identity") ||
		res.Uncompressed || len(res.Header.Values("Content-Range")) > 0 || res.ContentLength > limit {
		return nil, ErrEvidence
	}
	mt, params, err := mime.ParseMediaType(types[0])
	if err != nil || mt != "application/json" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		return nil, ErrEvidence
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	if int64(len(body)) > limit {
		return nil, ErrEvidence
	}
	return body, nil
}

func positiveDecimal(s string) bool {
	return len(s) <= 64 && decimal.MatchString(s) && strings.ContainsAny(s, "123456789")
}
func positiveID(s string) bool {
	if !uintText.MatchString(s) {
		return false
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}
func txt(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}
func envelope(body []byte) (map[string]json.RawMessage, bool) {
	env, ok := object(body)
	var failures []json.RawMessage
	if !ok || len(env) != 2 || json.Unmarshal(env["error"], &failures) != nil || failures == nil || len(failures) != 0 {
		return nil, false
	}
	return object(env["result"])
}

// Standard map unmarshalling silently overwrites duplicate keys.
func object(raw []byte) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage)
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, seen := out[name]; seen {
			return nil, false
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil, false
		}
		out[name] = v
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') {
		return nil, false
	}
	_, err = d.Token()
	return out, err == io.EOF
}
