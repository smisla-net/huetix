package tonsource

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultEndpoint = "https://toncenter.com/api/v3"
	maxResponse     = 8 << 20
)

type Config struct {
	Endpoint, APIKey, Profile string
	// QuickNodeXToken selects the provider's fixed x-token header. It is only
	// accepted for a credential-free QuickNode HTTPS endpoint, without APIKey.
	QuickNodeXToken string
	PageSize        int
	Timeout         time.Duration
}
type Client struct {
	endpoint              url.URL
	authHeader, authValue string
	profile               string
	pageSize              int
	http                  *http.Client
	gate                  chan struct{}
	now                   func() time.Time
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.Endpoint == "" {
		cfg.Endpoint = defaultEndpoint
	}
	if cfg.Profile == "" {
		cfg.Profile = ProfileFinalized
	}
	if cfg.Profile != ProfileFinalized && cfg.Profile != ProfileIndexedMC {
		return nil, ErrConfig
	}
	if cfg.PageSize == 0 {
		cfg.PageSize = 100
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 8 * time.Second
	}
	if cfg.PageSize < 1 || cfg.PageSize > 1000 || cfg.Timeout < time.Millisecond || cfg.Timeout > 30*time.Second ||
		len(cfg.APIKey) > 2048 || strings.ContainsAny(cfg.APIKey, "\x00\n\r") {
		return nil, ErrConfig
	}
	u, e := url.Parse(cfg.Endpoint)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		strings.TrimSuffix(u.Path, "/") != "/api/v3" {
		return nil, ErrConfig
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return nil, ErrConfig
	}
	if cfg.APIKey != "" && u.Scheme != "https" {
		return nil, ErrConfig
	}
	header, secret := "X-API-Key", cfg.APIKey
	if cfg.QuickNodeXToken != "" {
		host := strings.ToLower(u.Hostname())
		if cfg.APIKey != "" || u.Scheme != "https" ||
			!strings.HasSuffix(host, ".quiknode.pro") || host == ".quiknode.pro" ||
			(!strings.EqualFold(u.Host, host) && !strings.EqualFold(u.Host, host+":443")) ||
			!validQuickNodeToken(cfg.QuickNodeXToken) {
			return nil, ErrConfig
		}
		header, secret = "X-Token", cfg.QuickNodeXToken
	}
	u.Path = "/api/v3"
	transport := &http.Transport{
		Proxy: nil, MaxConnsPerHost: 4, MaxIdleConnsPerHost: 4, TLSHandshakeTimeout: cfg.Timeout,
		ResponseHeaderTimeout: cfg.Timeout, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true,
	}
	httpClient := &http.Client{Transport: transport, Timeout: cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{endpoint: *u, authHeader: header, authValue: secret, profile: cfg.Profile, pageSize: cfg.PageSize, http: httpClient, gate: make(chan struct{}, 4), now: time.Now}, nil
}

// A token must not rely on HTTP whitespace trimming or send control bytes.
func validQuickNodeToken(secret string) bool {
	if len(secret) == 0 || len(secret) > 2048 {
		return false
	}
	for i := range len(secret) {
		if secret[i] <= ' ' || secret[i] >= 127 {
			return false
		}
	}
	return true
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

// HTTPError exposes only route-neutral status, not URL, credentials, account
// or provider response text. The scheduler owns jitter/polling and may honor
// RetryAfter (including an explicit zero); the client never retries 429.
type HTTPError struct {
	Status        int
	RetryAfter    time.Duration
	HasRetryAfter bool
}

func (e *HTTPError) Error() string { return fmt.Sprintf("TON Center unavailable: HTTP %d", e.Status) }
func (e *HTTPError) Unwrap() error { return ErrUnavailable }
func retryAfter(s string, now time.Time) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	const limit = 24 * time.Hour
	if n, e := strconv.ParseUint(s, 10, 64); e == nil {
		return time.Duration(min(n, uint64(limit/time.Second))) * time.Second, true
	}
	if when, e := http.ParseTime(s); e == nil {
		return max(0, min(limit, when.Sub(now))), true
	}
	return 0, false
}
func (c *Client) get(ctx context.Context, route string, q url.Values, out any) error {
	return c.getPath(ctx, c.endpoint.Path+"/"+route, q, out)
}
func (c *Client) getPath(ctx context.Context, path string, q url.Values, out any) error {
	return c.requestPath(ctx, http.MethodGet, path, q, nil, out)
}
func (c *Client) requestPath(ctx context.Context, method, path string, q url.Values, payload []byte, out any) error {
	return c.requestJSON(ctx, method, path, q, payload, out, maxResponse, false)
}

func (c *Client) requestJSON(ctx context.Context, method, path string, q url.Values, payload []byte, out any, limit int64, strict bool) error {
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	target := c.endpoint
	target.Path = path
	target.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(payload))
	if err != nil {
		return ErrConfig
	}
	req.Header.Set("Accept", "application/json")
	if strict {
		req.Header.Set("Accept-Encoding", "identity")
	}
	if len(payload) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.authValue != "" {
		req.Header.Set(c.authHeader, c.authValue)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		delay, ok := retryAfter(resp.Header.Get("Retry-After"), c.now())
		return &HTTPError{Status: resp.StatusCode, RetryAfter: delay, HasRetryAfter: ok}
	}
	if strict {
		kinds := resp.Header.Values("Content-Type")
		if len(kinds) != 1 || resp.Uncompressed || len(resp.Header.Values("Content-Encoding")) != 0 ||
			len(resp.Header.Values("Content-Range")) != 0 {
			return ErrWire
		}
		kind, _, err := mime.ParseMediaType(kinds[0])
		if err != nil || kind != "application/json" {
			return ErrWire
		}
	}
	p, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(p)) > limit || (strict && !utf8.Valid(p)) || !checkedJSON(p) || json.Unmarshal(p, out) != nil {
		return ErrWire
	}
	return nil
}

