// Package ethsource reads finalized Ethereum mainnet ERC-20 transfers from a
// trusted RPC. It is stateless: SQL callers own checkpoints, scope membership,
// conflict handling, freshness and finality monotonicity across observations.
package ethsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	USDT      = "0xdac17f958d2ee523a2206206994597c13d831ec7"
	USDC      = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
	Transfer  = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
	MaxSpan   = 512
	MaxScopes = 256
	maxBody   = 4 << 20
)

var (
	ErrRangeLimit  = errors.New("ethereum RPC range or response limit")
	ErrRateLimit   = errors.New("ethereum RPC cooldown")
	ErrUnavailable = errors.New("ethereum RPC unavailable")
	ErrInvalid     = errors.New("invalid ethereum source input")
	ErrEvidence    = errors.New("inconsistent ethereum RPC evidence")
)

type Header struct {
	Height int64
	Hash   string
	Time   int64
}
type Heads struct{ Latest, Finalized Header }
type Scope struct{ Contract, Recipient string }
type Event struct {
	TxHash, BlockHash, Contract, From, To, Raw string
	Height, Time, TxIndex, LogIndex            int64
	Ordinal                                    int
}
type Source interface {
	Heads(context.Context) (Heads, error)
	Header(context.Context, int64) (Header, error)
	Scan(context.Context, Header, int64, int64, []Scope) ([]Event, error)
}
type pin struct {
	finalized Header
	observed  time.Time
}
type Client struct {
	proven   atomic.Pointer[pin]
	endpoint string
	http     *http.Client
	cap      int
}

var _ Source = (*Client)(nil)

func New(endpoint string) (*Client, error) { return NewWithResultCap(endpoint, 1000) }

// NewWithResultCap permits a lower provider-documented truncation limit. An
// exact-cap response is ambiguous; callers retry smaller ranges without moving
// their cursor. As with any trusted RPC, silent omission below cap is not
// independently detectable. Plain HTTP is restricted to literal loopback IPs.
func NewWithResultCap(endpoint string, resultCap int) (*Client, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Hostname() == "" || u.Fragment != "" || u.User != nil || resultCap < 1 || resultCap > 8192 {
		return nil, ErrInvalid
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return nil, ErrInvalid
	}
	h := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{Proxy: nil, MaxIdleConns: 8, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 7 * time.Second, ResponseHeaderTimeout: 10 * time.Second}}
	return &Client{endpoint: endpoint, http: h, cap: resultCap}, nil
}

