package staticgzip

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestAcceptEncodingNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fields      []string
		gzip, plain bool
	}{
		{"absent", nil, false, true},
		{"gzip positive", []string{"br", "GZiP ; Q=0.125"}, true, true},
		{"wildcard", []string{"*;q=0.2"}, true, true},
		{"explicit gzip zero", []string{"*;q=1", "gzip;q=0"}, false, true},
		{"explicit identity preferred", []string{"gzip;q=0.3, identity;q=0.4"}, false, true},
		{"identity forbidden", []string{"gzip, identity;q=0"}, true, false},
		{"no acceptable coding", []string{"br, *;q=0"}, false, false},
		{"identity overrides wildcard", []string{"*;q=0, identity"}, false, true},
		{"extra parameter", []string{"gzip;x=1"}, false, true},
		{"bad unrelated item", []string{"gzip", "br; q=2"}, false, true},
		{"overprecision", []string{"gzip;q=0.0001"}, false, true},
		{"ambiguous duplicate", []string{"gzip", "gzip;q=0"}, false, true},
		{"empty list items", []string{", gzip,  ,"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotGzip, gotPlain := negotiate(tc.fields)
			if gotGzip != tc.gzip || gotPlain != tc.plain {
				t.Fatalf("gzip=%t, identity=%t", gotGzip, gotPlain)
			}
		})
	}
}

func TestGzipRangeAndPreconditionBoundaries(t *testing.T) {
	data := bytes.Repeat([]byte("/* static */"), 512)
	compressed := Encode(data)
	for _, tc := range []struct {
		name, encoding, byteRange, ifMatch string
		status                             int
		gzip                               bool
	}{
		{"identity range invalid", "gzip", "bytes=99999-", "", 416, false},
		{"identity excluded", "gzip, identity;q=0", "bytes=0-7", "", 200, true},
		{"precondition failed", "gzip", "", `"different"`, 412, false},
		{"neither coding allowed", "gzip;q=0, identity;q=0", "", "", 406, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/asset.js", nil)
			req.Header.Set("Accept-Encoding", tc.encoding)
			req.Header.Set("Range", tc.byteRange)
			req.Header.Set("If-Match", tc.ifMatch)
			w := httptest.NewRecorder()
			Serve(w, req, "asset.js", data, compressed)
			if w.Code != tc.status || (w.Header().Get("Content-Encoding") == "gzip") != tc.gzip {
				t.Fatalf("status %d, headers %v", w.Code, w.Header())
			}
			if tc.gzip && !bytes.Equal(w.Body.Bytes(), compressed) {
				t.Fatal("expected the complete encoded representation")
			}
		})
	}
}

func TestIfRangeFallbackNeverFillsTheCompressedCache(t *testing.T) {
	data := bytes.Repeat([]byte("/* static */"), 512)
	compressed := Encode(data)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req := httptest.NewRequest(method, "/asset.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("Range", "bytes=0-7")
		req.Header.Set("If-Range", `"outdated"`)
		w := httptest.NewRecorder()
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		Serve(w, req, "asset.js", data, compressed)
		if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" ||
			w.Header().Get("Cache-Control") != "no-store" ||
			!slices.Contains(w.Header().Values("Vary"), "Range") {
			t.Fatalf("%s fallback: %d %v", method, w.Code, w.Header())
		}
		if method == http.MethodGet && !bytes.Equal(w.Body.Bytes(), data) ||
			method == http.MethodHead && w.Body.Len() != 0 {
			t.Fatalf("unexpected %s response body", method)
		}
	}
}
