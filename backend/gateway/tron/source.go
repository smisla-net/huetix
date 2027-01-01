// Package tron reads trusted mainnet account-history hints and verifies them against
// solidified transaction evidence. It never mutates gateway or wallet state.
package tron

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/btcsuite/btcd/btcutil/base58"
	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
)

const (
	Network       = "tron-mainnet"
	USDT          = "usdt.trc20"
	TRX           = "tron.trx"
	USDTContract  = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
	usdtEmitter   = "a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	genesis       = "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc"
	transferTopic = "ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
	Profile       = "trongrid-account-solidified-v1"
)

const (
	tronGridOrigin = "https://api.trongrid.io"
	genesisMaxAge  = 30 * time.Second
)

var (
	ErrSource             = errors.New("tron: source unavailable or invalid")
	ErrPending            = errors.New("tron: solidified record not yet available")
	ErrConflict           = errors.New("tron: contradictory solidified evidence")
	ErrFingerprintExpired = errors.New("tron: saved fingerprint rejected")
)

type Address struct{ Hex, Base58 string }

func ParseAddress(s string) (Address, error) {
	var data []byte
	if len(s) == 42 && strings.HasPrefix(s, "41") {
		b, e := hex.DecodeString(s[2:])
		if e != nil {
			return Address{}, errors.New("invalid TRON hex address")
		}
		data = b
	} else if len(s) == 34 {
		b, v, e := base58.CheckDecode(s)
		if e != nil || v != 0x41 || base58.CheckEncode(b, v) != s {
			return Address{}, errors.New("invalid TRON Base58Check address")
		}
		data = b
	} else {
		return Address{}, errors.New("invalid TRON address length")
	}
	if len(data) != 20 || bytes.Equal(data, make([]byte, 20)) {
		return Address{}, errors.New("invalid TRON recipient")
	}
	return Address{"41" + hex.EncodeToString(data), base58.CheckEncode(data, 0x41)}, nil
}

type Header struct {
	Number, TimeMS int64
	ID             string
}
type Page struct {
	TxIDs []string
	Next  string
}
type Event struct {
	Network, Method, TxID, Kind, BlockID, From, To, AmountRaw string
	Index                                                     int
	BlockNumber, TimeMS                                       int64
}
type Resolution struct {
	Events []Event
	Reason string
}

// HTTPError only contains non-secret policy inputs. Never include URLs, key,
// provider text, fingerprints, request bodies or account identifiers in errors.
type HTTPError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string { return fmt.Sprintf("tron: provider HTTP %d", e.Status) }
func (e *HTTPError) Unwrap() error { return ErrSource }
func (e *HTTPError) RetryDelay() time.Duration {
	d := e.RetryAfter
	if e.Status == 403 && d < time.Minute {
		return time.Minute
	}
	if e.Status == 429 && d < 5*time.Second {
		return 5 * time.Second
	}
	return d
}

type Client struct {
	origin, key       string
	http              *http.Client
	balanceHTTP       *http.Client
	now               func() time.Time
	mu                sync.Mutex
	genesisGate       chan struct{}
	genesisAt         time.Time
	scanGenesisMaxAge time.Duration
	pacer             *requestPacer
	sample            *requestSampler // optional; installed before publication to workers
	headers           map[string]cachedHeader
	bundles           map[string]cachedBundle

	previewQuota429 func(context.Context, time.Duration) error
}
type cachedHeader struct {
	until  time.Time
	header Header
}
type cachedBundle struct {
	until time.Time
	doc   map[string]any
}

func NewClient(apiKey string) (*Client, error) {
	return newClient(apiKey, requestSpacing)
}

// NewWorkspaceClient spreads weighted history requests across seconds and
// reuses mainnet verification longer for scans. Receipts retain their shorter
// revalidation bound. Head, pages and receipts still share one quota gate.
func NewWorkspaceClient(apiKey string) (*Client, error) {
	c, err := newClient(apiKey, 1250*time.Millisecond)
	if err != nil {
		return nil, err
	}
	c.scanGenesisMaxAge = 10 * time.Minute
	return c, nil
}

