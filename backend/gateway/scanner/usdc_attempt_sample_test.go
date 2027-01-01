package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type usdcSampleRT func(*http.Request) (*http.Response, error)

func (f usdcSampleRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sampleReply(code int) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":[]}`))}
}

// All HTTP attempts stop in a synthetic terminal RoundTripper.
func TestUSDCRequestSample(t *testing.T) {
	synctest.Test(t, testUSDCRequestSample)
}

func testUSDCRequestSample(t *testing.T) {
	h, _ := NewHTTP("https://sensitive.invalid/private?secret=secret_marker", 100)
	rawStarts := 0
	rt := usdcSampleRT(func(r *http.Request) (*http.Response, error) {
		rawStarts++
		switch rawStarts {
		case 1:
			return sampleReply(500), nil // ordinary call retries
		case 3:
			return sampleReply(429), nil // buyer hint does not retry
		case 4:
			return nil, errors.New("transport_secret")
		default:
			return sampleReply(200), nil
		}
	})
	h.client.Transport = rt
	if h.usdcSample != nil {
		t.Fatal("default is not OFF")
	}
	s := h.EnableUSDCAttemptSample()
	if h.EnableUSDCAttemptSample() != s {
		t.Fatal("wrapped transport twice")
	}
	ctx := context.Background()
	done := make(chan USDCAttemptReport, 1)
	cancel := s.Start(ctx, func(r USDCAttemptReport) { done <- r })
	defer cancel()
	synctest.Wait()
	if !s.active.Load() {
		t.Fatal("sample did not open")
	}
	var data json.RawMessage
	if err := h.call(ctx, "eth_getLogs", []any{"payload_secret"}, &data); err != nil {
		t.Fatal(err)
	}
	p := confirmationRPC{h: h, budget: 0, headers: map[uint64]provisionalHeader{7: {Header: Header{Height: 7}}}}
	if err := p.call(ctx, "eth_getLogs", nil, &data); !errors.Is(err, ErrRange) {
		t.Fatal("local budget should deny")
	}
	if _, err := p.Header(ctx, 7); err != nil {
		t.Fatal(err)
	} // cache hit
	p.budget = 2
	if err := p.call(ctx, "eth_getTransactionReceipt", nil, &data); err == nil {
		t.Fatal("429 accepted")
	}
	if err := p.call(ctx, "secret_rpc_name", nil, &data); err == nil {
		t.Fatal("transport failure accepted")
	}
	// Identical URL, distinct ordinary client: not part of USDC's private sample.
	other, _ := NewHTTP(h.endpoint, 100)
	other.client.Transport = rt
	if err := other.call(ctx, "eth_chainId", nil, &data); err != nil {
		t.Fatal(err)
	}
	report := <-done
	if !report.Complete || report.WindowMillis != (15*time.Minute).Milliseconds() || len(report.Rows) != 3 || rawStarts != 5 {
		t.Fatalf("report=%+v, underlying=%d", report, rawStarts)
	}
	a, b, c := report.Rows[0], report.Rows[1], report.Rows[2]
	if a.Lane != "financial" || a.Method != "logs" || a.Starts != 2 || a.Retries != 1 || a.OK != 1 || a.OtherHTTP != 1 ||
		b.Lane != "preview" || b.Method != "receipt" || b.Starts != 1 || b.Limited != 1 || b.Retries != 0 ||
		c.Lane != "preview" || c.Method != "other" || c.Starts != 1 || c.NoResponse != 1 || c.Unobserved != 0 {
		t.Fatalf("unexpected classes: %+v", report)
	}
	wire, err := json.Marshal(report)
	if err != nil || !strings.Contains(string(wire), `"http_429":1`) || strings.Contains(string(wire), "secret") || strings.Contains(string(wire), "sensitive.invalid") {
		t.Fatalf("unexpected report JSON: %s", wire)
	}
	s.run(ctx, time.Second, func(USDCAttemptReport) { t.Fatal("second report emitted") })
}

func TestUSDCRequestSampleCutoff(t *testing.T) {
	synctest.Test(t, testUSDCRequestSampleCutoff)
}

func testUSDCRequestSampleCutoff(t *testing.T) {
	h, _ := NewHTTP("https://unused.invalid", 80)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	h.client.Transport = usdcSampleRT(func(*http.Request) (*http.Response, error) { close(entered); <-release; return sampleReply(200), nil })
	s := h.EnableUSDCAttemptSample()
	reports := make(chan USDCAttemptReport, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.run(ctx, time.Second, func(r USDCAttemptReport) { reports <- r })
	synctest.Wait()
	if !s.active.Load() {
		t.Fatal("no window")
	}
	finished := make(chan error, 1)
	go func() { var out json.RawMessage; finished <- h.call(ctx, "eth_getLogs", nil, &out) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no transport call")
	}
	report := <-reports
	if !report.Complete || report.WindowMillis != 1000 || len(report.Rows) != 1 || report.Rows[0].Starts != 1 || report.Rows[0].Unobserved != 1 || report.Rows[0].OK != 0 || report.Rows[0].NoResponse != 0 {
		t.Fatalf("cross-window start: %+v", report)
	}
	unblock()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cells[0][2].OK != 0 {
		t.Fatal("late response counted")
	}
}

func TestUSDCRequestSampleCancellationNoBaseline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := NewHTTP("https://unused.invalid", 80)
		h.client.Transport = usdcSampleRT(func(*http.Request) (*http.Response, error) { return sampleReply(200), nil })
		s := h.EnableUSDCAttemptSample()
		reports := make(chan USDCAttemptReport, 1)
		ctx := context.Background()
		cancel := s.Start(ctx, func(r USDCAttemptReport) { reports <- r })
		defer cancel()
		synctest.Wait()
		var out json.RawMessage
		if err := h.call(ctx, "eth_getLogs", nil, &out); err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		if !s.finished.Load() || s.active.Load() || s.cells[financialLane][rpcMethodClass("eth_getLogs")].Starts != 1 {
			t.Fatal("expected a stopped sample with one start")
		}
		select {
		case report := <-reports:
			t.Fatalf("partial sample was published: %+v", report)
		default:
		}
	})
}

func TestUSDCRequestSampleBlockedPublisherDoesNotHoldShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := NewHTTP("https://unused.invalid", 80)
		h.client.Transport = usdcSampleRT(func(*http.Request) (*http.Response, error) { return sampleReply(200), nil })
		s := h.EnableUSDCAttemptSample()
		entered, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		ctx := context.Background()
		stopped := make(chan struct{})
		shutdown := make(chan struct{})
		go func() {
			defer close(stopped)
			// This is the lifecycle used by the mounted observation worker.
			cancel := s.Start(ctx, func(USDCAttemptReport) {
				close(entered)
				<-release
			})
			defer cancel()
			<-shutdown
		}()
		<-entered
		close(shutdown)
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("blocked publication held the worker's shutdown")
		}
		var out json.RawMessage
		if err := h.call(ctx, "eth_getLogs", nil, &out); err != nil {
			t.Fatal(err)
		}
		if s.cells[financialLane][rpcMethodClass("eth_getLogs")].Starts != 0 {
			t.Fatal("counting continued during blocked publication")
		}
	})
}
