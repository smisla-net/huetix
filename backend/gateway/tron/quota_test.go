package tron

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestTronGridRateLimitWire(t *testing.T) {
	const observedShape = `{"Error":"Daily CU exceeded (3000000)"}`
	now := time.Date(2026, 12, 27, 2, 55, 0, 0, time.FixedZone("fixture", 3*60*60))
	for _, tc := range []struct {
		name, origin, body, retry string
		status                    int
		want                      time.Duration
	}{
		{"daily UTC reset", tronGridOrigin, observedShape, "", 429, 5 * time.Minute},
		{"bare provider wording", tronGridOrigin, `{"Error":"Exceeded daily (3000000)"}`, "", 429, 5 * time.Minute},
		{"explicit daily quota", tronGridOrigin, `{"Error":"The request count exceeds the daily limit (3000000)"}`, "", 429, 5 * time.Minute},
		{"credit cap substring", tronGridOrigin, `{"Error":"Daily CU exceeded (13000000)"}`, "", 429, 5 * time.Second},
		{"fractional credit cap", tronGridOrigin, `{"Error":"Daily CU exceeded 3000000.1"}`, "", 429, 5 * time.Second},
		{"sparse wording with another field", tronGridOrigin, `{"Error":"Daily CU exceeded (3000000)","other":1}`, "", 429, 5 * time.Second},
		{"sparse wording negated", tronGridOrigin, `{"Error":"Daily CU has not yet exceeded (3000000)"}`, "", 429, 5 * time.Second},
		{"sparse wording separate clause", tronGridOrigin, `{"Error":"Daily CU (3000000). Size exceeded."}`, "", 429, 5 * time.Second},
		{"sparse wording per-second marker", tronGridOrigin, `{"Error":"Daily CU exceeded (3000000) at 5/s"}`, "", 429, 5 * time.Second},
		{"lowercase envelope", tronGridOrigin, `{"error":"Daily credits exhausted"}`, "45", 429, 5 * time.Minute},
		{"stronger retry-after seconds", tronGridOrigin, observedShape, "600", 429, 10 * time.Minute},
		{"stronger retry-after date", tronGridOrigin, observedShape, now.Add(10 * time.Minute).UTC().Format(http.TimeFormat), 429, 10 * time.Minute},
		{"maximum retry-after", tronGridOrigin, observedShape, "6000000000", 429, 24 * time.Hour},
		{"ordinary rate deny", tronGridOrigin, `{"Error":"Request rate exceeded, limit 15 per second"}`, "45", 429, 45 * time.Second},
		{"short period with daily reference", tronGridOrigin, `{"Error":"Per-second limit exceeded. Your daily limit is 3000000."}`, "", 429, 5 * time.Second},
		{"unrelated clause", tronGridOrigin, `{"Error":"Daily quota: 3000000. Authentication token lifetime exceeded."}`, "", 429, 5 * time.Second},
		{"quota available", tronGridOrigin, `{"Error":"Daily quota not exceeded"}`, "", 429, 5 * time.Second},
		{"unrelated", tronGridOrigin, `{"Error":"Daily backup size exceeded"}`, "", 429, 5 * time.Second},
		{"nested plain string", tronGridOrigin, `{"error":{"text":"Daily quota exhausted"}}`, "", 429, 5 * time.Second},
		{"duplicate", tronGridOrigin, `{"error":"Daily quota exhausted","error":"slow down"}`, "", 429, 5 * time.Second},
		{"ambiguous casing", tronGridOrigin, `{"error":"Daily quota exhausted","Error":"slow down"}`, "", 429, 5 * time.Second},
		{"trailing garbage", tronGridOrigin, observedShape + "{", "", 429, 5 * time.Second},
		{"too large", tronGridOrigin, observedShape + strings.Repeat(" ", maxQuotaErrorBody), "", 429, 5 * time.Second},
		{"untrusted origin", "https://fixture.invalid", observedShape, "", 429, 5 * time.Second},
		{"forbidden", tronGridOrigin, observedShape, "", 403, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewWorkspaceClient("fixture-key")
			if err != nil {
				t.Fatal(err)
			}
			c.origin = tc.origin
			c.now = func() time.Time { return now }
			c.pacer = newRequestPacer(0)
			starts := 0
			c.http.Transport = pacingRoundTrip(func(*http.Request) (*http.Response, error) {
				starts++
				return &http.Response{
					StatusCode: tc.status, Header: http.Header{"Retry-After": {tc.retry}},
					Body: io.NopCloser(strings.NewReader(tc.body)), ContentLength: -1,
				}, nil
			})
			_, err = c.Head(t.Context())
			var denied *HTTPError
			if !errors.As(err, &denied) || denied.Status != tc.status || denied.RetryDelay() != tc.want {
				t.Fatalf("unexpected denial %#v, %v, expected %v", denied, err, tc.want)
			}
			_, err = c.Head(t.Context())
			if !errors.As(err, &denied) || starts != 1 {
				t.Fatalf("typed local pacing did not stop a second request: starts=%d, error=%v", starts, err)
			}
		})
	}
}

func TestTronGridOrdinary429WithBlockedBody(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "45")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"Error":"`))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	destination, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewWorkspaceClient("fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
		clone := r.Clone(r.Context())
		clone.URL.Scheme, clone.URL.Host = destination.Scheme, destination.Host
		return srv.Client().Transport.RoundTrip(clone)
	})
	start := time.Now()
	_, err = c.Head(t.Context())
	var denied *HTTPError
	if !errors.As(err, &denied) || denied.Status != 429 || denied.RetryDelay() != 45*time.Second {
		t.Fatalf("blocked body obscured header backoff: %#v, %v", denied, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("429 waited for its blocked body: %v", elapsed)
	}
}