// NewWorkspace applies the public HTTPS policy to every dial, including DNS changes.
func NewWorkspace(endpoint string) (*Client, error) {
	dial, err := bscrpc.DialContext(endpoint)
	if err != nil {
		return nil, ErrInvalid
	}
	c, err := New(endpoint)
	if err != nil {
		return nil, err
	}

	c.http.Transport.(*http.Transport).DialContext = dial
	return c, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

type cooldown struct{ delay time.Duration }

func (e cooldown) Error() string { return ErrRateLimit.Error() }
func (e cooldown) Unwrap() error { return ErrRateLimit }

// RetryAfter returns a bounded explicit provider hint (0 if not present).
func RetryAfter(err error) time.Duration {
	var e cooldown
	if errors.As(err, &e) {
		return e.delay
	}
	return 0
}
func delay(s string) time.Duration {
	if v, e := strconv.ParseUint(s, 10, 64); e == nil {
		return time.Duration(min(v, 86400)) * time.Second
	}
	if t, e := http.ParseTime(s); e == nil {
		return min(24*time.Hour, max(0, time.Until(t)))
	}
	return 0
}

type envelope struct {
	JSONRPC string
	ID      json.RawMessage
	Result  json.RawMessage
	Error   *struct {
		Code    int
		Message string
	}
}

func rangeError(code int, m string) bool {
	m = strings.ToLower(m)
	// An arbitrary -32600/400, history gap or rate limit is not a range cap.
	return code == -32600 && strings.Contains(m, "you can make eth_getlogs requests with up to a ") && strings.Contains(m, " block range") ||
		strings.Contains(m, "block range is too large") || strings.Contains(m, "block range too wide") ||
		strings.Contains(m, "exceeds max block range") || strings.Contains(m, "too many results") ||
		strings.Contains(m, "response size exceeded") || strings.Contains(m, "query returned more than") ||
		strings.Contains(m, "limit exceeded") && code == -32005 && (strings.Contains(m, "logs") || strings.Contains(m, "results") || strings.Contains(m, "range"))
}
func (c *Client) call(ctx context.Context, method string, params []any, out any) error {
	reqbody, e := json.Marshal(map[string]any{"id": 1, "jsonrpc": "2.0", "method": method, "params": params})
	if e != nil {
		return ErrInvalid
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(reqbody))
	if e != nil {
		return ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.http.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || resp.StatusCode == 503 && resp.Header.Get("Retry-After") != "" {
		return cooldown{delay(resp.Header.Get("Retry-After"))}
	}
	isRange := method == "eth_getLogs"
	if isRange && resp.StatusCode == 413 {
		return ErrRangeLimit
	}
	buf, e := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if e != nil {
		return ErrUnavailable
	}
	if len(buf) > maxBody {
		if isRange && resp.StatusCode == 200 {
			return ErrRangeLimit
		}
		return ErrEvidence
	}
	var env envelope
	valid := uniqueRPC(buf) && json.Unmarshal(buf, &env) == nil && env.JSONRPC == "2.0" && string(env.ID) == "1"
	if resp.StatusCode != 200 {
		if isRange && resp.StatusCode == 400 && valid && env.Error != nil && rangeError(env.Error.Code, env.Error.Message) {
			return ErrRangeLimit
		}
		return ErrUnavailable
	}
	if !valid {
		return ErrEvidence
	}
	if env.Error != nil {
		if len(env.Result) != 0 {
			return ErrEvidence
		}
		if env.Error.Code == 429 || strings.Contains(strings.ToLower(env.Error.Message), "rate limit") {
			return cooldown{}
		}
		if isRange && rangeError(env.Error.Code, env.Error.Message) {
			return ErrRangeLimit
		}
		return ErrUnavailable
	}
	if len(env.Result) == 0 || bytes.Equal(env.Result, []byte("null")) || json.Unmarshal(env.Result, out) != nil {
		return ErrEvidence
	}
	return nil
}
func fixed(s string, n int) (string, bool) {
	if len(s) != 2+2*n || !strings.HasPrefix(s, "0x") {
		return "", false
	}
	if _, err := hex.DecodeString(s[2:]); err != nil {
		return "", false
	}
	return strings.ToLower(s), true
}
func nonzero(s string) bool { return strings.Trim(s[2:], "0") != "" }
func quantity(s string) (int64, bool) {
	if len(s) < 3 || s[:2] != "0x" || len(s) > 18 || len(s) > 3 && s[2] == '0' {
		return 0, false
	}
	n, e := strconv.ParseUint(s[2:], 16, 63)
	return int64(n), e == nil && !strings.ContainsAny(s[2:], "+_-")
}
func tag(i int64) string  { return "0x" + strconv.FormatInt(i, 16) }
func token(s string) bool { return s == USDT || s == USDC }
func (c *Client) chain(ctx context.Context) error {
	var id string
	if e := c.call(ctx, "eth_chainId", []any{}, &id); e != nil {
		return e
	}
	if id != "0x1" {
		return ErrEvidence
	}
	return nil
}
func (c *Client) readHeader(ctx context.Context, block string) (Header, error) {
	var b struct{ Number, Hash, Timestamp string }
	if e := c.call(ctx, "eth_getBlockByNumber", []any{block, false}, &b); e != nil {
		return Header{}, e
	}
	h, ok := quantity(b.Number)
	hash, ok2 := fixed(b.Hash, 32)
	t, ok3 := quantity(b.Timestamp)
	if !ok || !ok2 || !nonzero(hash) || !ok3 || t <= 0 {
		return Header{}, ErrEvidence
	}
	return Header{h, hash, t}, nil
}
func (c *Client) Header(ctx context.Context, height int64) (Header, error) {
	if height < 0 {
		return Header{}, ErrInvalid
	}
	b, e := c.readHeader(ctx, tag(height))
	if e == nil && b.Height != height {
		return Header{}, ErrEvidence
	}
	return b, e
}
func (c *Client) Heads(ctx context.Context) (Heads, error) {
	c.proven.Store(nil)
	if e := c.chain(ctx); e != nil {
		return Heads{}, e
	}
	f, e := c.readHeader(ctx, "finalized")
	if e != nil {
		return Heads{}, e
	}
	n, e := c.Header(ctx, f.Height)
	if e != nil {
		return Heads{}, e
	}
	if n != f {
		return Heads{}, ErrEvidence
	}
	l, e := c.readHeader(ctx, "latest")
	if e != nil {
		return Heads{}, e
	}
	if l.Height < f.Height || l.Height == f.Height && l != f || l.Height > f.Height && l.Time <= f.Time {
		return Heads{}, ErrEvidence
	}
	c.proven.Store(&pin{f, time.Now()})
	return Heads{l, f}, nil
}

// VerifyToken checks the allowlisted proxy's decimals on a fresh, pinned
// finalized mainnet block; a response cannot redefine stored invoice units.
func (c *Client) VerifyToken(ctx context.Context, contract string) error {
	if !token(contract) {
		return ErrInvalid
	}
	h, e := c.Heads(ctx)
	if e != nil {
		return e
	}
	if a := time.Now().Unix() - h.Finalized.Time; a > 1800 || a < -5 {
		return ErrEvidence
	}
	var result string
	if e = c.call(ctx, "eth_call", []any{map[string]string{"to": contract, "data": "0x313ce567"}, tag(h.Finalized.Height)}, &result); e != nil {
		return e
	}
	if result != "0x"+strings.Repeat("0", 63)+"6" {
		return ErrEvidence
	}
	return nil
}
