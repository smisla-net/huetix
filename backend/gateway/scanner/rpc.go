package scanner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
)

// HTTP uses only standard JSON-RPC read methods. Supplied credentials remain
// in the configured URL; error values do not echo URLs, bodies or remote text.
type HTTP struct {
	endpoint          string
	client            *http.Client
	maxLogs           int
	workspace         bool
	usdcSample        *USDCAttemptSample
	usdcPriority      atomic.Pointer[atomic.Int32]
	previewQuotaUntil atomic.Pointer[time.Time]
	slowLogsUntil     atomic.Pointer[time.Time]
}

// resultCap is the documented maximum result count of this endpoint. Hitting
// it is ambiguous (some servers truncate); split rather than accepting it.
// No client can detect an arbitrary silently omitted log from unrelated txs;
// completeness below that cap is explicitly entrusted to the configured RPC.
func NewHTTP(endpoint string, resultCap int) (*HTTP, error) {
	return newHTTP(endpoint, resultCap, nil)
}

// NewWorkspaceHTTP accepts only a public HTTPS endpoint entered in Workspace.
func NewWorkspaceHTTP(endpoint string, resultCap int) (*HTTP, error) {
	dial, err := bscrpc.DialContext(endpoint)
	if err != nil {
		return nil, ErrInvalid
	}
	h, err := newHTTP(endpoint, resultCap, dial)
	if err == nil {
		h.workspace = true
	}
	return h, err
}

func newHTTP(endpoint string, resultCap int, dial func(context.Context, string, string) (net.Conn, error)) (*HTTP, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Hostname() == "" || u.Fragment != "" || u.User != nil || resultCap < 1 || resultCap > 8192 {
		return nil, ErrInvalid
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsValid() && ip.IsLoopback()) {
		return nil, ErrInvalid
	}
	return &HTTP{endpoint: endpoint, maxLogs: resultCap, client: &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:           dial,
			MaxIdleConns:          12,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
		},
	}}, nil
}
func (h *HTTP) Close() { h.client.CloseIdleConnections() }

type rpcError struct {
	Code    int
	Message string
}
type rpcEnvelope struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

const maxBody = 4 << 20

var errRetry = errors.New("transient RPC failure")
var errLogIndexBehind = fmt.Errorf("%w: log index behind", errRetry)
var errLogIndexRetriesExhausted = fmt.Errorf("%w: eth_getLogs transient retries exhausted", ErrUnavailable)
var errPreviewProviderQuotaDeferred = errors.New("BSC confirmation deferred by financial endpoint cooldown")

// rpcCooldownError keeps a provider's retry window without exposing its
// response text, URL, credential, or rate-plan information.
type rpcCooldownError struct {
	after    time.Duration
	explicit bool
	http429  bool // Actual HTTP status only; never inferred from the envelope or retry hint.
}

func (e *rpcCooldownError) Error() string { return "BSC RPC unavailable: endpoint cooldown" }
func (e *rpcCooldownError) Unwrap() error { return ErrUnavailable }

// providerRetryDelay returns a provider's explicit delay, including zero.
// The scheduling loop supplies its normal poll floor if the delay is zero.
// Only a missing/invalid hint needs exponential quota backoff.
func providerRetryDelay(err error, attempt uint) (time.Duration, bool) {
	var throttle *rpcCooldownError
	if !errors.As(err, &throttle) {
		return 0, false
	}
	if throttle.explicit {
		return throttle.after, true
	}
	return min(10*time.Minute, (40*time.Second)<<min(7, max(1, attempt)-1)), true
}
func providerRetryAfter(value string, now time.Time) (time.Duration, bool) {
	const capDelay = 24 * time.Hour
	value = strings.TrimSpace(value)
	if seconds, e := strconv.ParseUint(value, 10, 64); e == nil {
		return time.Duration(min(seconds, uint64(capDelay/time.Second))) * time.Second, true
	}
	if retry, e := http.ParseTime(value); e == nil {
		return min(capDelay, max(0, retry.Sub(now))), true
	}
	return 0, false
}

// A financial HTTP 429 or classified RPC quota response with an explicit
// positive Retry-After pauses only this client's advisory path.
// Keep the deadline even after expiry so older hints cannot reappear.
func (h *HTTP) noteFinancialPreviewQuota(value string, now time.Time) {
	delay, explicit := providerRetryAfter(value, now)
	if !explicit || delay <= 0 {
		return
	}
	until := now.Add(delay)
	for {
		prior := h.previewQuotaUntil.Load()
		if prior != nil && !until.After(*prior) {
			return
		}
		if h.previewQuotaUntil.CompareAndSwap(prior, &until) {
			return
		}
	}
}

