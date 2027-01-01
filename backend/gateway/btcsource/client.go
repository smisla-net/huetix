// Package btcsource reads the active chain of a trusted Bitcoin Core node.
// Callers own durable progress, confirmation policy and settlement.
package btcsource

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
)

const (
	NetworkBitcoin = "bitcoin:main"
	BitcoinGenesis = "000000000019d6689c085ae165831e934ff763ae46a2a6c172b3f1b60a8ce26f"
	NetworkRegtest = "bitcoin:regtest"
	RegtestGenesis = "0f9188f13cb7b2c71f2a335e3a4fc328bf5beb436012afca590b1a11466e2206"

	defaultTimeout = 8 * time.Second
	maxTimeout     = 30 * time.Second
	maxResponse    = 32 << 20
	minResponse    = 4 << 10
)

var (
	ErrConfig        = errors.New("bitcoin source configuration refused")
	ErrUnavailable   = errors.New("bitcoin RPC unavailable")
	ErrInvalid       = errors.New("bitcoin RPC response invalid")
	ErrWrongChain    = errors.New("bitcoin RPC is on a different chain")
	ErrChainChanged  = errors.New("bitcoin active chain changed during read")
	ErrResponseLimit = errors.New("bitcoin RPC response exceeds bounds")
)

// ClientConfig selects a trusted node's root RPC endpoint. The timeout bounds
// a whole public operation, including admission and all RPCs.
// The optional response limit can reduce, never increase, the hard cap.
type ClientConfig struct {
	Endpoint           string
	Username, Password string
	Timeout            time.Duration
	ResponseLimit      int64
}

func (ClientConfig) String() string   { return "<bitcoin source configuration>" }
func (ClientConfig) GoString() string { return "<bitcoin source configuration>" }

type chainProfile struct {
	network, chain, genesis string
}

type Client struct {
	endpoint, username, password string
	profile                      chainProfile
	timeout                      time.Duration
	limit                        int64
	http                         *http.Client
	admit                        chan struct{}
	rawBlocks                    bool
}

func (*Client) String() string   { return "<bitcoin source>" }
func (*Client) GoString() string { return "<bitcoin source>" }

// NewBitcoin configures mainnet with verified HTTPS or dedicated loopback HTTP.
// The constructor performs no I/O. Each read checks the selected chain.
func NewBitcoin(cfg ClientConfig) (*Client, error) {
	return newClient(cfg, chainProfile{NetworkBitcoin, "main", BitcoinGenesis})
}

// NewPublicCore binds the owner-configurable endpoint to public HTTPS.
// DNS is resolved and validated again at every new connection.
func NewPublicCore(cfg ClientConfig) (*Client, error) {
	dial, err := bscrpc.DialContext(cfg.Endpoint)
	if err != nil {
		return nil, ErrConfig
	}
	client, err := configuredClient(cfg, chainProfile{NetworkBitcoin, "main", BitcoinGenesis}, cfg.Endpoint, dial)
	if err == nil {
		client.rawBlocks = true
	}
	return client, err
}

// NewRegtest configures a separate regtest laboratory on literal loopback HTTP.
func NewRegtest(cfg ClientConfig) (*Client, error) {
	return newClient(cfg, chainProfile{NetworkRegtest, "regtest", RegtestGenesis})
}

func newClient(cfg ClientConfig, profile chainProfile) (*Client, error) {
	endpoint, target, err := rpcEndpoint(cfg.Endpoint, profile.network == NetworkRegtest)
	if err != nil {
		return nil, err
	}
	return configuredClient(cfg, profile, endpoint, func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != target {
			return nil, ErrConfig
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	})
}

