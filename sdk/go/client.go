// Package merchant is a server-side Huetix Merchant API client with independent
// profiles for v1 USD and v2 fixed-rate BSC USDT. It does not transfer funds,
// deliver callbacks, manage projects, or credit merchants.
package merchant

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	orderPath        = "/api/merchant/v1/order"
	connectionPath   = "/api/merchant/v1/connection"
	connectionProof  = `{"same_project":true}`
	defaultMethod    = "usdt.bep20"
	maxResponseBytes = 64 * 1024
)

var (
	originPattern    = regexp.MustCompile("^https://([A-Za-z0-9.-]+)(:([0-9]{1,5}))?/?$")
	hostLabel        = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	tokenPattern     = regexp.MustCompile("^hxp1_[A-Za-z0-9_-]{43}$")
	requestIDPattern = regexp.MustCompile("^[0-9a-f]{32}$")
	projectPattern   = regexp.MustCompile("^prj_[a-f0-9]{32}$")
	usdPattern       = regexp.MustCompile("^(0|[1-9][0-9]{0,28})([.][0-9]{1,2})?$")
)

// OrderStatus is the saved status reported by Huetix, not a callback receipt.
type OrderStatus uint8

const (
	Waiting   OrderStatus = 1
	Paid      OrderStatus = 2
	Expired   OrderStatus = 3
	Cancelled OrderStatus = 4
)

// Order contains the exact v1 terms. A nil optional field was not supplied.
// Numeric money strings are never converted to float or repriced by the SDK.
type Order struct {
	ExternalOrderID string
	TradeID         string
	TradeType       string
	Money           string // original USD price
	Amount          string // exact crypto amount to send
	Rate            string
	RateUnit        string
	Fiat            string // USD in Merchant v1
	Crypto          string
	Address         string
	ExpiredAt       int64 // epoch seconds
	Status          OrderStatus
	PaymentURL      string // exact buyer URL on the configured checkout origin
	Created         *bool  // true: POST 201; false: POST 200; nil: GET
	ChainID         *int64
	TokenContract   *string
	Network         *string
	Decimals        *int64
	AmountRaw       *string
	PaymentContract *string
	MemoRequired    *bool
	Memo            *string
	PaymentURI      *string // opaque wallet hint; use PaymentURL for buyer navigation
}

// CreateOrderInput is the shop's original intent. Use the same exact ID,
// USD string, method, and optional contract on a retry.
type CreateOrderInput struct {
	ExternalOrderID string
	Money           string
	TradeType       string // empty selects usdt.bep20
	PaymentContract *string
}

type ClientOptions struct {
	// Timeout is the total request budget, no larger than 120 seconds.
	// If options are omitted, the client uses 30 seconds.
	Timeout time.Duration
}

type ErrorKind string

const (
	APIError       ErrorKind = "api"
	ProtocolError  ErrorKind = "protocol"
	TransportError ErrorKind = "transport"
)

// Error includes only SDK-defined codes and a validated response ID. No
// original errors are wrapped: those may contain URLs, bodies or credentials.
type Error struct {
	Kind           ErrorKind
	Code           string
	HTTPStatus     int  // zero when no reliable response was received
	OutcomeUnknown bool // this POST attempt may already have been saved
	RequestID      string
}

func (e *Error) Error() string {
	if e.HTTPStatus == 0 {
		return e.Code
	}
	return e.Code + " (HTTP " + strconv.Itoa(e.HTTPStatus) + ")"
}

type Client struct {
	origin    string
	authority string
	token     string
	http      *http.Client
	timeout   time.Duration
}

// Format redacts private fields in the usual fmt forms, including %#v and a
// copied Client value. This also avoids accidental token disclosure in logs.
func (Client) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "merchant.Client(configured)")
}