func (h *HTTP) previewQuotaPaused(now time.Time) bool {
	until := h.previewQuotaUntil.Load()
	return until != nil && now.Before(*until)
}

func (h *HTTP) previewCheckedAfterQuota(checked time.Time) bool {
	until := h.previewQuotaUntil.Load()
	return until == nil || !checked.Before(*until)
}

const (
	logProbeTimeout = 3 * time.Second
	logCallBudget   = 18 * time.Second // two former probes plus one normal 12s HTTP request
)

func (h *HTTP) call(ctx context.Context, method string, params []any, out any) error {
	if trace := catchUpTraceFrom(ctx); trace != nil {
		began := time.Now()
		trace.entry.RPCCalls++
		defer func() { trace.entry.RPCElapsed += time.Since(began) }()
	}
	req, e := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if e != nil {
		return ErrInvalid
	}
	var logDeadline time.Time
	var fullWait bool
	if h.workspace && method == "eth_getLogs" {
		now := time.Now()
		logDeadline = now.Add(logCallBudget)
		until := h.slowLogsUntil.Load()
		fullWait = until != nil && now.Before(*until)
	}
	onlyIndexBehind := true
	for i := 0; i < 3; i++ {
		if e = ctx.Err(); e != nil {
			return e
		}
		var throttle *rpcCooldownError
		attempt := ctx
		var cancel context.CancelFunc
		var started time.Time
		if !logDeadline.IsZero() {
			started = time.Now()
			if !started.Before(logDeadline) {
				break
			}
			deadline := logDeadline
			if !fullWait && i < 2 && started.Add(logProbeTimeout).Before(deadline) {
				deadline = started.Add(logProbeTimeout)
			}
			attempt, cancel = context.WithDeadline(ctx, deadline)
		}
		e = h.onceWithRateNotice(attempt, method, req, out, financialLane, i > 0, func(hint string, http429 bool) {
			after, explicit := providerRetryAfter(hint, time.Now())
			throttle = &rpcCooldownError{after: after, explicit: explicit, http429: http429}
		})
		if cancel != nil {
			expired := errors.Is(attempt.Err(), context.DeadlineExceeded)
			cancel()
			if ctx.Err() != nil && throttle == nil {
				return ctx.Err()
			}
			// A short probe can recover from an isolated stall. Once it
			// expires, let this same range finish with the normal timeout.
			// Only a slow success changes the next calls on this client.
			// Preserve classified responses such as errLogIndexBehind and
			// their provider-specific backoff even at the probe deadline.
			if expired && (errors.Is(e, context.DeadlineExceeded) || e == errRetry) {
				fullWait = true
				e = errRetry
			} else if e == nil && time.Since(started) >= logProbeTimeout {
				until := time.Now().Add(time.Minute)
				h.slowLogsUntil.Store(&until)
			}
		}
		if errors.Is(e, errRetry) && throttle != nil {
			return throttle
		}
		if !errors.Is(e, errRetry) {
			return e
		}
		onlyIndexBehind = onlyIndexBehind && errors.Is(e, errLogIndexBehind)
		if i == 2 && onlyIndexBehind {
			return errLogIndexRetriesExhausted
		}
		if i == 2 || method == "eth_getBlockReceipts" {
			break
		}
		delay := time.Duration(150<<i) * time.Millisecond
		if errors.Is(e, errLogIndexBehind) {
			delay = (600 * time.Millisecond) << i
		}
		if !logDeadline.IsZero() && time.Until(logDeadline) <= delay {
			break
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return fmt.Errorf("%w: %s transient retries exhausted", ErrUnavailable, method)
}
func (h *HTTP) once(ctx context.Context, method string, body []byte, out any) error {
	return h.onceWithRateNotice(ctx, method, body, out, financialLane, false, nil)
}
func (h *HTTP) onceWithRateNotice(ctx context.Context, method string, body []byte, out any, lane uint8, retry bool, onLimit func(string, bool)) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, bytes.NewReader(body))
	if e != nil {
		return ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	if s := h.usdcSample; s != nil && !s.finished.Load() {
		req = req.WithContext(context.WithValue(ctx, attemptTagKey{}, attemptTag{lane: lane, method: rpcMethodClass(method), retry: retry}))
	}
	// An already admitted advisory request may finish. Recheck before each
	// subsequent request, including inside an in-flight provisional proof.
	if lane == previewLane && h.previewQuotaPaused(time.Now()) {
		return errPreviewProviderQuotaDeferred
	}
	resp, e := h.client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errRetry
	}
	defer resp.Body.Close()
	if lane == financialLane && resp.StatusCode == http.StatusTooManyRequests {
		h.noteFinancialPreviewQuota(resp.Header.Get("Retry-After"), time.Now())
	}
	if onLimit != nil {
		status := resp.StatusCode
		hint := resp.Header.Get("Retry-After")
		switch status {
		case http.StatusTooManyRequests:
			onLimit(hint, true)
		case http.StatusServiceUnavailable:
			// A bare Workspace 503 takes the normal bounded transient path.
			if !h.workspace || lane != financialLane || len(resp.Header.Values("Retry-After")) != 0 {
				onLimit(hint, false)
			}
		case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusGatewayTimeout:
			if h.workspace && lane == financialLane && hint != "" {
				if _, explicit := providerRetryAfter(hint, time.Now()); explicit {
					onLimit(hint, false)
				}
			}
		}
	}
	if resp.StatusCode == 429 || resp.StatusCode == 408 || resp.StatusCode >= 500 {
		return errRetry
	}
	if method == "eth_getLogs" && resp.StatusCode == 413 {
		return ErrRange
	}
	if resp.StatusCode != 200 && !(method == "eth_getLogs" && resp.StatusCode == 400) {
		return fmt.Errorf("%w: %s HTTP %d", ErrUnavailable, method, resp.StatusCode)
	}
	w, e := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if e != nil {
		return errRetry
	}
	if len(w) > maxBody {
		if method == "eth_getLogs" {
			return ErrRange
		}
		return ErrInvalid
	}
	if !uniqueJSON(w) {
		return ErrInvalid
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(w, &keys) != nil {
		return ErrInvalid
	}
	for k := range keys {
		switch k {
		case "jsonrpc", "id", "result", "error":
		default:
			return ErrInvalid
		}
	}
	var env rpcEnvelope
	if json.Unmarshal(w, &env) != nil || env.Version != "2.0" || string(env.ID) != "1" {
		return ErrInvalid
	}
	if _, hasError := keys["error"]; h.workspace && hasError && len(env.Result) != 0 &&
		(method == "eth_getTransactionReceipt" || method == "eth_getBlockReceipts") {
		return ErrInvalid
	}
	if env.Error != nil {
		if len(env.Result) != 0 {
			return ErrInvalid
		}
		m := strings.ToLower(env.Error.Message)
		if env.Error.Code == 429 || env.Error.Code == -32029 || strings.Contains(m, "rate limit") || strings.Contains(m, "too many requests") ||
			strings.Contains(m, "daily") && (strings.Contains(m, "limit") || strings.Contains(m, "quota")) || strings.Contains(m, "quota exceeded") {
			hint := resp.Header.Get("Retry-After")
			if lane == financialLane {
				h.noteFinancialPreviewQuota(hint, time.Now())
			}
			if onLimit != nil {
				onLimit(hint, false)
			}
			return errRetry
		}
		if strings.Contains(m, "timeout") {
			return errRetry
		}
		// A provider can publish a finalized head just before its log index
		// reaches it. A retry must still fetch the entire filtered range.
		if h.workspace && lane == financialLane && method == "eth_getLogs" &&
			env.Error.Code == -32000 && logIndexBehind(m) {
			if hint := resp.Header.Get("Retry-After"); hint != "" && onLimit != nil {
				if _, explicit := providerRetryAfter(hint, time.Now()); explicit {
					onLimit(hint, false)
				}
			}
			return errLogIndexBehind
		}
		if method == "eth_getLogs" && (env.Error.Code == -32005 || strings.Contains(m, "range") || strings.Contains(m, "too many results") || strings.Contains(m, "response size") || strings.Contains(m, "too many addresses")) {
			return ErrRange
		}
		return fmt.Errorf("%w: %s RPC code %d", ErrUnavailable, method, env.Error.Code)
	}
	if resp.StatusCode != 200 {
		return ErrUnavailable
	}
	if h.workspace && lane == financialLane && !retry && method == "eth_getTransactionReceipt" &&
		len(keys) == 3 && string(env.Result) == "null" {
		return errReceiptNotIndexed
	}
	if len(env.Result) == 0 || string(env.Result) == "null" {
		return fmt.Errorf("%w: %s returned no result", ErrUnavailable, method)
	}
	if json.Unmarshal(env.Result, out) != nil {
		return ErrInvalid
	}
	return nil
}

func logIndexBehind(message string) bool {
	message, prefix := strings.CutPrefix(message, "block ")
	message, suffix := strings.CutSuffix(message, " of this node, retry later")
	block, latest, split := strings.Cut(message, " is beyond the latest block ")
	if !prefix || !suffix || !split {
		return false
	}
	height, heightErr := strconv.ParseUint(block, 10, 64)
	tip, tipErr := strconv.ParseUint(latest, 10, 64)
	return heightErr == nil && tipErr == nil && height > tip
}

func uniqueJSON(w []byte) bool {
	d := json.NewDecoder(bytes.NewReader(w))
	d.UseNumber()
	var visit func(int) bool
	visit = func(depth int) bool {
		if depth > 64 {
			return false
		}
		v, e := d.Token()
		if e != nil {
			return false
		}
		c, ok := v.(json.Delim)
		if !ok {
			return true
		}
		switch c {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return false
				}
				s, ok := k.(string)
				s = strings.ToLower(s)
				if !ok || seen[s] {
					return false
				}
				seen[s] = true
				if !visit(depth + 1) {
					return false
				}
			}
			z, e := d.Token()
			return e == nil && z == json.Delim('}')
		case '[':
			for d.More() {
				if !visit(depth + 1) {
					return false
				}
			}
			z, e := d.Token()
			return e == nil && z == json.Delim(']')
		}
		return false
	}
	if !visit(0) {
		return false
	}
	_, e := d.Token()
	return e == io.EOF
}
func hexQ(n uint64) string { return "0x" + strconv.FormatUint(n, 16) }
func (h *HTTP) Finalized(ctx context.Context) (Header, error) {
	var chain string
	if e := h.call(ctx, "eth_chainId", []any{}, &chain); e != nil {
		return Header{}, e
	}
	n, e := quantity(chain)
	if e != nil {
		return Header{}, fmt.Errorf("%w: invalid BSC chain ID", ErrInvalid)
	}
	if n != ChainID {
		return Header{}, fmt.Errorf("%w: %w", ErrInvalid, ErrWrongChain)
	}
	return h.header(ctx, "finalized")
}
func (h *HTTP) Header(ctx context.Context, num uint64) (Header, error) {
	v, e := h.header(ctx, hexQ(num))
	if e == nil && v.Height != num {
		return Header{}, ErrInvalid
	}
	return v, e
}

