package tonsource

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const (
	authTestQuickNode = "https://test-only.ton.quiknode.pro/api/v3"
	authTestKey       = "synthetic-fixture-token"
)

type authTestTransport func(*http.Request) (*http.Response, error)

func (f authTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTONClientAuthIsExclusiveAndOriginBound(t *testing.T) {
	cases := []struct {
		name                 string
		cfg                  Config
		host, apiKey, xToken string
	}{
		{"legacy default origin", Config{APIKey: authTestKey}, "toncenter.com", authTestKey, ""},
		{"legacy explicit origin", Config{Endpoint: "https://source.example.test/api/v3", APIKey: authTestKey}, "source.example.test", authTestKey, ""},
		{"QuickNode opt-in", Config{Endpoint: authTestQuickNode, QuickNodeXToken: authTestKey}, "test-only.ton.quiknode.pro", "", authTestKey},
		{"no implicit token for QuickNode", Config{Endpoint: authTestQuickNode}, "test-only.ton.quiknode.pro", "", ""},
		{"loopback is only keyless", Config{Endpoint: "http://127.0.0.1:8123/api/v3"}, "127.0.0.1:8123", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			tr, ok := c.http.Transport.(*http.Transport)
			if !ok || tr.Proxy != nil || tr.TLSClientConfig != nil {
				t.Fatal("production transport must not proxy requests or alter default TLS verification")
			}
			routes := []struct{ method, path string }{
				{http.MethodGet, "/api/v3/transactions"},
				{http.MethodGet, "/api/v2/getAddressInformation"},
				{http.MethodPost, "/api/v2/runGetMethod"},
			}
			for _, r := range routes {
				c.http.Transport = authTestTransport(func(req *http.Request) (*http.Response, error) {
					if req.Method != r.method || req.URL.Path != r.path || req.URL.Host != tc.host ||
						strings.Contains(req.URL.String(), authTestKey) || req.URL.User != nil {
						t.Fatal("wrong credential-free request target")
					}
					if req.Header.Get("X-Api-Key") != tc.apiKey || req.Header.Get("X-Token") != tc.xToken ||
						req.Header.Get("Authorization") != "" || (tc.xToken != "" && req.URL.Scheme != "https") {
						t.Fatal("wrong exclusive credential header")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})
				if err := c.requestPath(context.Background(), r.method, r.path, url.Values{"probe": {"1"}}, nil, &struct{}{}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTONQuickNodeAuthRejectsUntrustedOrAmbiguousInput(t *testing.T) {
	const host = "https://test-only.ton.quiknode.pro"
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"both credentials", Config{Endpoint: authTestQuickNode, APIKey: "legacy", QuickNodeXToken: authTestKey}},
		{"no default host", Config{QuickNodeXToken: authTestKey}},
		{"no HTTP even loopback", Config{Endpoint: "http://127.0.0.1:8123/api/v3", QuickNodeXToken: authTestKey}},
		{"no HTTP legacy credential either", Config{Endpoint: "http://127.0.0.1:8123/api/v3", APIKey: authTestKey}},
		{"provider apex is not endpoint", Config{Endpoint: "https://quiknode.pro/api/v3", QuickNodeXToken: authTestKey}},
		{"lookalike", Config{Endpoint: "https://test-only-quiknode.pro/api/v3", QuickNodeXToken: authTestKey}},
		{"suffix confusion", Config{Endpoint: "https://test-only.ton.quiknode.pro.example.test/api/v3", QuickNodeXToken: authTestKey}},
		{"other operator", Config{Endpoint: "https://toncenter.com/api/v3", QuickNodeXToken: authTestKey}},
		{"different service port", Config{Endpoint: host + ":444/api/v3", QuickNodeXToken: authTestKey}},
		{"token in prefix", Config{Endpoint: host + "/opaque/path/api/v3", QuickNodeXToken: authTestKey}},
		{"token in query", Config{Endpoint: host + "/api/v3?token=opaque", QuickNodeXToken: authTestKey}},
		{"token in fragment", Config{Endpoint: host + "/api/v3#opaque", QuickNodeXToken: authTestKey}},
		{"token in userinfo", Config{Endpoint: "https://user:opaque@test-only.ton.quiknode.pro/api/v3", QuickNodeXToken: authTestKey}},
		{"encoded path", Config{Endpoint: host + "/api/%76%33", QuickNodeXToken: authTestKey}},
		{"control in token", Config{Endpoint: authTestQuickNode, QuickNodeXToken: "fixture\r\nX-Example: injected"}},
		{"bad token whitespace", Config{Endpoint: authTestQuickNode, QuickNodeXToken: " fixture"}},
		{"bad token nonascii", Config{Endpoint: authTestQuickNode, QuickNodeXToken: "fixtureé"}},
		{"oversized token", Config{Endpoint: authTestQuickNode, QuickNodeXToken: strings.Repeat("x", 2049)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(tc.cfg)
			if c != nil || !errors.Is(err, ErrConfig) {
				t.Fatal("unsafe configuration did not fail closed")
			}
		})
	}
	c, err := NewClient(Config{Endpoint: "https://Test-Only.TON.QUIKNODE.PRO:443/api/v3/", QuickNodeXToken: authTestKey})
	if err != nil {
		t.Fatal("standard HTTPS origin rejected", err)
	}
	c.Close()
}

func TestTONAuthNeverFollowsRedirect(t *testing.T) {
	const sameHost = "https://test-only.ton.quiknode.pro"
	targets := []struct{ name, location string }{
		{"same-origin", sameHost + "/other"},
		{"same-vendor-different-origin", "https://other.ton.quiknode.pro/api/v3"},
		{"other-vendor-origin", "https://receiver.example.test"},
		{"downgrade", "http://test-only.ton.quiknode.pro/api/v3"},
	}
	for _, mode := range []string{"api_key", "quicknode_x_token"} {
		t.Run(mode, func(t *testing.T) {
			for _, target := range targets {
				t.Run(target.name, func(t *testing.T) {
					cfg := Config{Endpoint: authTestQuickNode, QuickNodeXToken: authTestKey}
					if mode == "api_key" {
						cfg.APIKey, cfg.QuickNodeXToken = authTestKey, ""
					}
					c, err := NewClient(cfg)
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					calls := 0
					c.http.Transport = authTestTransport(func(req *http.Request) (*http.Response, error) {
						calls++
						if calls != 1 || req.URL.Scheme+"://"+req.URL.Host != sameHost {
							t.Fatal("request reached a redirect destination")
						}
						return &http.Response{StatusCode: http.StatusTemporaryRedirect,
							Header: http.Header{"Location": {target.location}},
							Body:   io.NopCloser(strings.NewReader(authTestKey))}, nil
					})
					_, err = c.Boundary(context.Background())
					var status *HTTPError
					if calls != 1 || !errors.As(err, &status) || status.Status != http.StatusTemporaryRedirect ||
						strings.Contains(err.Error(), authTestKey) || strings.Contains(err.Error(), target.location) {
						t.Fatal("redirect not refused with a sanitized error")
					}
				})
			}
		})
	}
}
