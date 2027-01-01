package tron

import (
	"context"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

func waitFinancialQueued(t *testing.T, p *requestPacer) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for p.financialWaiters.Load() == 0 && time.Now().Before(until) {
		runtime.Gosched()
	}
	if p.financialWaiters.Load() == 0 {
		t.Fatal("financial request did not queue")
	}
}

func TestTRONPreviewDefersToRepeatedQueuedFinancialWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p := newRequestPacer(0)
	// Repeated demand over a continuously occupied one-request gate. The test
	// observes the queue before making any optional start attempts.
	for i := 0; i < 32; i++ {
		if e := p.begin(ctx); e != nil {
			t.Fatal(e)
		}
		next := make(chan error, 1)
		go func() { next <- p.begin(ctx) }()
		waitFinancialQueued(t, p)
		for j := 0; j < 8; j++ {
			if e := p.beginPreview(ctx); !errors.Is(e, errPreviewDeferred) {
				t.Fatalf("optional request overtook a financial waiter: %v", e)
			}
		}
		p.end()
		if e := <-next; e != nil {
			t.Fatalf("queued final request did not start: %v", e)
		}
		p.end()
	}
	if len(p.optionalStarts) != 0 {
		t.Fatal("deferred requests consumed quota")
	}
}

func TestTRONPreviewCancellationCoolingAndFinancialCapacity(t *testing.T) {
	p := newRequestPacer(0)
	ctx := context.Background()
	if e := p.begin(ctx); e != nil {
		t.Fatal(e)
	}
	pending, cancel := context.WithCancel(ctx)
	next := make(chan error, 1)
	go func() { next <- p.begin(pending) }()
	waitFinancialQueued(t, p)
	cancel()
	if e := <-next; !errors.Is(e, context.Canceled) {
		t.Fatalf("cancelled waiter: %v", e)
	}
	p.end()
	if p.financialWaiters.Load() != 0 {
		t.Fatal("cancelled caller left precedence state")
	}
	p.next = time.Now().Add(10 * time.Second)
	deadline, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	if e := p.beginPreview(deadline); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("cancelled optional spacing wait: %v", e)
	}
	if len(p.gate) != 0 || len(p.optionalStarts) != 0 {
		t.Fatal("cancelled preview reserved gate or quota")
	}
	p.next = time.Time{}
	for i := 0; i < previewStarts; i++ {
		if e := p.beginPreview(ctx); e != nil {
			t.Fatalf("optional start %d: %v", i, e)
		}
		p.end()
	}
	if e := p.beginPreview(ctx); !errors.Is(e, errPreviewDeferred) {
		t.Fatalf("sliding cap leaked: %v", e)
	}
	if e := p.begin(ctx); e != nil {
		t.Fatalf("optional cap stopped final scanner: %v", e)
	}
	p.pause(&HTTPError{Status: http.StatusTooManyRequests, RetryAfter: 7 * time.Second})
	p.end()
	for _, start := range []func(context.Context) error{p.beginPreview, p.begin} {
		var limit *HTTPError
		if e := start(ctx); !errors.As(e, &limit) || limit.Status != 429 || limit.RetryDelay() < 6*time.Second {
			t.Fatalf("429 not shared: %v", e)
		}
	}
	p.coolingUntil = time.Time{}
	// Advance recorded start times rather than sleeping 15 minutes.
	p.optionalStarts[0] = time.Now().Add(-previewWindow - time.Second)
	if e := p.beginPreview(ctx); e != nil {
		t.Fatalf("expired rate slot not freed: %v", e)
	}
	defer p.end()
	if len(p.optionalStarts) != previewStarts {
		t.Fatal("sliding window exceeded")
	}
}

func TestTRONLocalQuotaSurvivesFailedPreviewNotification(t *testing.T) {
	c, err := NewWorkspaceClient("synthetic-provider-for-preview")
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	c.http.Transport = pacingRoundTrip(func(req *http.Request) (*http.Response, error) {
		attempts++
		return &http.Response{StatusCode: http.StatusTooManyRequests,
			Header: http.Header{"Retry-After": {"60"}},
			Body:   io.NopCloser(strings.NewReader("{}")), Request: req}, nil
	})
	notifications := 0
	c.BindPreviewQuota429(func(_ context.Context, delay time.Duration) error {
		notifications++
		if delay != time.Minute || c.QuotaRetryAt().IsZero() {
			t.Fatal("quota was not applied locally before durable notification")
		}
		return errors.New("synthetic database write failure")
	})
	starts := 0
	ctx := context.WithValue(t.Context(), previewContextKey{}, &starts)
	before := time.Now()
	_, err = c.request(ctx, "/wallet/gettransactioninfobyid", nil, map[string]any{"value": strings.Repeat("a", 64)})
	var limited *HTTPError
	if !errors.As(err, &limited) || limited.Status != 429 || c.QuotaRetryAt().Before(before.Add(time.Minute)) ||
		notifications != 1 || attempts != 1 || starts != 1 {
		t.Fatal("failed notification changed the client's active quota fence")
	}
	if _, err := c.Head(t.Context()); !errors.As(err, &limited) || limited.Status != 429 || attempts != 1 {
		t.Fatal("financial request bypassed the local cooldown", err, attempts)
	}
}