func newClient(apiKey string, spacing time.Duration) (*Client, error) {
	if len(apiKey) > 512 || strings.IndexFunc(apiKey, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return nil, errors.New("invalid TRON key format")
	}
	// Keep the owner refresh's public-address restriction on the optional
	// endpoint without changing the scanner transport.
	var balanceHTTP *http.Client
	if dial, err := bscrpc.DialContext(tronGridOrigin); err == nil {
		balanceHTTP = &http.Client{
			Transport:     &http.Transport{DialContext: dial, DisableKeepAlives: true, MaxResponseHeaderBytes: 16384},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Client{
		origin: tronGridOrigin, key: apiKey, balanceHTTP: balanceHTTP,
		http: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		now: time.Now, scanGenesisMaxAge: genesisMaxAge, genesisGate: make(chan struct{}, 1), pacer: newRequestPacer(spacing),
	}, nil
}

// BindPreviewQuota429 attaches the shared TRON quota authority for optional
// preview and balance requests before publishing the client. Notifications come only
// from actual HTTPS responses on this same client, not from callers or
// the local pacer's synthetic rejection.
func (c *Client) BindPreviewQuota429(observe func(context.Context, time.Duration) error) {
	c.previewQuota429 = observe
}

// QuotaRetryAt reports the active client's local 429 fence even if its
// durable quota notification could not be acknowledged.
func (c *Client) QuotaRetryAt() time.Time {
	if deadline := c.pacer.quotaRetryAt.Load(); deadline != nil && time.Now().Before(*deadline) {
		return *deadline
	}
	return time.Time{}
}

func validHex(s string, n int) bool {
	if len(s) != n*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func validID(s string) bool {
	return validHex(s, 32) && s == strings.ToLower(s) && strings.Trim(s, "0") != ""
}
func asObj(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok }
func asString(v any) string              { s, _ := v.(string); return s }
func integer(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	k, err := n.Int64()
	return k, err == nil
}
func invalid(detail string) error  { return fmt.Errorf("%w: %s", ErrSource, detail) }
func conflict(detail string) error { return fmt.Errorf("%w: %s", ErrConflict, detail) }

// Decode without silently accepting duplicate keys, JSON null maps, trailing
// bytes or inexact float64. Some valid positive uint256 values exceed int64.
func object(buf []byte) (map[string]any, error) {
	if !utf8.Valid(buf) {
		return nil, invalid("invalid JSON encoding")
	}
	d := json.NewDecoder(bytes.NewReader(buf))
	d.UseNumber()
	var walk func(int) (any, error)
	walk = func(depth int) (any, error) {
		if depth > 48 {
			return nil, invalid("JSON nesting limit")
		}
		t, e := d.Token()
		if e != nil {
			return nil, e
		}
		delim, ok := t.(json.Delim)
		if !ok {
			return t, nil
		}
		switch delim {
		case '{':
			m := map[string]any{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return nil, e
				}
				s, ok := k.(string)
				if !ok {
					return nil, invalid("JSON key")
				}
				if _, dup := m[s]; dup {
					return nil, invalid("duplicate JSON key")
				}
				v, e := walk(depth + 1)
				if e != nil {
					return nil, e
				}
				m[s] = v
			}
			_, e = d.Token()
			return m, e
		case '[':
			a := []any{}
			for d.More() {
				v, e := walk(depth + 1)
				if e != nil {
					return nil, e
				}
				a = append(a, v)
			}
			_, e = d.Token()
			return a, e
		}
		return nil, invalid("invalid JSON delimiter")
	}
	v, e := walk(0)
	if e != nil {
		return nil, invalid("invalid JSON object")
	}
	if _, e = d.Token(); !errors.Is(e, io.EOF) {
		return nil, invalid("trailing JSON")
	}
	m, ok := asObj(v)
	if !ok {
		return nil, invalid("expected JSON object")
	}
	return m, nil
}
func (c *Client) request(ctx context.Context, path string, query url.Values, post map[string]any) (map[string]any, error) {
	return c.requestWithPolicy(ctx, path, query, post, false)
}

func (c *Client) requestWithPolicy(ctx context.Context, path string, query url.Values, post map[string]any, balance bool) (map[string]any, error) {
	uri := c.origin + path
	if len(query) > 0 {
		uri += "?" + query.Encode()
	}
	verb := http.MethodGet
	var body io.Reader
	if post != nil {
		b, e := json.Marshal(post)
		if e != nil {
			return nil, invalid("request encoding")
		}
		verb = http.MethodPost
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, verb, uri, body)
	if e != nil {
		return nil, invalid("request")
	}
	req.Header.Set("Accept", "application/json")
	if post != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		req.Header.Set("TRON-PRO-API-KEY", c.key)
	}
	previewStarts, isPreview := ctx.Value(previewContextKey{}).(*int)
	begin := c.pacer.begin
	if isPreview {
		begin = c.pacer.beginPreview
	}
	if balance {
		begin = func(ctx context.Context) error { return c.pacer.beginOptional(ctx, true) }
	}
	if e := begin(ctx); e != nil {
		return nil, e
	}
	defer c.pacer.end()
	if isPreview {
		(*previewStarts)++ // granted by the pacer, immediately before HTTP
		bounded, cancel := context.WithTimeout(ctx, previewHTTPTimeout)
		defer cancel()
		req = req.WithContext(bounded)
	}
	var cancelQuotaRead context.CancelFunc
	if c.origin == tronGridOrigin {
		var requestContext context.Context
		requestContext, cancelQuotaRead = context.WithCancel(req.Context())
		defer cancelQuotaRead()
		req = req.WithContext(requestContext)
	}
	client := c.http
	if balance {
		client = c.balanceHTTP
	}
	optional := isPreview || balance
	resp, e := c.doRequest(client, req, optional)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, invalid("HTTP transport")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 400 && query.Get("fingerprint") != "" {
			// Restart this fixed window only on a complete provider verdict.
			// A truncated error body must leave its saved continuation intact.
			const maxFingerprintError = 2048
			b, readErr := io.ReadAll(io.LimitReader(resp.Body, maxFingerprintError+1))
			if readErr == nil && len(b) <= maxFingerprintError {
				if m, e := object(b); e == nil && invalidFingerprint(m) {
					return nil, ErrFingerprintExpired
				}
			}
		}
		denied := &HTTPError{resp.StatusCode, providerRetryAfter(resp, c.now(), cancelQuotaRead)}
		if denied.RetryDelay() > 0 {
			slog.Warn("TRON provider backoff", "http_status", denied.Status,
				"retry_after_ms", denied.RetryDelay().Milliseconds())
		}
		// An optional full-node service failure is not evidence that the
		// Solidity Node or indexed financial routes are unavailable. Respect
		// the delay for preview only. Shared routes and account 429 stay shared.
		switch {
		case balance && resp.StatusCode != http.StatusTooManyRequests:
			c.pacer.pauseBalance(denied.RetryDelay())
		case isPreview && resp.StatusCode == http.StatusServiceUnavailable &&
			(path == "/wallet/getblock" || path == "/wallet/gettransactioninfobyid"):
			c.pacer.pauseFullNodePreview(denied.RetryDelay())
		case resp.StatusCode != http.StatusForbidden || !isPreview:
			c.pacer.pause(denied)
		}
		// A confirmed optional 429 shares the financial account cooldown.
		// Keep the local gate closed while recording this durable observation.
		if optional && resp.StatusCode == http.StatusTooManyRequests && c.previewQuota429 != nil {
			if err := c.previewQuota429(ctx, denied.RetryDelay()); err != nil {
				slog.Warn("TRON durable optional quota cooldown unconfirmed")
			}
		}
		return nil, denied
	}
	bodyLimit := 4 << 20
	if balance {
		bodyLimit = (512 << 10) - 1
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, int64(bodyLimit)+1))
	if e != nil || len(data) > bodyLimit {
		return nil, invalid("response body limit or truncation")
	}
	m, e := object(data)
	if e != nil {
		return nil, e
	}
	if query.Get("fingerprint") != "" && invalidFingerprint(m) {
		return nil, ErrFingerprintExpired
	}
	for _, k := range []string{"Error", "error"} {
		if _, ok := m[k]; ok {
			return nil, invalid("provider error envelope")
		}
	}
	if ok, exists := m["success"]; exists && ok != true {
		return nil, invalid("unsuccessful envelope")
	}
	return m, nil
}
func invalidFingerprint(m map[string]any) bool {
	for _, k := range []string{"Error", "error", "message"} {
		s := strings.ToLower(asString(m[k]))
		if s == "invalid fingerprint" || s == "fingerprint expired" || s == "expired fingerprint" {
			return true
		}
	}
	return false
}
func (c *Client) header(ctx context.Context, height string) (Header, error) {
	p := map[string]any{"detail": false}
	if height != "" {
		p["id_or_num"] = height
	}
	b, e := c.request(ctx, "/walletsolidity/getblock", nil, p)
	if e != nil {
		return Header{}, e
	}
	return parseHeader(b, height)
}
func parseHeader(b map[string]any, height string) (Header, error) {
	if len(b) == 0 {
		return Header{}, ErrPending
	}
	id := asString(b["blockID"])
	hdr, _ := asObj(b["block_header"])
	raw, ok := asObj(hdr["raw_data"])
	if !ok || !validID(id) {
		return Header{}, invalid("invalid solidified header")
	}
	n, numberOK := integer(raw["number"])
	t, timeOK := integer(raw["timestamp"])
	if height == "0" {
		if id != genesis || n != 0 {
			return Header{}, conflict("wrong genesis")
		}
		if _, exists := raw["number"]; exists && !numberOK {
			return Header{}, invalid("invalid genesis number")
		}
		return Header{0, t, id}, nil
	}
	if !numberOK || n <= 0 || !timeOK || t <= 0 || id[:16] != fmt.Sprintf("%016x", n) {
		return Header{}, invalid("invalid solidified block identity")
	}
	if height != "" && strconv.FormatInt(n, 10) != height {
		return Header{}, conflict("different block returned")
	}
	return Header{n, t, id}, nil
}

