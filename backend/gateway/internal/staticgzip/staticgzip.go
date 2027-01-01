// Package staticgzip serves precompressed, immutable JavaScript and CSS assets.
package staticgzip

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Encode keeps a gzip representation only when it is smaller than identity.
func Encode(data []byte) []byte {
	if len(data) <= 20 {
		return nil
	}
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	// bytes.Buffer cannot return an error from Write, including on Close.
	_, _ = writer.Write(data)
	_ = writer.Close()
	if buf.Len() >= len(data) {
		return nil
	}
	return buf.Bytes()
}

// Serve keeps byte ranges on the original bytes. If the client forbids
// identity, it can still receive a full gzip response to a range request.
func Serve(w http.ResponseWriter, r *http.Request, name string, data, compressed []byte) {
	if len(compressed) != 0 {
		w.Header().Add("Vary", "Accept-Encoding")
		// Ranges normally select identity, even with Accept-Encoding: gzip.
		// A stale If-Range can turn such a request into a full 200 response.
		w.Header().Add("Vary", "Range")
		if r.Header.Get("Range") != "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		gzipOK, identityOK := negotiate(r.Header.Values("Accept-Encoding"))
		switch {
		case gzipOK && (r.Header.Get("Range") == "" || !identityOK):
			if r.Header.Get("Range") != "" {
				r = r.Clone(r.Context())
				r.Header.Del("Range")
			}
			http.ServeContent(gzipResponse{w}, r, name, time.Time{}, bytes.NewReader(compressed))
			return
		case !identityOK:
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

// Set Content-Encoding after ServeContent computes the length of the encoded
// file and only on success, where the advertised length matches the body.
type gzipResponse struct{ http.ResponseWriter }

func (w gzipResponse) WriteHeader(status int) {
	if status == http.StatusOK {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Accept-Ranges")
	}
	w.ResponseWriter.WriteHeader(status)
}

var coding = regexp.MustCompile("^([!#$%&'*+.^_`|~0-9A-Za-z-]+)(?:[ \t]*;[ \t]*[qQ]=(0(?:\\.[0-9]{0,3})?|1(?:\\.0{0,3})?))?$")

// Absent weights default to one. Absent identity is a fallback unless the
// client excludes it via "*;q=0". Invalid or ambiguous lists use identity.
func negotiate(fields []string) (gzipOK, identityOK bool) {
	gzipQ, identityQ, wildcardQ := -1.0, -1.0, -1.0
	for _, field := range fields {
		for item := range strings.SplitSeq(field, ",") {
			item = strings.Trim(item, " \t")
			if item == "" {
				continue
			}
			parts := coding.FindStringSubmatch(item)
			if parts == nil {
				return false, true
			}
			var q *float64
			switch strings.ToLower(parts[1]) {
			case "gzip":
				q = &gzipQ
			case "identity":
				q = &identityQ
			case "*":
				q = &wildcardQ
			default:
				continue
			}
			if *q >= 0 {
				return false, true
			}
			*q = 1
			if parts[2] != "" {
				*q, _ = strconv.ParseFloat(parts[2], 64)
			}
		}
	}
	if gzipQ < 0 {
		gzipQ = wildcardQ
	}
	if identityQ < 0 && wildcardQ == 0 {
		identityQ = 0
	}
	return gzipQ > 0 && gzipQ >= identityQ, identityQ != 0
}
