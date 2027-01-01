//go:build linux

package main

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

func TestChannelOnePublicRequest(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.RawQuery != "" || r.ContentLength > 0 || r.UserAgent() != "Huetix-Release" {
			t.Error("unexpected request")
		}
		for k := range r.Header {
			switch k {
			case "User-Agent", "Cache-Control", "Connection", "Accept":
			default:
				t.Error("unexpected header")
			}
		}
		switch r.URL.Path {
		case "/signed/stable.json":
			io.WriteString(w, "ok")
		case "/redirect/stable.json":
			http.Redirect(w, r, "/signed/stable.json", 302)
		case "/large/stable.json":
			io.WriteString(w, strings.Repeat("x", localread.MaxBundleBytes+1))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer s.Close()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	cfg := &tls.Config{RootCAs: roots}
	if string(fetch(t.Context(), s.URL+"/signed/stable.json", cfg)) != "ok" {
		t.Fatal("HTTPS read")
	}
	for _, p := range []string{"large", "redirect", "unavailable"} {
		if fetch(t.Context(), s.URL+"/"+p+"/stable.json", cfg) != nil {
			t.Fatal("accepted unexpected response")
		}
	}
	for _, address := range []string{"http://updates.example/stable.json", "https://user@updates.example/stable.json", s.URL + "/stable.json?q=x", s.URL + "/stable.json#id", s.URL + "/other.json"} {
		if endpoint(address) {
			t.Fatal("accepted endpoint")
		}
	}
	if requests.Load() != 4 {
		t.Fatal("unexpected extra request")
	}
}