// Cache only successful genesis verification briefly, on this immutable client/endpoint.
func (c *Client) mainnet(ctx context.Context, maxAge time.Duration) error {
	// Keep genesis I/O separate from the header and receipt cache lock.
	// A caller waiting for someone else's verification can still cancel.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c.genesisGate <- struct{}{}:
	}
	defer func() { <-c.genesisGate }()
	now := c.now()
	if !c.genesisAt.IsZero() && !now.Before(c.genesisAt) && now.Before(c.genesisAt.Add(maxAge)) {
		return nil
	}
	if _, e := c.header(ctx, "0"); e != nil {
		// A receipt recheck may fail while the prior proof is still
		// fresh enough for a workspace scan. All callers must recheck.
		c.genesisAt = time.Time{}
		return e
	}
	c.genesisAt = c.now()
	return nil
}
func (c *Client) historical(ctx context.Context, height int64) (Header, error) {
	k := strconv.FormatInt(height, 10)
	c.mu.Lock()
	cached, ok := c.headers[k]
	now := c.now()
	c.mu.Unlock()
	if ok && now.Before(cached.until) {
		return cached.header, nil
	}
	h, e := c.header(ctx, k)
	if e != nil {
		return h, e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.headers) >= 32 || c.headers == nil {
		c.headers = make(map[string]cachedHeader)
	}
	c.headers[k] = cachedHeader{now.Add(10 * time.Second), h}
	return h, nil
}

