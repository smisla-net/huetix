package bnbsource

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
)

type httpRPC struct {
	endpoint  string
	client    *http.Client
	nextID    atomic.Uint64
	rateGate  rpcRateGate
	pace      rpcPaceGate
	now       func() time.Time
	workspace bool
}

// NewClient creates a single, direct HTTPS lane. Its endpoint is configuration
// only; errors deliberately omit endpoint, request, response and provider data.
func NewClient(endpoint string) (*Client, error) {
	return newClient(endpoint, (&net.Dialer{Timeout: 4 * time.Second}).DialContext, 2)
}

func newClient(endpoint string, dial func(context.Context, string, string) (net.Conn, error), idlePerHost int) (*Client, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || strings.TrimSpace(endpoint) != endpoint || parsed.Scheme != "https" ||
		parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, ErrUnavailable
	}
	tr := &http.Transport{
		DialContext:            dial,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
		MaxIdleConnsPerHost:    idlePerHost,
		IdleConnTimeout:        30 * time.Second,
	}
	return NewVerifier(newHTTPRPC(endpoint, tr)), nil
}

// NewGrossDirectClient is a separately configured HTTPS verifier for one
// recipient. NewClient continues to require historical recipient code.
func NewGrossDirectClient(endpoint, recipient string) (*Client, error) {
	c, err := NewClient(endpoint)
	if err != nil {
		return nil, err
	}
	return NewGrossDirectVerifier(c.rpc, recipient)
}

// NewWorkspaceGrossDirectClient keeps one native BNB verifier on the Workspace
// public HTTPS endpoint for the installation's durable watch roster.
func NewWorkspaceGrossDirectClient(endpoint string) (*Client, error) {
	dial, err := bscrpc.DialContext(endpoint)
	if err != nil {
		return nil, ErrUnavailable
	}
	// An HTTP/1.1 scan can use one connection per height. Retain the
	// whole window across polls so the next pass need not redial.
	c, err := newClient(endpoint, dial, MaxCoverageWindow)
	if err != nil {
		return nil, err
	}
	// Pace the boundary and block reads. Per-transfer receipts must fit in
	// one scan, as must the recipient checks for up to MaxWatched addresses.
	// The provider cooldown still covers every method.
	h := c.rpc.(*httpRPC)
	h.workspace = true
	h.pace.interval = time.Second / workspaceBlockRPS
	h.pace.blockReadsOnly = true
	return NewSharedGrossDirectVerifier(h), nil
}

// CloseIdleConnections releases the HTTP transport's idle connections after
// a managed client stops. Clients supplied by callers do not own a transport.
func (c *Client) CloseIdleConnections() {
	if c != nil {
		if rpc, ok := c.rpc.(*httpRPC); ok {
			rpc.client.CloseIdleConnections()
		}
	}
}