func configuredClient(cfg ClientConfig, profile chainProfile, endpoint string, dial func(context.Context, string, string) (net.Conn, error)) (*Client, error) {
	if (cfg.Username == "") != (cfg.Password == "") ||
		!credential(cfg.Username, 128, false) || !credential(cfg.Password, 512, true) {
		return nil, ErrConfig
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.ResponseLimit == 0 {
		cfg.ResponseLimit = maxResponse
	}
	if cfg.Timeout < time.Millisecond || cfg.Timeout > maxTimeout ||
		cfg.ResponseLimit < minResponse || cfg.ResponseLimit > maxResponse {
		return nil, ErrConfig
	}
	transport := &http.Transport{
		DialContext:        dial,
		TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression: true, MaxResponseHeaderBytes: 16 << 10,
		MaxConnsPerHost: 2, MaxIdleConns: 2, MaxIdleConnsPerHost: 2,
		IdleConnTimeout: 15 * time.Second, ResponseHeaderTimeout: cfg.Timeout,
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &Client{endpoint: endpoint, username: cfg.Username, password: cfg.Password, profile: profile,
		timeout: cfg.Timeout, limit: cfg.ResponseLimit, http: client, admit: make(chan struct{}, 2)}, nil
}

func rpcEndpoint(endpoint string, regtest bool) (string, string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && (regtest || u.Scheme != "https")) ||
		u.User != nil || u.Opaque != "" || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return "", "", ErrConfig
	}
	host, port := u.Hostname(), u.Port()
	if u.Scheme == "http" && (port == "" || host != "127.0.0.1" && host != "::1") {
		return "", "", ErrConfig
	}
	if !validRPCHost(host) {
		return "", "", ErrConfig
	}
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port != "" {
		portNumber, err := strconv.ParseUint(port, 10, 16)
		if err != nil || portNumber == 0 || strconv.FormatUint(portNumber, 10) != port {
			return "", "", ErrConfig
		}
		authority = net.JoinHostPort(host, port)
	} else {
		port = "443"
	}
	exact := u.Scheme + "://" + authority
	if endpoint != exact && endpoint != exact+"/" {
		return "", "", ErrConfig
	}
	return exact + "/", net.JoinHostPort(host, port), nil
}

func validRPCHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == ""
	}
	name := strings.TrimSuffix(host, ".")
	if len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}

func credential(s string, limit int, colons bool) bool {
	if len(s) > limit {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e || s[i] == ':' && !colons {
			return false
		}
	}
	return true
}

func (c *Client) CloseIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *Client) start(parent context.Context) (context.Context, func(), error) {
	if c == nil || c.http == nil || c.admit == nil || parent == nil {
		return nil, nil, ErrConfig
	}
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	select {
	case c.admit <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-c.admit
			cancel()
			return nil, nil, err
		}
		return ctx, func() { <-c.admit; cancel() }, nil
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	}
}

type command string

const (
	chainInfo command = "getblockchaininfo"
	blockHash command = "getblockhash"
	fullBlock command = "getblock"
)

func (c *Client) read(ctx context.Context, method command, params []any) (json.RawMessage, error) {
	switch method {
	case chainInfo, blockHash, fullBlock:
	default:
		return nil, ErrConfig
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request, err := json.Marshal(struct {
		Version string  `json:"jsonrpc"`
		ID      int     `json:"id"`
		Method  command `json:"method"`
		Params  []any   `json:"params"`
	}{"2.0", 1, method, params})
	if err != nil {
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(request))
	if err != nil {
		return nil, ErrConfig
	}
	req.Header.Set("Content-Type", "application/json")
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The transport's header timeout can fire before the context timer.
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return nil, ErrInvalid
	}
	if resp.ContentLength > c.limit {
		return nil, ErrResponseLimit
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, c.limit+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if int64(len(b)) > c.limit {
		return nil, ErrResponseLimit
	}
	if err != nil || resp.ContentLength >= 0 && resp.ContentLength != int64(len(b)) {
		return nil, ErrUnavailable
	}
	if !singleJSON(ctx, b) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrInvalid
	}
	var env map[string]json.RawMessage
	if json.Unmarshal(b, &env) != nil || string(env["jsonrpc"]) != `"2.0"` || string(env["id"]) != "1" {
		return nil, ErrInvalid
	}
	for k := range env {
		switch k {
		case "jsonrpc", "id", "result", "error":
		default:
			return nil, ErrInvalid
		}
	}
	result := env["result"]
	failure := env["error"]
	if len(failure) != 0 && !bytes.Equal(failure, []byte("null")) {
		if failure[0] != '{' || len(result) != 0 && !bytes.Equal(result, []byte("null")) {
			return nil, ErrInvalid
		}
		return nil, ErrUnavailable // Do not leak provider messages, URL, or auth.
	}
	if len(result) == 0 || bytes.Equal(result, []byte("null")) {
		return nil, ErrInvalid
	}
	return result, nil
}

func (c *Client) hashAt(ctx context.Context, height uint64) (string, error) {
	if height > maxHeight {
		return "", ErrInvalid
	}
	raw, err := c.read(ctx, blockHash, []any{height})
	if err != nil {
		return "", err
	}
	var hash string
	if json.Unmarshal(raw, &hash) != nil || !validHash(hash) || height != 0 && hash == c.profile.genesis {
		return "", ErrInvalid
	}
	return hash, nil
}