// Share bounded positive body/receipt reads across project watches. Only compact
// documents enter this short cache. No missing/error response becomes durable absence.
func (c *Client) transaction(ctx context.Context, path, id string) (map[string]any, error) {
	k := path + ":" + id
	c.mu.Lock()
	v, ok := c.bundles[k]
	now := c.now()
	c.mu.Unlock()
	if ok && now.Before(v.until) {
		return v.doc, nil
	}
	doc, e := c.request(ctx, path, nil, map[string]any{"value": id, "visible": false})
	if e != nil || len(doc) == 0 {
		return doc, e
	}
	// Receipt/body IDs must agree before positive caching. Bound retained bytes
	// independently from the per-request cap for large multisend transactions.
	if asString(doc["id"]) != id && asString(doc["txID"]) != id {
		return doc, nil
	}
	b, e := json.Marshal(doc)
	if e != nil || len(b) > 64<<10 {
		return doc, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bundles == nil || len(c.bundles) >= 32 {
		c.bundles = make(map[string]cachedBundle)
	}
	c.bundles[k] = cachedBundle{now.Add(10 * time.Second), doc}
	return doc, nil
}

// Head verifies mainnet and then reads a recent solidified header; never a latest full block.
func (c *Client) Head(ctx context.Context) (Header, error) {
	if e := c.mainnet(ctx, c.scanGenesisMaxAge); e != nil {
		return Header{}, e
	}
	return c.freshSolidHead(ctx)
}

func (c *Client) freshSolidHead(ctx context.Context) (Header, error) {
	h, e := c.header(ctx, "")
	if e != nil {
		return Header{}, e
	}
	// A solidified head normally trails the tip by ~1 minute. The probe is
	// unusable when the trusted endpoint is stuck or its time is in the future.
	age := c.now().Sub(time.UnixMilli(h.TimeMS))
	if age < -5*time.Second || age > 5*time.Minute {
		return Header{}, invalid("stale or future solidified head")
	}
	return h, nil
}
