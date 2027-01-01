package tron

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pacingRoundTrip func(*http.Request) (*http.Response, error)

func (f pacingRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWorkspaceHeadPacesGenesisAndSolidifiedReads(t *testing.T) {
	c, err := NewWorkspaceClient("fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	if c.pacer.spacing != 1250*time.Millisecond {
		t.Fatal("workspace cadence missing")
	}
	wire := newWire().start(t)
	c.origin, c.http, c.now = wire.origin, wire.http, wire.now
	start := time.Now()
	if _, err := c.Head(t.Context()); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 1250*time.Millisecond {
		t.Fatal("two weighted requests started in the same second")
	}
}

func TestPacerSharedByHeadHistoryAndReceipt(t *testing.T) {
	candidate, e := NewClient("fixture")
	if e != nil || candidate.pacer.spacing != 500*time.Millisecond {
		t.Fatal("stock budget missing", e)
	}
	const gap = 20 * time.Millisecond
	w := newWire()
	var mu sync.Mutex
	var visits []time.Time

	w.history = func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write([]byte(`{"success":true,"data":[],"meta":{"at":1,"page_size":0}}`))
	}
	c := w.start(t)
	c.pacer = newRequestPacer(gap)
	// Measure starts, the unit actually limited by the pacer. Server arrival
	// of the first request follows a cold TLS handshake; subtracting that latency
	// from the first interval made this test report bursts that never occurred.
	baseTransport := c.http.Transport
	c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		visits = append(visits, time.Now())
		mu.Unlock()
		return baseTransport.RoundTrip(r)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var group sync.WaitGroup
	head := Header{Number: 43, TimeMS: ms, ID: w.head["blockID"].(string)}
	group.Go(func() {
		if h, e := c.Head(ctx); e != nil || h != head {
			t.Error(h, e)
		}
	})
	group.Go(func() {
		if p, e := c.HistoryPage(ctx, USDT, receiveHex, ms-10000, ms, ""); e != nil || len(p.TxIDs) != 0 {
			t.Error(p, e)
		}
	})
	group.Go(func() {
		if r, e := c.Resolve(ctx, USDT, receiveHex, txid, head); e != nil || len(r.Events) != 2 {
			t.Error(r, e)
		}
	})
	group.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(visits) != 6 {
		t.Fatalf("expected one paced genesis, head, page, body, receipt and historical header, got %d", len(visits))
	}
	if span := visits[len(visits)-1].Sub(visits[0]); span < 5*gap-8*time.Millisecond {
		t.Fatalf("wire burst: %v", span)
	}
}

func TestPacerCancelAndRetryAfterStopsOtherCaller(t *testing.T) {
	w := newWire()
	var hits atomic.Int64
	w.history = func(rw http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 2 {
			rw.Header().Set("Retry-After", "45")
			rw.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = rw.Write([]byte(`{"success":true,"data":[],"meta":{"at":1,"page_size":0}}`))
	}
	c := w.start(t)
	c.pacer = newRequestPacer(120 * time.Millisecond)
	get := func(ctx context.Context) error {
		_, e := c.HistoryPage(ctx, USDT, receiveHex, ms-1000, ms, "")
		return e
	}
	if e := get(context.Background()); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if e := get(ctx); !errors.Is(e, context.DeadlineExceeded) || hits.Load() != 1 {
		t.Fatal("cancelled caller reached wire", e)
	}
	var limited *HTTPError
	if e := get(context.Background()); !errors.As(e, &limited) || limited.Status != 429 || limited.RetryDelay() != 45*time.Second {
		t.Fatal("lost provider backpressure", e)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel2()
	if _, e := c.Head(ctx2); !errors.As(e, &limited) || limited.Status != 429 ||
		limited.RetryDelay() < 40*time.Second {
		t.Fatal("other caller did not immediately honor Retry-After", e)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if hits.Load() != 2 || w.calls["/walletsolidity/getblock"] != 1 {
		t.Fatal("network during Retry-After")
	}
}