func (c *Client) requireGenesis(ctx context.Context) error {
	hash, err := c.hashAt(ctx, 0)
	if err != nil {
		return err
	}
	if hash != c.profile.genesis {
		return ErrWrongChain
	}
	return nil
}

// HashAt reads the active-chain hash at height after verifying the genesis.
// The returned hash describes the node at the time it answered.
func (c *Client) HashAt(parent context.Context, height uint64) (string, error) {
	if height > maxHeight {
		return "", ErrInvalid
	}
	ctx, done, err := c.start(parent)
	if err != nil {
		return "", err
	}
	defer done()
	if err = c.requireGenesis(ctx); err != nil {
		return "", err
	}
	if height == 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return c.profile.genesis, nil
	}
	return c.hashAt(ctx, height)
}

// Position returns one observed Core snapshot, not a promise that the chain
// stayed at that tip after return. IBD/pruning are explicit facts for callers.
func (c *Client) Position(parent context.Context) (Position, error) {
	ctx, done, err := c.start(parent)
	if err != nil {
		return Position{}, err
	}
	defer done()
	if err = c.requireGenesis(ctx); err != nil {
		return Position{}, err
	}
	raw, err := c.read(ctx, chainInfo, []any{})
	if err != nil {
		return Position{}, err
	}
	p, err := parsePosition(raw, c.profile)
	if err != nil {
		return Position{}, err
	}
	check, err := c.hashAt(ctx, p.TipHeight)
	if err != nil {
		return Position{}, err
	}
	if check != p.TipHash {
		return Position{}, ErrChainChanged
	}
	if ctx.Err() != nil {
		return Position{}, ctx.Err()
	}
	return p, nil
}

// ReadBlock obtains a block at its currently active height, checks the active
// parent and re-checks its hash at that height after decoding. No successful
// call returns partial results. A subsequent reorg is still possible: the
// caller must enforce saved ancestry, progress CAS, and a confirmation policy.
func (c *Client) ReadBlock(parent context.Context, height uint64) (Block, error) {
	if height > maxHeight {
		return Block{}, ErrInvalid
	}
	ctx, done, err := c.start(parent)
	if err != nil {
		return Block{}, err
	}
	defer done()
	if err = c.requireGenesis(ctx); err != nil {
		return Block{}, err
	}
	expected := c.profile.genesis
	if height != 0 {
		expected, err = c.hashAt(ctx, height)
		if err != nil {
			return Block{}, err
		}
	}
	if c.rawBlocks {
		return c.readVerifiedBlock(ctx, height, expected)
	}
	raw, err := c.read(ctx, fullBlock, []any{expected, 2})
	if err != nil {
		return Block{}, err
	}
	b, err := parseBlock(ctx, raw, height, expected, c.profile)
	if err != nil {
		return Block{}, err
	}
	if height != 0 {
		parent, err := c.hashAt(ctx, height-1)
		if err != nil {
			return Block{}, err
		}
		if parent != b.ParentHash || height == 1 && parent != c.profile.genesis {
			return Block{}, ErrChainChanged
		}
	}
	current, err := c.hashAt(ctx, height)
	if err != nil {
		return Block{}, err
	}
	if current != b.Hash {
		return Block{}, ErrChainChanged
	}
	if ctx.Err() != nil {
		return Block{}, ctx.Err()
	}
	return b, nil
}

// Owner-configured Core RPC blocks must commit their actual outputs to the
// independently agreed header. The wire parser checks the transaction root.
func (c *Client) readVerifiedBlock(ctx context.Context, height uint64, hash string) (Block, error) {
	if height < mainBIP34 {
		return Block{}, ErrInvalid
	}
	parent, err := c.hashAt(ctx, height-1)
	if err != nil {
		return Block{}, err
	}
	raw, err := c.read(ctx, fullBlock, []any{hash, 0})
	if err != nil {
		return Block{}, err
	}
	var encoded string
	if json.Unmarshal(raw, &encoded) != nil || len(encoded) > 2*maxBlockWeight {
		return Block{}, ErrInvalid
	}
	payload, err := hex.DecodeString(encoded)
	if err != nil {
		return Block{}, ErrInvalid
	}
	block, err := decodePublicBlock(ctx, payload, height, hash, parent)
	if err != nil {
		return Block{}, err
	}
	current, err := c.hashAt(ctx, height)
	if err != nil {
		return Block{}, err
	}
	if current != hash {
		return Block{}, ErrChainChanged
	}
	return block, nil
}
