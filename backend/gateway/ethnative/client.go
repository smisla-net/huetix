// Package ethnative reads finalized Ethereum mainnet, narrowly qualifying
// ordinary direct ETH transfers. It does not enroll wallets or settle orders.
package ethnative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const (
	MaxBatch       = 10
	MaxRecipients  = 256
	maxBlockBody   = 8 << 20
	maxBatchBody   = 24 << 20
	maxReceiptBody = 1 << 20
	maxBlockTx     = 8192
)

type proof struct {
	final ethsource.Header
	at    time.Time
}
type headerSource interface {
	Heads(context.Context) (ethsource.Heads, error)
	Header(context.Context, int64) (ethsource.Header, error)
	Close()
}
type Client struct {
	source   headerSource
	endpoint string
	http     *http.Client
	batch    int
	pin      atomic.Pointer[proof]
}

// New uses ordinary JSON-RPC requests; it does not assume provider batching.
func New(endpoint string) (*Client, error) { return NewWithBatchSize(endpoint, 1) }

// NewWithBatchSize enables true JSON-RPC batching only for a qualified source.
// It never retries a partial/malformed batch as successful coverage.
func NewWithBatchSize(endpoint string, size int) (*Client, error) {
	if size < 1 || size > MaxBatch {
		return nil, ethsource.ErrInvalid
	}
	s, e := ethsource.New(endpoint)
	if e != nil {
		return nil, e
	}
	h := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{Proxy: nil, MaxIdleConns: 4, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 7 * time.Second, ResponseHeaderTimeout: 10 * time.Second}}
	return &Client{source: s, endpoint: endpoint, http: h, batch: size}, nil
}

// NewWorkspace applies the public HTTPS policy to every dial, including DNS changes.
func NewWorkspace(endpoint string) (*Client, error) {
	dial, err := bscrpc.DialContext(endpoint)
	if err != nil {
		return nil, ethsource.ErrInvalid
	}
	c, err := New(endpoint)
	if err != nil {
		return nil, err
	}
	// Cover the chain/header client as well as the full-block transport.
	headers, err := ethsource.NewWorkspace(endpoint)
	if err != nil {
		return nil, err
	}
	c.source.Close()
	c.source = headers
	c.http.Transport.(*http.Transport).DialContext = dial
	return c, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections(); c.source.Close() }
func (c *Client) Heads(ctx context.Context) (ethsource.Heads, error) {
	c.pin.Store(nil)
	heads, e := c.source.Heads(ctx)
	if e == nil {
		c.pin.Store(&proof{heads.Finalized, time.Now()})
	}
	return heads, e
}
func (c *Client) Header(ctx context.Context, height int64) (ethsource.Header, error) {
	return c.source.Header(ctx, height)
}
func (c *Client) checkPin(ctx context.Context, final ethsource.Header) error {
	p := c.pin.Load()
	if p == nil || time.Since(p.at) >= 12*time.Second {
		h, e := c.Heads(ctx)
		if e != nil {
			return e
		}
		p = &proof{h.Finalized, time.Now()}
	}
	if p.final == final {
		return nil
	}
	if final.Height >= p.final.Height || final.Time >= p.final.Time {
		return ethsource.ErrEvidence
	}
	h, e := c.Header(ctx, final.Height)
	if e != nil {
		return e
	}
	if h != final {
		return ethsource.ErrEvidence
	}
	return nil
}

type call struct {
	Version string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}
type response struct {
	Version string `json:"jsonrpc"`
	ID      int
	Result  json.RawMessage
	Error   json.RawMessage
}
type cooldown struct{ delay time.Duration }

