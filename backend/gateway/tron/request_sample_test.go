package tron

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type sampleFixture struct {
	now     time.Time
	flush   func()
	results []requestSummary
}

func (f *sampleFixture) install(t *testing.T, c *Client) {
	t.Helper()
	c.installRequestSample(func() time.Time { return f.now }, func(d time.Duration, fn, _ func()) {
		if d != 15*time.Minute || f.flush != nil {
			t.Fatal("extra or wrong sample timer")
		}
		f.flush = fn
	}, func(s requestSummary) { f.results = append(f.results, s) })
}

func TestActualRequestSample(t *testing.T) {
	c, err := NewClient("private-key-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if c.sample != nil {
		t.Fatal("sampling default not OFF")
	}
	f := sampleFixture{now: time.Now()}
	start := f.now
	statuses := []int{200, 200, 0, 429}
	wire := 0
	c.pacer = newRequestPacer(0)
	c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
		if wire >= len(statuses) {
			t.Fatal("unexpected call")
		}
		status := statuses[wire]
		wire++
		f.now = f.now.Add(3 * time.Millisecond)
		if status == 0 {
			return nil, errors.New("private transport detail")
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"success":true,"data":[],"meta":{"at":1,"page_size":0}}`))}, nil
	})
	f.install(t, c)
	f.install(t, c)
	ctx := context.Background()
	c.headers = map[string]cachedHeader{"7": {until: c.now().Add(time.Minute), header: Header{Number: 7}}}
	if h, e := c.historical(ctx, 7); e != nil || h.Number != 7 || wire != 0 {
		t.Fatal("cached header charged", h, e, wire)
	}
	if _, e := c.request(ctx, "/walletsolidity/getblock", nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, n, e := c.PreviewMeasured(ctx, USDT, receiveHex, ms-10000, ms); e != nil || n != 1 {
		t.Fatalf("active preview starts=%d, %v", n, e)
	}
	// An actual additional application attempt is charged again. Unknown route text
	// and remote error details must not be retained or written into a report.
	for range 2 {
		if _, e := c.request(ctx, "/unlisted/private-route", url.Values{"secret": {"private-query-value"}}, nil); e == nil {
			t.Fatal("remote error swallowed")
		}
	}
	if _, n, e := c.PreviewMeasured(ctx, USDT, receiveHex, ms-10000, ms); e == nil || n != 0 {
		t.Fatalf("pacer refusal reached wire n=%d %v", n, e)
	}
	if len(f.results) != 0 {
		t.Fatal("emitted per request")
	}
	f.now = start.Add(requestSampleDuration + time.Second)
	f.flush()
	f.flush()
	if wire != 4 || len(f.results) != 1 {
		t.Fatalf("wire=%d, emits=%d", wire, len(f.results))
	}
	s := f.results[0]
	if s.WindowMS != 900000 || s.ReportedAfterMS != 901000 || s.Started != 4 || s.Completed != 4 || s.InFlight != 0 || s.Rate429 != 1 || len(s.Rows) != 3 {
		t.Fatalf("%+v", s)
	}
	for _, r := range s.Rows {
		switch r.Lane + "/" + r.Class {
		case "financial/other":
			if r.Started != 2 || r.Completed != 2 || r.TransportError != 1 || r.Rate429 != 1 || r.RoundTripUS != 6000 {
				t.Fatal(r)
			}
		case "financial/solid_block", "preview/trc20_history":
			if r.Started != 1 || r.OK2xx != 1 || r.RoundTripUS != 3000 {
				t.Fatal(r)
			}
		default:
			t.Fatal(r)
		}
	}
	b, _ := json.Marshal(s)
	for _, secret := range []string{"private", receiveHex, USDTContract, "/wallet", "/v1/", "fingerprint"} {
		if strings.Contains(string(b), secret) {
			t.Fatal("private field in report")
		}
	}
}

func TestRequestSampleCutoffAndNoTraffic(t *testing.T) {
	c, _ := NewClient("")
	f := sampleFixture{now: time.Now()}
	start := f.now
	f.install(t, c)
	r, _ := http.NewRequest("GET", "https://example.invalid/unknown", nil)
	wire := 0
	c.http.Transport = pacingRoundTrip(func(_ *http.Request) (*http.Response, error) {
		wire++
		f.now = start.Add(requestSampleDuration)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}, nil
	})
	f.now = start.Add(requestSampleDuration - time.Millisecond)
	for i := 0; i < 2; i++ {
		res, e := c.doRequest(c.http, r, false)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
	}
	// The timer runs late. Completion exactly on the right edge and all later
	// starts stay outside [start,cutoff); a real in-flight is never reported as 2xx.
	f.now = f.now.Add(time.Second)
	f.flush()
	s := f.results[0]
	if wire != 2 || s.Started != 1 || s.Completed != 0 || s.InFlight != 1 || s.Rows[0].InFlight != 1 || s.Rows[0].OK2xx != 0 {
		t.Fatalf("%d %+v", wire, s)
	}
	c2, _ := NewClient("")
	g := sampleFixture{now: start}
	g.install(t, c2)
	g.now = start.Add(requestSampleDuration)
	g.flush()
	if len(g.results) != 1 || g.results[0].Started != 0 || len(g.results[0].Rows) != 0 {
		t.Fatal(g.results)
	}
}

func TestRequestSampleEndpointLabels(t *testing.T) {
	cases := map[string]string{"/v1/accounts/opaque/transactions": "trx_history", "/v1/accounts/opaque/transactions/trc20": "trc20_history", "/walletsolidity/getblock": "solid_block", "/walletsolidity/gettransactionbyid": "solid_tx", "/walletsolidity/gettransactioninfobyid": "solid_receipt", "/wallet/getblock": "full_block", "/wallet/gettransactioninfobyid": "full_receipt", "/v1/accounts//transactions": "other", "/v1/accounts/id/extra/transactions": "other", "/any/private/string": "other"}
	for p, w := range cases {
		if got := requestClassNames[requestClass(p)]; got != w {
			t.Fatalf("label %s != %s", got, w)
		}
	}
}

func TestSampleCanReportWhileRPCIsStillRunning(t *testing.T) {
	c, _ := NewClient("")
	f := sampleFixture{now: time.Now()}
	start := f.now
	f.install(t, c)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-release
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	go func() { _, e := c.request(context.Background(), "/walletsolidity/getblock", nil, nil); done <- e }()
	<-entered
	f.now = start.Add(requestSampleDuration)
	f.flush()
	if len(f.results) != 1 || f.results[0].Started != 1 || f.results[0].Completed != 0 || f.results[0].InFlight != 1 {
		close(release)
		<-done
		t.Fatal(f.results)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.results[0].Rows[0].OK2xx != 0 || f.results[0].Rows[0].RoundTripUS != 0 {
		t.Fatal("late completion altered frozen result")
	}
}

func TestRequestSampleBlockedSinkDoesNotJoinShutdownOrStopFinancialHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := NewClient("")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		busy, release := make(chan struct{}), make(chan struct{})
		c.installRequestSample(time.Now, sampleSchedule(ctx), func(requestSummary) {
			close(busy)
			<-release
		})
		defer close(release)
		time.Sleep(requestSampleDuration)
		<-busy
		cancel() // cannot wait for the sink
		if c.sample.active.Load() != nil {
			t.Fatal("financial sampling still active while writing the result")
		}
		c.http.Transport = pacingRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		if _, err := c.request(context.Background(), "/walletsolidity/getblock", nil, nil); err != nil {
			t.Fatal(err)
		}
	})
}
