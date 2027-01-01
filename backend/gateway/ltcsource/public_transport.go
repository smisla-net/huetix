package ltcsource

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend"
)

const (
	space       = "https://litecoinspace.org/api"
	ccNodes     = "https://ccnodes.net/explorer/v1/litecoin"
	cypher      = "https://api.blockcypher.com/v1/ltc/main"
	rpcNode     = "https://public-litecoin-mainnet.rpcnode.dev"
	headerLimit = 64 << 10
	rawLimit    = maxPublicLTCPayload
)

var (
	ErrPublicRateLimit = fmt.Errorf("%w: HTTP 429", ErrUnavailable)
	ErrPublicBusy      = fmt.Errorf("%w: HTTP 503", ErrUnavailable)
	ErrPublicPaused    = fmt.Errorf("%w: waiting to retry", ErrUnavailable)
)

// The public services never receive a project, payment, script or address.
// All request paths below are constructed from heights or validated hashes.
type publicTransport struct {
	client                                     *http.Client
	spaceNext, cypherNext, rpcNext             time.Time
	budget, paused                             time.Time
	spaceInterval, cypherInterval, rpcInterval time.Duration
	refill                                     time.Duration
}

func newPublicTransport() publicTransport {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return publicTransport{
		client: &http.Client{
			Transport: &http.Transport{
				DialContext:        dialer.DialContext,
				TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
				DisableCompression: true, TLSHandshakeTimeout: 5 * time.Second,
				ResponseHeaderTimeout: 8 * time.Second, MaxResponseHeaderBytes: 16 << 10,
				MaxConnsPerHost: 1, MaxIdleConnsPerHost: 1, IdleConnTimeout: 75 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       18 * time.Second,
		},
		spaceInterval: 350 * time.Millisecond, cypherInterval: time.Second,
		rpcInterval: 650 * time.Millisecond, refill: 40 * time.Second,
	}
}

func (p *publicTransport) pace(ctx context.Context, base string) error {
	if time.Now().Before(p.paused) {
		return ErrPublicPaused
	}
	next := p.spaceNext
	switch base {
	case rpcNode:
		next = p.rpcNext
	case cypher:
		next = p.cypherNext
		if p.budget.After(next) {
			next = p.budget
		}
	}
	if wait := time.Until(next); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	switch base {
	case rpcNode:
		p.rpcNext = now.Add(p.rpcInterval)
	case cypher:
		// A burst of three accommodates genesis, tip and one historical
		// window on restart. Refill at 90/hour, below the public 100/hour.
		floor := now.Add(-2 * p.refill)
		if p.budget.Before(floor) {
			p.budget = floor
		}
		p.budget = p.budget.Add(p.refill)
		p.cypherNext = now.Add(p.cypherInterval)
	default:
		p.spaceNext = now.Add(p.spaceInterval)
	}
	return nil
}

func (p *publicTransport) get(ctx context.Context, base, path string, limit int64) ([]byte, error) {
	if err := p.pace(ctx, base); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, ErrConfig
	}
	return p.do(req, limit)
}

func (p *publicTransport) postRPCNode(ctx context.Context, body []byte, limit int64) ([]byte, error) {
	if err := p.pace(ctx, rpcNode); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcNode, bytes.NewReader(body))
	if err != nil {
		return nil, ErrConfig
	}
	req.Header.Set("Content-Type", "application/json")
	return p.do(req, limit)
}

func (p *publicTransport) do(req *http.Request, limit int64) ([]byte, error) {
	ctx := req.Context()
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "Huetix/"+backend.Version+" (public block reader)")
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		kind := "transport"
		var dns *net.DNSError
		var ne net.Error
		var cert *tls.CertificateVerificationError
		switch {
		case errors.As(err, &dns):
			kind = "dns"
		case errors.As(err, &cert):
			kind = "certificate"
		case errors.As(err, &ne) && ne.Timeout():
			kind = "timeout"
		}
		return nil, fmt.Errorf("%w: %s %s", ErrUnavailable, req.URL.Hostname(), kind)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			now := time.Now()
			retry := resp.Header.Get("Retry-After")
			p.paused = now.Add(time.Minute)
			if n, e := strconv.ParseUint(retry, 10, 32); e == nil && n > 60 {
				p.paused = now.Add(time.Duration(n) * time.Second)
			} else if until, e := http.ParseTime(retry); e == nil && until.After(p.paused) {
				p.paused = until
			} else if resp.StatusCode == http.StatusTooManyRequests && retry == "" {
				p.paused = now.Add(5 * time.Minute)
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				return nil, ErrPublicRateLimit
			}
			return nil, ErrPublicBusy
		}
		return nil, fmt.Errorf("%w: %s HTTP %d", ErrUnavailable, req.URL.Hostname(), resp.StatusCode)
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
