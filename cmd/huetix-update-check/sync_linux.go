//go:build linux

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

// Endpoint is a public, operator-selected static file, never request input.
// One bounded GET to that exact origin. No redirects, cookies, proxy,
// instance identity, installed version, credentials or buyer data.
func endpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 2048 && u.Scheme == "https" && u.Hostname() != "" &&
		u.User == nil && u.Opaque == "" && u.RawPath == "" && !strings.ContainsAny(raw, "?#\\") &&
		strings.HasSuffix(u.Path, "/stable.json") && u.String() == raw
}

func fetch(ctx context.Context, address string, trust *tls.Config) []byte {
	if !endpoint(address) {
		return nil
	}
	t := &http.Transport{TLSClientConfig: trust, DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10}
	defer t.CloseIdleConnections()
	c := http.Client{Transport: t, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", "Huetix-Release")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	res, err := c.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > localread.MaxBundleBytes || res.Header.Get("Content-Encoding") != "" {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, localread.MaxBundleBytes+1))
	if err != nil || len(raw) > localread.MaxBundleBytes {
		return nil
	}
	return raw
}

func usable(state releaseinfo.State) bool {
	return state == releaseinfo.Current || state == releaseinfo.Available || state == releaseinfo.Incompatible
}

func syncChannel(args []string) int {
	if !endpoint(args[5]) {
		return 2
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		ctx, cancel := context.WithTimeout(parent, 20*time.Second)
		data := fetch(ctx, args[5], nil)
		result := localread.AcceptBundle(ctx, args[2], args[3], args[4], data)
		cancel()
		// In watch mode emit only a finite state, never the URL or provider body.
		if json.NewEncoder(os.Stdout).Encode(struct {
			State releaseinfo.State `json:"state"`
		}{result.State}) != nil {
			return 1
		}
		if args[1] == "sync" {
			if usable(result.State) {
				return 0
			}
			return 1
		}
		interval := 24 * time.Hour
		if !usable(result.State) {
			interval = time.Hour
		}
		select {
		case <-parent.Done():
			return 0
		case <-time.After(interval):
		}
	}
}