// NewClient accepts only a trusted configured HTTPS checkout origin and a
// project-scoped bearer. It never uses proxy env, cookies, redirects or retries.
func NewClient(checkoutOrigin, token string, options ...ClientOptions) (*Client, error) {
	origin, authority, err := parseOrigin(checkoutOrigin)
	if err != nil {
		return nil, err
	}
	if !validToken(token) {
		return nil, errors.New("invalid project bearer format")
	}
	var timeout time.Duration
	switch len(options) {
	case 0:
		timeout = 30 * time.Second
	case 1:
		timeout = options[0].Timeout
	default:
		return nil, errors.New("at most one client options value is allowed")
	}
	if timeout <= 0 || timeout > 120*time.Second {
		return nil, errors.New("timeout must be greater than zero and at most 120 seconds")
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: -1}
	transport := &http.Transport{
		Proxy: nil, DialContext: dialer.DialContext,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: timeout,
		DisableKeepAlives:   true,
		DisableCompression:  true,
		// A fresh HTTP/1.1 connection per request avoids a retry on a reused
		// transport connection or an HTTP/2 stream retry.
		ForceAttemptHTTP2:      false,
		TLSNextProto:           make(map[string]func(string, *tls.Conn) http.RoundTripper),
		MaxResponseHeaderBytes: 16 * 1024,
	}
	h := &http.Client{Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{origin: origin, authority: authority, token: token, http: h, timeout: timeout}, nil
}

func parseOrigin(raw string) (base, authority string, err error) {
	m := originPattern.FindStringSubmatch(raw)
	if m == nil {
		return "", "", errors.New("checkout origin must be a configured HTTPS origin")
	}
	host := strings.ToLower(m[1])
	if len(host) > 253 || !strings.Contains(host, ".") {
		return "", "", errors.New("invalid checkout origin")
	}
	for _, part := range strings.Split(host, ".") {
		if !hostLabel.MatchString(part) {
			return "", "", errors.New("invalid checkout origin")
		}
	}
	authority = host
	if m[3] != "" {
		n, e := strconv.ParseUint(m[3], 10, 16)
		if e != nil || n == 0 {
			return "", "", errors.New("invalid checkout origin")
		}
		// An explicit :443 is significant to Huetix's exact Host admission.
		authority += ":" + m[3]
	}
	return "https://" + authority, authority, nil
}

func validToken(token string) bool {
	if !tokenPattern.MatchString(token) {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token[5:])
	return err == nil && len(raw) == 32 && base64.RawURLEncoding.EncodeToString(raw) == token[5:]
}

func nonemptyText(s string) bool {
	return s != "" && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validRef(s string) bool {
	return nonemptyText(s) && len(s) <= 128 && strings.TrimSpace(s) == s
}

func positiveMoney(pattern *regexp.Regexp, s string) bool {
	return pattern.MatchString(s) && strings.ContainsAny(s, "123456789")
}

func decimalKey(s string) string {
	a, b, _ := strings.Cut(s, ".")
	return a + "." + strings.TrimRight(b, "0")
}

type createPost struct {
	ExternalOrderID string  `json:"external_order_id"`
	Money           string  `json:"money"`
	Method          string  `json:"trade_type"`
	Fiat            string  `json:"fiat"`
	PaymentContract *string `json:"payment_contract,omitempty"`
}

// CreateOrder sends one authenticated POST. If its outcome is unknown,
// keep the same ID and original intent. The client does not repeat it.
func (c *Client) CreateOrder(ctx context.Context, in CreateOrderInput) (Order, error) {
	if ctx == nil || c == nil || c.http == nil {
		return Order{}, errors.New("client and context are required")
	}
	if !validRef(in.ExternalOrderID) {
		return Order{}, errors.New("invalid external order ID")
	}
	if !positiveMoney(usdPattern, in.Money) {
		return Order{}, errors.New("money must be a positive USD decimal string")
	}
	method := in.TradeType
	if method == "" {
		method = defaultMethod
	}
	var requestContract string
	var contract *string
	if in.PaymentContract != nil {
		requestContract = *in.PaymentContract
		if !nonemptyText(requestContract) {
			return Order{}, errors.New("invalid payment method or contract")
		}
		contract = &requestContract
	}
	if !nonemptyText(method) {
		return Order{}, errors.New("invalid payment method or contract")
	}
	payload, err := json.Marshal(createPost{in.ExternalOrderID, in.Money, method, "USD", contract})
	if err != nil || len(payload) > 2048 {
		return Order{}, errors.New("order request exceeds the Merchant API limit")
	}
	if method == "ethereum.erc20" {
		method = "ethereum.eth"
	}
	return c.send(ctx, http.MethodPost, orderPath, payload, in.ExternalOrderID, method, in.Money, requestContract)
}

// ConfirmProject makes one read-only request to confirm that this bearer may
// read the expected, configured project. It does not prove issuance readiness.
// A 404 intentionally does not distinguish an unavailable route or key from
// another project. No failure grants authority or retries a different request.
func (c *Client) ConfirmProject(ctx context.Context, expectedProjectID string) error {
	if ctx == nil || c == nil || c.http == nil {
		return errors.New("client and context are required")
	}
	if !projectPattern.MatchString(expectedProjectID) {
		return errors.New("expected project ID must be canonical")
	}
	transport := &Error{Kind: TransportError, Code: "transport_failed"}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if ctx.Err() != nil {
		return transport
	}
	req, err := c.newMerchantRequest(ctx, http.MethodGet, connectionPath, nil)
	if err != nil {
		return transport
	}
	req.Header.Set("X-Huetix-Expected-Project", expectedProjectID)
	resp, err := c.http.Do(req)
	if err != nil {
		return transport
	}
	defer resp.Body.Close()
	status, requestID := resp.StatusCode, responseRequestID(resp.Header)
	transport.RequestID = requestID
	switch {
	case status == http.StatusNotFound:
		return &Error{Kind: APIError, Code: "project_not_confirmed", HTTPStatus: status, RequestID: requestID}
	case status >= 400 && status <= 599:
		return &Error{Kind: APIError, Code: "connection_check_unavailable", HTTPStatus: status, RequestID: requestID}
	case status != http.StatusOK:
		return &Error{Kind: ProtocolError, Code: "unexpected_http_status", HTTPStatus: status, RequestID: requestID}
	}
	invalid := &Error{Kind: ProtocolError, Code: "invalid_connection_response", HTTPStatus: status, RequestID: requestID}
	cache := resp.Header.Values("Cache-Control")
	limit := int64(len(connectionProof))
	if len(cache) != 1 || cache[0] != "no-store" || !responseIsJSON(resp.Header) ||
		(resp.ContentLength >= 0 && resp.ContentLength != limit) ||
		(len(resp.TransferEncoding) != 0 && (resp.ContentLength >= 0 || len(resp.TransferEncoding) != 1 ||
			!strings.EqualFold(resp.TransferEncoding[0], "chunked"))) {
		return invalid
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || ctx.Err() != nil {
		return transport
	}
	if string(body) != connectionProof {
		return invalid
	}
	return nil
}

// GetOrder reads one saved order by its exact store reference. A read-only
// project bearer needs orders:read. It cannot determine merchant credit or ACK.
func (c *Client) GetOrder(ctx context.Context, externalOrderID string) (Order, error) {
	if ctx == nil || c == nil || c.http == nil {
		return Order{}, errors.New("client and context are required")
	}
	if !validRef(externalOrderID) {
		return Order{}, errors.New("invalid external order ID")
	}
	path := orderPath + "?" + url.Values{"external_order_id": {externalOrderID}}.Encode()
	return c.send(ctx, http.MethodGet, path, nil, externalOrderID, "", "", "")
}

type orderReply struct {
	data      any
	status    int
	requestID string
}

func (r orderReply) invalid(code string, isPost bool) error {
	return &Error{Kind: ProtocolError, Code: code, HTTPStatus: r.status, OutcomeUnknown: isPost, RequestID: r.requestID}
}

func (c *Client) send(ctx context.Context, method, path string, body []byte, ref, rail, money, requestedContract string) (Order, error) {
	reply, err := c.exchange(ctx, method, path, body)
	if err != nil {
		return Order{}, err
	}
	post := method == http.MethodPost
	var created *bool
	if post {
		newOrder := reply.status == http.StatusCreated
		created = &newOrder
	}
	parsed, ok := decodeOrder(reply.data, c.origin, ref, rail, money, created, requestedContract)
	if !ok {
		return Order{}, reply.invalid("invalid_order_response", post)
	}
	return parsed, nil
}

// newMerchantRequest shares headers and authority for the fixed SDK endpoints.
func (c *Client) newMerchantRequest(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, r)
	if err != nil {
		return nil, err
	}
	req.Host = c.authority
	req.GetBody = nil // no replay producer, even if a transport is changed later
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// exchange is the common bounded HTTP envelope, not a fallback across profiles.
func (c *Client) exchange(ctx context.Context, method, path string, body []byte) (orderReply, error) {
	post := method == http.MethodPost
	transport := &Error{Kind: TransportError, Code: "transport_failed", OutcomeUnknown: post}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if ctx.Err() != nil {
		// No transport was invoked for this attempt. Cancellation after this
		// point remains conservative: a sent POST may already be committed.
		transport.OutcomeUnknown = false
		return orderReply{}, transport
	}
	req, err := c.newMerchantRequest(ctx, method, path, body)
	if err != nil {
		return orderReply{}, transport
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return orderReply{}, transport
	}
	defer resp.Body.Close()

	status, requestID := resp.StatusCode, responseRequestID(resp.Header)
	transport.RequestID = requestID // Only body failures can still return this error.
	protocol := func(code string) error {
		return &Error{Kind: ProtocolError, Code: code, HTTPStatus: status, OutcomeUnknown: post, RequestID: requestID}
	}
	if resp.ContentLength > maxResponseBytes {
		return orderReply{}, protocol("response_too_large")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	// A canceled chunked response can finish with EOF instead of a read error.
	if err != nil || ctx.Err() != nil {
		return orderReply{}, transport
	}
	if len(raw) > maxResponseBytes {
		return orderReply{}, protocol("response_too_large")
	}
	if resp.ContentLength >= 0 && int64(len(raw)) != resp.ContentLength {
		return orderReply{}, transport
	}
	var envelope map[string]any
	if responseIsJSON(resp.Header) {
		candidate := strictPacket(raw)
		if n, ok := wireInt(candidate["code"]); ok && n == int64(status) {
			envelope = candidate
		}
	}
	if status != http.StatusOK && !(post && status == http.StatusCreated) {
		if status >= 400 && status <= 599 {
			code := recognizedError(status, envelope["error"])
			return orderReply{}, &Error{Kind: APIError, Code: code, HTTPStatus: status, RequestID: requestID,
				OutcomeUnknown: post && (code == "unexpected_http_error" || (status >= 500 && code != "payment_not_ready"))}
		}
		return orderReply{}, protocol("unexpected_http_status")
	}
	return orderReply{data: envelope["data"], status: status, requestID: requestID}, nil
}

func responseRequestID(h http.Header) string {
	if v := h.Values("X-Request-ID"); len(v) == 1 && requestIDPattern.MatchString(v[0]) {
		return v[0]
	}
	return ""
}

func responseIsJSON(h http.Header) bool {
	types := h.Values("Content-Type")
	encodings := h.Values("Content-Encoding")
	if len(types) != 1 || len(encodings) > 1 ||
		(len(encodings) == 1 && !strings.EqualFold(encodings[0], "identity")) {
		return false
	}
	typ, _, err := mime.ParseMediaType(types[0])
	return err == nil && typ == "application/json"
}