type rpcCall func(context.Context, string, []any, any) error

func (h *HTTP) header(ctx context.Context, tag string) (Header, error) {
	return readHeader(ctx, tag, h.call)
}

type rpcHeaderFields struct{ Number, Hash, Timestamp string }

func readHeader(ctx context.Context, tag string, call rpcCall) (Header, error) {
	var v rpcHeaderFields
	if e := call(ctx, "eth_getBlockByNumber", []any{tag, false}, &v); e != nil {
		return Header{}, e
	}
	return v.header()
}

func (v rpcHeaderFields) header() (Header, error) {
	hi, e := quantity(v.Number)
	if e != nil {
		return Header{}, e
	}
	t, e := quantity(v.Timestamp)
	if e != nil {
		return Header{}, e
	}
	out := Header{Height: hi, Hash: strings.ToLower(v.Hash), Time: t}
	if !goodHeader(out) {
		return Header{}, ErrInvalid
	}
	return out, nil
}
func (h *HTTP) Logs(ctx context.Context, from, to uint64, addresses []string) ([]Log, error) {
	return readLogs(ctx, from, to, addresses, h.maxLogs, h.call)
}
func readLogs(ctx context.Context, from, to uint64, addresses []string, maxLogs int, call rpcCall) ([]Log, error) {
	return readLogsForContract(ctx, from, to, addresses, USDT, maxLogs, call)
}
func readLogsForContract(ctx context.Context, from, to uint64, addresses []string, contract string, maxLogs int, call rpcCall) ([]Log, error) {
	if from > to || len(addresses) == 0 || len(addresses) > 256 {
		return nil, ErrInvalid
	}
	topics := make([]string, 0, len(addresses))
	for _, a := range addresses {
		if !hexN(a, 20) {
			return nil, ErrInvalid
		}
		topics = append(topics, "0x"+strings.Repeat("0", 24)+strings.ToLower(a[2:]))
	}
	var logs []Log
	e := call(ctx, "eth_getLogs", []any{map[string]any{"fromBlock": hexQ(from), "toBlock": hexQ(to), "address": contract, "topics": []any{Transfer, nil, topics}}}, &logs)
	if e != nil {
		return nil, e
	}
	if len(logs) >= maxLogs {
		return nil, ErrRange
	}
	if logs == nil {
		return nil, ErrInvalid
	}
	return logs, nil
}
func (h *HTTP) Receipt(ctx context.Context, tx string) (Receipt, error) {
	return readReceipt(ctx, tx, h.call)
}
func readReceipt(ctx context.Context, tx string, call rpcCall) (Receipt, error) {
	var r Receipt
	if !hexN(tx, 32) {
		return r, ErrInvalid
	}
	e := call(ctx, "eth_getTransactionReceipt", []any{tx}, &r)
	return r, e
}