func newHTTPRPC(endpoint string, tr http.RoundTripper) *httpRPC {
	return &httpRPC{endpoint: endpoint, now: time.Now, client: &http.Client{
		Transport: tr, Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

const (
	transactionReceiptLimit = 1 << 20
	blockReceiptsLimit      = 24 << 20
)

func rpcLimit(method string, params []any) (int, bool) {
	switch method {
	case "eth_getBlockByNumber":
		if len(params) != 2 {
			return 0, false
		}
		full, ok := params[1].(bool)
		if !ok {
			return 0, false
		}
		if full {
			return 24 << 20, true
		}
		return 2 << 20, true
	case "eth_getTransactionReceipt":
		return transactionReceiptLimit, true
	case "eth_getBlockReceipts":
		if len(params) == 1 {
			tag, ok := params[0].(string)
			if height, valid := quantity64(tag); ok && valid && height > 0 {
				return blockReceiptsLimit, true
			}
		}
		return 0, false
	case "eth_getCode":
		return 128 << 10, true
	case "eth_chainId", "eth_getBlockTransactionCountByHash":
		return 4 << 10, true
	default:
		return 0, false
	}
}

func (c *Client) call(ctx context.Context, method string, params ...any) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	limit, ok := rpcLimit(method, params)
	if !ok {
		return nil, refused("unsupported RPC method")
	}
	if params == nil {
		params = []any{}
	}
	result, err := c.rpc.Call(ctx, method, params)
	return checkedRPCResult(ctx, result, err, limit)
}

func checkedRPCResult(ctx context.Context, result json.RawMessage, err error, limit int) (json.RawMessage, error) {
	if err != nil {
		switch {
		case errors.Is(err, ErrEvidence):
			return nil, refused("RPC evidence")
		case errors.Is(err, ErrLimit):
			return nil, ErrLimit
		case errors.Is(err, ErrRateLimited):
			return nil, ErrRateLimited
		case errors.Is(err, ErrRateCooldown):
			return nil, ErrRateCooldown
		case errors.Is(err, ErrProviderBackoff):
			return nil, ErrProviderBackoff
		case errors.Is(err, ErrRPCQuota):
			return nil, ErrRPCQuota
		default:
			return nil, ErrUnavailable
		}
	}
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	if len(result) > limit {
		return nil, ErrLimit
	}
	if len(result) == 0 || nullResult(result) {
		return nil, ErrUnavailable
	}
	return result, nil
}

func nullResult(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func (h *httpRPC) Call(ctx context.Context, method string, params []any) (json.RawMessage, error) {
	result, _, err := h.callWithRetry(ctx, method, params)
	return result, err
}

// The boolean identifies a result from the initial wire request.
func (h *httpRPC) callWithRetry(ctx context.Context, method string, params []any) (json.RawMessage, bool, error) {
	result, err := h.callWithBudget(ctx, method, params, 0, nil)
	if !h.workspace || !errors.Is(err, errTransientRead) {
		return result, err == nil, err
	}
	// Only retry the current read. The new wire request re-enters both
	// admission gates and shares the caller's original operation deadline.
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, false, ErrUnavailable
	case <-timer.C:
		result, err = h.callWithBudget(ctx, method, params, 0, nil)
		if errors.Is(err, errTransientRead) {
			err = ErrUnavailable
		}
		return result, false, err
	}
}

var errTransientRead = errors.New("temporary BNB RPC failure")

func temporaryTransport(err error) bool {
	var e net.Error
	return errors.As(err, &e) && e.Timeout() || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE)
}

func (h *httpRPC) callWithBudget(ctx context.Context, method string, params []any, maxWire int64, read *int) (json.RawMessage, error) {
	limit, ok := rpcLimit(method, params)
	if !ok || (method == "eth_getBlockReceipts" && (!h.workspace || read != nil)) {
		return nil, ErrEvidence
	}
	id := h.nextID.Add(1)
	payload, err := json.Marshal(struct {
		Version string `json:"jsonrpc"`
		ID      uint64 `json:"id"`
		Method  string `json:"method"`
		Params  []any  `json:"params"`
	}{"2.0", id, method, params})
	if err != nil {
		return nil, ErrEvidence
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	// Only the durable Workspace scanner requests compressed full blocks.
	// Keep buyer previews on their original, wire-accounted byte budget.
	allowGzip := h.workspace && read == nil && maxWire == 0 && numberedFullBlock(method, params)
	if allowGzip {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	if h.rateGate.blocked(h.now()) {
		return nil, ErrRateCooldown
	}
	if !h.pace.admit(ctx, method) {
		return nil, ErrUnavailable
	}
	if h.rateGate.blocked(h.now()) {
		return nil, ErrRateCooldown
	}
	resp, err := h.client.Do(req)
	if err != nil {
		if h.workspace && ctx.Err() == nil && temporaryTransport(err) {
			return nil, errTransientRead
		}
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		now := h.now()
		h.rateGate.extend(now, retryAfter429(resp.Header.Values("Retry-After"), now))
		return nil, ErrRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		if h.workspace {
			switch resp.StatusCode {
			case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				if hints := resp.Header.Values("Retry-After"); len(hints) != 0 {
					now := h.now()
					h.rateGate.extend(now, retryAfter429(hints, now))
					return nil, ErrProviderBackoff
				}
				return nil, errTransientRead
			}
		}
		return nil, ErrUnavailable
	}
	types, encodings := resp.Header.Values("Content-Type"), resp.Header.Values("Content-Encoding")
	compressed := allowGzip && len(encodings) == 1 && strings.EqualFold(encodings[0], "gzip")
	if len(types) != 1 || len(encodings) > 1 ||
		(len(encodings) == 1 && !compressed && !strings.EqualFold(encodings[0], "identity")) ||
		resp.Uncompressed || resp.Header.Get("Content-Range") != "" {
		return nil, ErrEvidence
	}
	media, paramsContent, err := mime.ParseMediaType(types[0])
	if charset := paramsContent["charset"]; err != nil || media != "application/json" ||
		(charset != "" && !strings.EqualFold(charset, "utf-8")) {
		return nil, ErrEvidence
	}
	// Account for the small JSON-RPC envelope around the bounded result.
	wireLimit := int64(limit + 1024)
	if maxWire > 0 && maxWire < wireLimit {
		wireLimit = maxWire
	}
	if resp.ContentLength > wireLimit {
		return nil, ErrLimit
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, wireLimit+1))
	if read != nil {
		*read += len(body)
	}
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	if int64(len(body)) > wireLimit {
		return nil, ErrLimit
	}
	if err != nil {
		// net/http reports a short declared or interrupted chunked body
		// as an unexpected EOF. A complete malformed envelope still fails
		// below, and a bounded preview never retries an interrupted sample.
		if h.workspace && read == nil && errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTransientRead
		}
		return nil, ErrUnavailable
	}
	if compressed {
		body, err = decodeFullBlock(body, wireLimit)
		if ctx.Err() != nil {
			return nil, ErrUnavailable
		}
		if err != nil {
			return nil, err
		}
	}
	envelope, ok := object(body)
	if !ok || text(envelope["jsonrpc"]) != "2.0" || string(envelope["id"]) != strconv.FormatUint(id, 10) {
		return nil, ErrEvidence
	}
	result, hasResult := envelope["result"]
	failure, hasError := envelope["error"]
	if hasResult == hasError {
		return nil, ErrEvidence
	}
	if hasError {
		if m, ok := object(failure); ok && text(m["message"]) != "" {
			if code, err := strconv.ParseInt(string(m["code"]), 10, 32); err == nil {
				if h.workspace && rpcQuotaError(code, text(m["message"])) {
					now := h.now()
					h.rateGate.extend(now, retryAfter429(resp.Header.Values("Retry-After"), now))
					return nil, ErrRPCQuota
				}
				return nil, ErrUnavailable
			}
		}
		return nil, ErrEvidence
	}
	return result, nil
}

func numberedFullBlock(method string, params []any) bool {
	if method != "eth_getBlockByNumber" || len(params) != 2 || params[1] != true {
		return false
	}
	tag, _ := params[0].(string)
	height, ok := quantity64(tag)
	return ok && height > 0
}

// The complete wire body is already bounded. Accept exactly one member
// and read to EOF to verify its checksum before trusting even an RPC error.
func decodeFullBlock(wire []byte, limit int64) ([]byte, error) {
	src := bytes.NewReader(wire)
	z, err := gzip.NewReader(src)
	if err != nil {
		return nil, ErrEvidence
	}
	z.Multistream(false)
	data, err := io.ReadAll(io.LimitReader(z, limit+1))
	closeErr := z.Close()
	if int64(len(data)) > limit {
		return nil, ErrLimit
	}
	if err != nil || closeErr != nil || src.Len() != 0 {
		return nil, ErrEvidence
	}
	return data, nil
}
