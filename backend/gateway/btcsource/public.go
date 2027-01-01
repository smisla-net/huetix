package btcsource

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	blockstreamAPI = "https://blockstream.info/api"
	mempoolAPI     = "https://mempool.space/api"
	publicTimeout  = 20 * time.Second
	publicInterval = 250 * time.Millisecond
	maxBlockWeight = 4_000_000
	mainBIP34      = 227_931
)

// The public reader exposes only fixed HTTP classifications. Callers that
// handle ErrUnavailable still handle both failures.
var (
	ErrPublicRateLimit = fmt.Errorf("%w: HTTP 429", ErrUnavailable)
	ErrPublicBusy      = fmt.Errorf("%w: HTTP 503", ErrUnavailable)
	// Both request attempts disconnected before any HTTP response.
	ErrPublicDisconnected    = fmt.Errorf("%w: connection interrupted", ErrUnavailable)
	ErrPublicRawDisconnected = fmt.Errorf("%w while downloading a block", ErrPublicDisconnected)
)

// PublicBitcoin reads Bitcoin mainnet through two fixed Esplora providers.
// The providers receive only heights and public block hashes. This source
// trusts both providers to report the active chain and stops on disagreement.
type PublicBitcoin struct {
	http      *http.Client
	providers [2]esplora
	serial    chan struct{}
	interval  time.Duration
}

type esplora struct {
	url       string
	nextQuery time.Time
}

