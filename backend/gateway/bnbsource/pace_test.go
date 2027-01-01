package bnbsource

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkspaceBNBIdleConnections(t *testing.T) {
	for _, tc := range []struct {
		name       string
		makeClient func(string) (*Client, error)
		want       int
	}{
		{"workspace", NewWorkspaceGrossDirectClient, MaxCoverageWindow},
		{"standalone", NewClient, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := tc.makeClient("https://rpc.example.org")
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			tr := c.rpc.(*httpRPC).client.Transport.(*http.Transport)
			if tr.MaxIdleConnsPerHost != tc.want || tr.IdleConnTimeout != 30*time.Second || tr.DisableKeepAlives {
				t.Fatalf("idle pool: slots=%d timeout=%v disabled=%v", tr.MaxIdleConnsPerHost, tr.IdleConnTimeout, tr.DisableKeepAlives)
			}
		})
	}
}

func TestWorkspaceBNBReadPacing(t *testing.T) {
	c, err := NewWorkspaceGrossDirectClient("https://rpc.example.org")
	if err != nil {
		t.Fatal(err)
	}
	h := c.rpc.(*httpRPC)
	if h.pace.interval != 125*time.Millisecond {
		t.Fatalf("unexpected interval %v", h.pace.interval)
	}
	var calls int
	h.client.Transport = cooldownTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			return fakeCooldownReply(req, 429, "12")
		}
		return fakeCooldownReply(req, 200)
	})
	// A full block queue must leave space for recipient verification, but
	// neither kind of read can proceed during provider cooldown.
	h.pace.next = time.Now().Add(time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := c.call(ctx, "eth_getBlockByNumber", "finalized", false); !errors.Is(err, ErrUnavailable) || calls != 0 {
		t.Fatalf("waiting for scan slot: %v, calls %d", err, calls)
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := c.call(ctx, "eth_getCode", "recipient", "finalized"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.call(ctx, "eth_getTransactionReceipt", "receipt"); !errors.Is(err, ErrRateLimited) {
		t.Fatal(err)
	}
	if _, err := c.call(ctx, "eth_getTransactionReceipt", "receipt"); !errors.Is(err, ErrRateCooldown) {
		t.Fatal(err)
	}
	if _, err := c.call(ctx, "eth_chainId"); !errors.Is(err, ErrRateCooldown) {
		t.Fatal(err)
	}
	if _, err := c.call(ctx, "eth_getCode", "recipient", "finalized"); !errors.Is(err, ErrRateCooldown) || calls != 2 {
		t.Fatalf("provider cooldown: %v, calls %d", err, calls)
	}
}

func TestWorkspaceBNBDenseBlockFitsScanBudget(t *testing.T) {
	// The worker cannot resume in the middle of a block. Charging 125 ms
	// per receipt would take over 15 seconds even on a zero-latency RPC.
	rows := make([]map[string]any, 128)
	for i := range rows {
		row := grossRow(2)
		row["hash"], row["transactionIndex"] = digest(300+uint64(i)), numberedTag(uint64(i))
		rows[i] = row
	}
	f := newFixture(t, header102, rows...)
	for _, row := range rows {
		f.set(grossReceipt(row), "eth_getTransactionReceipt", row["hash"])
	}
	server := f.tlsServer(t)
	defer server.Close()
	c, err := NewWorkspaceGrossDirectClient("https://rpc.example.org")
	if err != nil {
		t.Fatal(err)
	}
	h := c.rpc.(*httpRPC)
	h.endpoint, h.client.Transport = server.URL, server.Client().Transport
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	b, err := c.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	block, err := c.ReadBlock(ctx, b, anchor100, []string{watchedA})
	if err != nil || len(block.Events) != len(rows) || len(f.recorded()) != 5+len(rows) {
		t.Fatalf("dense block: %v, %d events, %d reads", err, len(block.Events), len(f.recorded()))
	}
}

func TestPacedBNBWirePreservesSpacingAnd429(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time
	var fail atomic.Bool
	rpc := newHTTPRPC("https://fixture.invalid/", cooldownTransport(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		if fail.Load() {
			return fakeCooldownReply(req, 429, "12")
		}
		return fakeCooldownReply(req, 200)
	}))
	rpc.pace.interval = 25 * time.Millisecond
	c := NewVerifier(rpc)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			if _, err := c.call(t.Context(), "eth_chainId"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	mu.Lock()
	if len(times) != 4 || times[3].Sub(times[0]) < 70*time.Millisecond {
		t.Fatalf("bounded admit did not pace calls: %v", times)
	}
	mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.call(ctx, "eth_chainId"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	fail.Store(true)
	if _, err := c.call(t.Context(), "eth_chainId"); !errors.Is(err, ErrRateLimited) {
		t.Fatal(err)
	}
	if _, err := c.call(t.Context(), "eth_chainId"); !errors.Is(err, ErrRateCooldown) {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(times) != 5 {
		t.Fatalf("unexpected call reached wire: %d", len(times))
	}
}