type v3Status struct {
	Error json.RawMessage `json:"error"`
	OK    json.RawMessage `json:"ok"`
}

// A stock v3 success has no status wrapper. Also accept a null error
// and explicit true ok, but never use data from a contradictory reply.
func (s v3Status) accepted() bool {
	return (len(s.Error) == 0 || bytes.Equal(s.Error, []byte("null"))) &&
		(len(s.OK) == 0 || bytes.Equal(s.OK, []byte("true")))
}

func (c *Client) Boundary(ctx context.Context) (Boundary, error) {
	var r struct {
		v3Status
		Last *struct {
			blockWire
			Global  *int32  `json:"global_id"`
			GenTime *string `json:"gen_utime"`
			Root    *string `json:"root_hash"`
			File    *string `json:"file_hash"`
		}
	}
	if err := c.get(ctx, "masterchainInfo", nil, &r); err != nil {
		return Boundary{}, err
	}
	if !r.accepted() || r.Last == nil || r.Last.Global == nil || r.Last.GenTime == nil {
		return Boundary{}, ErrWire
	}
	if *r.Last.Global != GlobalID {
		return Boundary{}, ErrNetwork
	}
	block, shard, e := r.Last.block()
	if e != nil || block.Workchain != -1 || shard != 1<<63 {
		return Boundary{}, ErrWire
	}
	unix, e := uintString(*r.Last.GenTime, 10)
	if e != nil || unix == 0 || unix > 4294967295 {
		return Boundary{}, ErrWire
	}
	at := time.Unix(int64(unix), 0).UTC()
	age := c.now().Sub(at)
	if age > time.Minute || age < -10*time.Second {
		return Boundary{}, ErrStale
	}
	var root [32]byte
	if r.Last.Root != nil {
		root, e = ParseHash(*r.Last.Root)
		if e != nil || root == [32]byte{} {
			return Boundary{}, ErrWire
		}
	}
	var file [32]byte
	if r.Last.File != nil {
		file, e = ParseHash(*r.Last.File)
		if e != nil || file == [32]byte{} {
			return Boundary{}, ErrWire
		}
	}
	return c.bindBoundary(Boundary{MCSeqno: block.Seqno, Time: at, Profile: c.profile, RootHash: root, FileHash: file}), nil
}
func (c *Client) bindBoundary(b Boundary) Boundary {
	b.issuer = c
	b.seal = b.facts()
	return b
}
func (c *Client) authorized(a Address, b Boundary) bool {
	return a.valid && b.issuer == c && b.seal == b.facts() && b.MCSeqno > 0 && !b.Time.IsZero() && b.Profile == c.profile
}
func (c *Client) rows(ctx context.Context, a Address, b Boundary, q url.Values, limit int) ([]Transaction, error) {
	if !c.authorized(a, b) {
		return nil, ErrConfig
	}
	q.Set("account", a.Raw())
	q.Set("sort", "desc")
	q.Set("limit", strconv.Itoa(limit))
	var body struct {
		v3Status
		Transactions *[]json.RawMessage
	}
	if err := c.get(ctx, "transactions", q, &body); err != nil {
		return nil, err
	}
	if !body.accepted() || body.Transactions == nil || len(*body.Transactions) > limit {
		return nil, ErrWire
	}
	out := make([]Transaction, 0, len(*body.Transactions))
	for _, r := range *body.Transactions {
		row, e := decodeTransaction(r, a, b)
		if e != nil {
			return nil, e
		}
		if n := len(out); n > 0 && out[n-1].Cursor.LT <= row.Cursor.LT {
			if out[n-1].Cursor == row.Cursor && bytes.Equal(out[n-1].Raw, row.Raw) {
				continue
			}
			if out[n-1].Cursor.LT == row.Cursor.LT {
				return nil, ErrHistoryConflict
			}
			return nil, ErrWire
		}
		out = append(out, row)
	}
	return out, nil
}
func (c *Client) Head(ctx context.Context, a Address, b Boundary) (Transaction, bool, error) {
	rows, err := c.rows(ctx, a, b, url.Values{}, 1)
	if err != nil || len(rows) == 0 {
		return Transaction{}, false, err
	}
	return rows[0], true, nil
}