func (c cooldown) Error() string { return ethsource.ErrRateLimit.Error() }
func (c cooldown) Unwrap() error { return ethsource.ErrRateLimit }
func RetryAfter(err error) time.Duration {
	var c cooldown
	if errors.As(err, &c) {
		return c.delay
	}
	return ethsource.RetryAfter(err)
}
func after(s string) time.Duration {
	if d, e := strconv.ParseUint(s, 10, 64); e == nil {
		return time.Duration(min(d, 86400)) * time.Second
	}
	if t, e := http.ParseTime(s); e == nil {
		return min(24*time.Hour, max(0, time.Until(t)))
	}
	return 0
}
func (c *Client) request(ctx context.Context, calls []call, capBytes int) ([]json.RawMessage, error) {
	if len(calls) == 0 || len(calls) > c.batch {
		return nil, ethsource.ErrInvalid
	}
	var payload any = calls
	if len(calls) == 1 {
		payload = calls[0]
	}
	b, e := json.Marshal(payload)
	if e != nil {
		return nil, ethsource.ErrInvalid
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(b))
	if e != nil {
		return nil, ethsource.ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	r, e := c.http.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ethsource.ErrUnavailable
	}
	defer r.Body.Close()
	switch r.StatusCode {
	case 429:
		return nil, cooldown{after(r.Header.Get("Retry-After"))}
	case 413:
		return nil, ethsource.ErrRangeLimit
	case 503:
		if s := r.Header.Get("Retry-After"); s != "" {
			return nil, cooldown{after(s)}
		}
		return nil, ethsource.ErrUnavailable
	case 200:
	default:
		return nil, ethsource.ErrUnavailable
	}
	b, e = io.ReadAll(io.LimitReader(r.Body, int64(capBytes)+1))
	if e != nil {
		return nil, ethsource.ErrUnavailable
	}
	if len(b) > capBytes {
		return nil, ethsource.ErrRangeLimit
	}
	if !uniqueRPC(b) {
		return nil, evidence("ambiguous JSON")
	}
	var responses []response
	if len(calls) == 1 {
		var x response
		if json.Unmarshal(b, &x) != nil {
			return nil, evidence("reply envelope")
		}
		responses = []response{x}
	} else if json.Unmarshal(b, &responses) != nil || len(responses) != len(calls) {
		return nil, evidence("incomplete batch")
	}
	out := make([]json.RawMessage, len(calls))
	for _, x := range responses {
		if x.Version != "2.0" || x.ID < 1 || x.ID > len(calls) || out[x.ID-1] != nil {
			return nil, evidence("reply identity")
		}
		if x.Error != nil {
			if x.Result != nil {
				return nil, evidence("conflicting result")
			}
			return nil, ethsource.ErrUnavailable
		}
		if x.Result == nil || bytes.Equal(x.Result, []byte("null")) {
			return nil, evidence("missing result")
		}
		out[x.ID-1] = x.Result
	}
	return out, nil
}
func rpc(id int, m string, params ...any) call { return call{"2.0", id, m, params} }
func evidence(where string) error              { return fmt.Errorf("%w: %s", ethsource.ErrEvidence, where) }

// VerifyRecipient checks an ordinary address only at the freshly observed
// current execution header. It never uses historical code to settle payment.
func (c *Client) VerifyRecipient(ctx context.Context, recipient string, latest ethsource.Header) (bool, error) {
	addr, ok := ordinaryAddress(recipient)
	age := time.Now().Unix() - latest.Time
	if !ok || addr != recipient || latest.Height <= 0 || age > 60 || age < -5 {
		return false, ethsource.ErrEvidence
	}
	res, e := c.request(ctx, []call{rpc(1, "eth_getCode", addr, numeric(latest.Height))}, 8<<10)
	if e != nil {
		return false, e
	}
	var code string
	if json.Unmarshal(res[0], &code) != nil || !strings.HasPrefix(code, "0x") || len(code)%2 != 0 || (len(code) > 2 && !hexdigits(code[2:])) {
		return false, evidence("current account code")
	}
	canonical, e := c.Header(ctx, latest.Height)
	if e != nil {
		return false, e
	}
	if canonical != latest {
		return false, evidence("current header changed during code check")
	}
	return code == "0x", nil
}