func NewPublicBitcoin() *PublicBitcoin {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &PublicBitcoin{
		http: &http.Client{
			Transport: &http.Transport{
				DialContext:            dialer.DialContext,
				TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
				TLSHandshakeTimeout:    5 * time.Second,
				ResponseHeaderTimeout:  7 * time.Second,
				MaxResponseHeaderBytes: 16 << 10,
				MaxConnsPerHost:        1,
				MaxIdleConnsPerHost:    1,
				IdleConnTimeout:        90 * time.Second,
				DisableCompression:     true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		providers: [2]esplora{{url: blockstreamAPI}, {url: mempoolAPI}},
		serial:    make(chan struct{}, 1),
		interval:  publicInterval,
	}
}

func (s *PublicBitcoin) CloseIdleConnections() {
	if s != nil && s.http != nil {
		s.http.CloseIdleConnections()
	}
}

func (s *PublicBitcoin) Position(parent context.Context) (Position, error) {
	ctx, done, err := s.start(parent)
	if err != nil {
		return Position{}, err
	}
	defer done()
	if err := s.verifyGenesis(ctx); err != nil {
		return Position{}, err
	}
	raw, err := s.agree(ctx, "/blocks/tip/height", 32, validTipHeight)
	if err != nil {
		return Position{}, err
	}
	height, _ := strconv.ParseUint(raw, 10, 31)
	hash, err := s.agreeHash(ctx, height)
	if err != nil {
		return Position{}, err
	}
	return Position{Network: NetworkBitcoin, TipHeight: height, HeaderHeight: height, TipHash: hash}, nil
}

func (s *PublicBitcoin) HashAt(parent context.Context, height uint64) (string, error) {
	if height > maxHeight {
		return "", ErrInvalid
	}
	ctx, done, err := s.start(parent)
	if err != nil {
		return "", err
	}
	defer done()
	if err := s.verifyGenesis(ctx); err != nil {
		return "", err
	}
	if height == 0 {
		return BitcoinGenesis, nil
	}
	return s.agreeHash(ctx, height)
}

func (s *PublicBitcoin) ReadBlock(parent context.Context, height uint64) (Block, error) {
	if height < mainBIP34 || height > maxHeight {
		return Block{}, ErrInvalid
	}
	ctx, done, err := s.start(parent)
	if err != nil {
		return Block{}, err
	}
	defer done()
	if err := s.verifyGenesis(ctx); err != nil {
		return Block{}, err
	}
	hash, err := s.agreeHash(ctx, height)
	if err != nil {
		return Block{}, err
	}
	previous, err := s.agreeHash(ctx, height-1)
	if err != nil {
		return Block{}, err
	}
	raw, err := s.get(ctx, 0, "/block/"+hash+"/raw", maxBlockWeight)
	if err != nil {
		if errors.Is(err, ErrPublicDisconnected) {
			return Block{}, ErrPublicRawDisconnected
		}
		return Block{}, err
	}
	block, err := decodePublicBlock(ctx, raw, height, hash, previous)
	if err != nil {
		return Block{}, err
	}
	check, err := s.agreeHash(ctx, height)
	if err != nil {
		return Block{}, err
	}
	if check != hash {
		return Block{}, ErrChainChanged
	}
	return block, nil
}

func (s *PublicBitcoin) start(parent context.Context) (context.Context, func(), error) {
	if s == nil || s.http == nil || s.serial == nil || parent == nil {
		return nil, nil, ErrConfig
	}
	ctx, cancel := context.WithTimeout(parent, publicTimeout)
	select {
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	case s.serial <- struct{}{}:
		return ctx, func() { <-s.serial; cancel() }, nil
	}
}

func (s *PublicBitcoin) verifyGenesis(ctx context.Context) error {
	genesis, err := s.agreeHash(ctx, 0)
	// Different valid genesis hashes imply at least one wrong network.
	if errors.Is(err, ErrChainChanged) {
		return ErrWrongChain
	}
	if err != nil {
		return err
	}
	if genesis != BitcoinGenesis {
		return ErrWrongChain
	}
	return nil
}

func (s *PublicBitcoin) agreeHash(ctx context.Context, height uint64) (string, error) {
	return s.agree(ctx, "/block-height/"+strconv.FormatUint(height, 10), 66, func(hash string) bool {
		return validHash(hash) && (height == 0 || hash != BitcoinGenesis)
	})
}

func validTipHeight(raw string) bool {
	h, err := strconv.ParseUint(raw, 10, 31)
	return err == nil && h >= mainBIP34 && strconv.FormatUint(h, 10) == raw
}

func (s *PublicBitcoin) agree(ctx context.Context, path string, cap int64, validate func(string) bool) (string, error) {
	var first string
	for n := range s.providers {
		raw, err := s.get(ctx, n, path, cap)
		if err != nil {
			return "", err
		}
		value := string(raw)
		if strings.HasSuffix(value, "\r\n") {
			value = strings.TrimSuffix(value, "\r\n")
		} else {
			value = strings.TrimSuffix(value, "\n")
		}
		if !validate(value) {
			return "", ErrInvalid
		}
		if n == 0 {
			first = value
		} else if value != first {
			return "", ErrChainChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return first, nil
}

func (s *PublicBitcoin) request(ctx context.Context, p *esplora, path string) (*http.Response, bool, error) {
	if delay := time.Until(p.nextQuery); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	p.nextQuery = time.Now().Add(s.interval)
	// An incomplete status line or headers can yield a transport error
	// without a Response. The transport calls this from its read loop.
	var responseStarted atomic.Bool
	trace := &httptrace.ClientTrace{GotFirstResponseByte: func() {
		responseStarted.Store(true)
	}}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, p.url+path, nil)
	if err != nil {
		return nil, false, ErrConfig
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := s.http.Do(req)
	return resp, responseStarted.Load(), err
}

func (s *PublicBitcoin) get(ctx context.Context, provider int, path string, limit int64) ([]byte, error) {
	p := &s.providers[provider]
	resp, started, err := s.request(ctx, p, path)
	disconnected := resp == nil && !started && connectionInterrupted(err)
	// Retry a dropped connection once, within the original deadline and
	// provider pacing. Never retry an HTTP verdict or partial evidence.
	if err != nil && resp == nil && !started && ctx.Err() == nil && transientConnection(err) {
		resp, started, err = s.request(ctx, p, path)
		disconnected = disconnected && resp == nil && !started && connectionInterrupted(err)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrConfig) {
			return nil, ErrConfig
		}
		if disconnected {
			return nil, ErrPublicDisconnected
		}
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		delay := 5 * time.Second
		if seconds, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 31); err == nil && seconds > 0 {
			delay = min(time.Duration(seconds)*time.Second, 2*time.Minute)
		}
		p.nextQuery = time.Now().Add(delay)
		return nil, ErrPublicRateLimit
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, ErrPublicBusy
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return nil, ErrInvalid
	}
	if resp.ContentLength > limit {
		return nil, ErrResponseLimit
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if int64(len(b)) > limit {
		return nil, ErrResponseLimit
	}
	if err != nil || resp.ContentLength >= 0 && resp.ContentLength != int64(len(b)) {
		return nil, ErrUnavailable
	}
	return b, nil
}

func transientConnection(err error) bool {
	var network net.Error
	return connectionInterrupted(err) || errors.As(err, &network) && network.Timeout()
}

func connectionInterrupted(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}