// Exact requests a saved receiving transaction by the full identity. Only
// if the hash-filtered response is healthy and empty does it spend one
// additional bounded lookup at that exact LT to distinguish a positive
// alternate from pruned/unavailable history.
func (c *Client) Exact(ctx context.Context, a Address, b Boundary, want Cursor) (Transaction, error) {
	return c.exact(ctx, a, b, want, true)
}
func (c *Client) exact(ctx context.Context, a Address, b Boundary, want Cursor, diagnoseSaved bool) (Transaction, error) {
	if !want.valid() || want.Empty() {
		return Transaction{}, ErrConfig
	}
	q := url.Values{"lt": {strconv.FormatUint(want.LT, 10)}, "hash": {base64.StdEncoding.EncodeToString(want.Hash[:])}}
	rows, err := c.rows(ctx, a, b, q, 1)
	if err != nil {
		return Transaction{}, err
	}
	if len(rows) == 0 && diagnoseSaved {
		q.Del("hash")
		rows, err = c.rows(ctx, a, b, q, 1)
		if err != nil {
			return Transaction{}, err
		}
	}
	if len(rows) == 0 {
		return Transaction{}, ErrHistoryGap
	}
	if rows[0].Cursor != want {
		if diagnoseSaved {
			return Transaction{}, conflictingSaved(want, rows[0], false)
		}
		return Transaction{}, ErrHistoryConflict
	}
	return rows[0], nil
}

// Page continues from an exact next LT/hash and stops before the saved
// cursor. It never offsets a moving latest response, resamples the head,
// or returns a partly verified page on a source failure.
func (c *Client) Page(ctx context.Context, a Address, b Boundary, next, stop Cursor) (Page, error) {
	if !c.authorized(a, b) || !next.valid() || !stop.valid() || next.LT < stop.LT {
		return Page{}, ErrConfig
	}
	if next.LT == stop.LT {
		if next != stop {
			return Page{}, ErrHistoryConflict
		}
		return Page{Next: stop, Reached: true}, nil
	}
	q := url.Values{"end_lt": {strconv.FormatUint(next.LT, 10)}}
	if !stop.Empty() {
		q.Set("start_lt", strconv.FormatUint(stop.LT, 10))
	}
	rows, err := c.rows(ctx, a, b, q, c.pageSize)
	if err != nil {
		return Page{}, err
	}
	for _, r := range rows {
		if r.Cursor.LT > next.LT || r.Cursor.LT < stop.LT {
			return Page{}, ErrWire
		}
	}
	result := Page{Transactions: make([]Transaction, 0, c.pageSize), Next: next}
	exactUsed := false
	i := 0
	for len(result.Transactions) < c.pageSize {
		if result.Next == stop {
			break
		}
		if result.Next.LT <= stop.LT || result.Next.Empty() {
			return Page{}, ErrHistoryConflict
		}
		var row Transaction
		if i < len(rows) && rows[i].Cursor.LT >= result.Next.LT {
			row = rows[i]
			i++
			if row.Cursor != result.Next {
				return Page{}, ErrHistoryConflict
			}
		} else {
			// A short healthy page indicates a bounded continuation, not end of
			// history. A hole visible inside the page (or wholly missing first
			// row) gets at most one explicit recovery query before stopping.
			if i >= len(rows) && len(result.Transactions) > 0 {
				break
			}
			if exactUsed {
				return Page{}, ErrHistoryGap
			}
			row, err = c.exact(ctx, a, b, result.Next, false)
			if err != nil {
				return Page{}, err
			}
			exactUsed = true
		}
		result.Transactions = append(result.Transactions, row)
		result.Next = row.Prev
		if result.Next.LT == stop.LT && result.Next != stop {
			return Page{}, conflictingSaved(stop, row, true)
		}
	}
	if result.Next.LT < stop.LT {
		return Page{}, ErrHistoryConflict
	}
	if result.Next == stop && i < len(rows) && rows[i].Cursor != stop {
		return Page{}, conflictingSaved(stop, rows[i], false)
	}
	result.Reached = result.Next == stop
	for i, j := 0, len(result.Transactions)-1; i < j; i, j = i+1, j-1 {
		result.Transactions[i], result.Transactions[j] = result.Transactions[j], result.Transactions[i]
	}
	return result, nil
}
