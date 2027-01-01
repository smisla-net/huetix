package bnbsource

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

type windowFixture struct {
	f                   *fixtureRPC
	faultKey            string
	fault               error
	latency             time.Duration
	active, peak, calls atomic.Int64
}

func (w *windowFixture) Call(ctx context.Context, m string, p []any) (json.RawMessage, error) {
	w.calls.Add(1)
	current := w.active.Add(1)
	defer w.active.Add(-1)
	for v := w.peak.Load(); current > v && !w.peak.CompareAndSwap(v, current); v = w.peak.Load() {
	}
	if w.latency > 0 {
		t := time.NewTimer(w.latency)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return nil, ErrUnavailable
		case <-t.C:
		}
	}
	if key(m, p...) == w.faultKey {
		return nil, w.fault
	}
	return w.f.Call(ctx, m, p)
}

func fixtureWindow(t *testing.T, n int) (*fixtureRPC, []Header) {
	t.Helper()
	heads := make([]Header, n)
	for i := range heads {
		h := uint64(i) + 101
		heads[i] = Header{Height: h, Timestamp: header101.Timestamp + uint64(i), Hash: digest(h), ParentHash: digest(h - 1)}
	}
	f := newFixture(t, heads[n-1])
	for _, h := range heads {
		f.set(headerMap(h, []any{}), "eth_getBlockByNumber", numberedTag(h.Height), true)
		f.set("0x0", "eth_getBlockTransactionCountByHash", h.Hash)
	}
	payment := grossRow(2)
	f.set(headerMap(heads[0], []any{payment}), "eth_getBlockByNumber", "0x65", true)
	f.set("0x1", "eth_getBlockTransactionCountByHash", heads[0].Hash)
	f.set(grossReceipt(payment), "eth_getTransactionReceipt", payment["hash"])
	return f, heads
}

func TestReadWindowNeverReleasesSuffix(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fault         error
		chainMismatch bool
		want          error
	}{
		{"primary 429", ErrRateLimited, false, ErrRateLimited},
		{"missing transport", ErrUnavailable, false, ErrUnavailable},
		{"broken parent", nil, true, ErrEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, heads := fixtureWindow(t, 4)
			wire := &windowFixture{f: f, latency: time.Millisecond}
			if tc.chainMismatch {
				broken := heads[1]
				broken.ParentHash = digest(999)
				f.set(headerMap(broken, []any{}), "eth_getBlockByNumber", numberedTag(broken.Height), true)
			} else {
				wire.faultKey, wire.fault = key("eth_getBlockTransactionCountByHash", heads[1].Hash), tc.fault
			}
			c, err := NewGrossDirectVerifier(wire, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			b, err := c.Bound(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			prefix, err := c.ReadWindow(t.Context(), b, anchor100, header101.Timestamp-1, []string{watchedA}, 4)
			if !errors.Is(err, tc.want) || len(prefix) != 1 || prefix[0].Header != heads[0] || len(prefix[0].Events) != 1 {
				t.Fatalf("prefix=%+v error=%v", prefix, err)
			}
			if wire.peak.Load() > MaxCoverageWindow || wire.peak.Load() < 2 {
				t.Fatalf("wire peak=%d", wire.peak.Load())
			}
			if other, err := NewVerifier(wire).ReadWindow(t.Context(), b, anchor100, header101.Timestamp-1, []string{watchedA}, 4); len(other) != 0 || !errors.Is(err, ErrOutsideBoundary) {
				t.Fatalf("foreign lane=%+v error=%v", other, err)
			}
		})
	}
}

func TestReadWindowMatchesExactSerialCoverage(t *testing.T) {
	verify := func(width int) ([]CoveredBlock, int64, int64, time.Duration) {
		f, _ := fixtureWindow(t, 16)
		wire := &windowFixture{f: f, latency: 300 * time.Millisecond}
		c, err := NewGrossDirectVerifier(wire, watchedA)
		if err != nil {
			t.Fatal(err)
		}
		previous, stamp := anchor100, header101.Timestamp-1
		start := time.Now()
		blocks := make([]CoveredBlock, 0, 16)
		for pass := 0; pass < 4; pass++ {
			b, err := c.Bound(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if width > 1 {
				out, err := c.ReadWindow(t.Context(), b, previous, stamp, []string{watchedA}, 4)
				if err != nil || len(out) != 4 {
					t.Fatalf("count=%d err=%v", len(out), err)
				}
				blocks = append(blocks, out...)
				previous, stamp = out[3].Header.Anchor(), out[3].Header.Timestamp
			} else {
				for i := 0; i < 4; i++ {
					out, err := c.ReadBlock(t.Context(), b, previous, []string{watchedA})
					if err != nil {
						t.Fatal(err)
					}
					blocks = append(blocks, out)
					previous, stamp = out.Header.Anchor(), out.Header.Timestamp
				}
			}
		}
		return blocks, wire.calls.Load(), wire.peak.Load(), time.Since(start)
	}
	serial, sc, sp, sd := verify(1)
	parallel, pc, pp, pd := verify(4)
	if !reflect.DeepEqual(serial, parallel) || sc != pc || sp != 1 || pp != 4 || len(parallel[0].Events) != 1 {
		t.Fatalf("serial=%d parallel=%d calls=%d/%d peak=%d/%d", len(serial), len(parallel), sc, pc, sp, pp)
	}
	t.Logf("model 300ms per RPC, includes repeated boundaries, no DB/poll delays: blocks=16, calls=%d each, serial=%s parallel=%s, peak concurrent RPC=%d/%d", sc, sd.Round(time.Millisecond), pd.Round(time.Millisecond), sp, pp)
}

type movingWindowRPC struct {
	RPC
	full func(context.Context, uint64) error
}

func (r movingWindowRPC) Call(ctx context.Context, method string, args []any) (json.RawMessage, error) {
	if method == "eth_getBlockByNumber" && args[1] == true {
		height, ok := quantity64(args[0].(string))
		if !ok {
			return nil, ErrEvidence
		}
		if err := r.full(ctx, height); err != nil {
			return nil, err
		}
	}
	return r.RPC.Call(ctx, method, args)
}

func TestWalkWorkspaceRefillsOnlyAfterOrderedCommit(t *testing.T) {
	f, headers := fixtureWindow(t, MaxWorkspacePass)
	var durable atomic.Uint64
	durable.Store(100)
	fifth := make(chan struct{})
	c := NewSharedGrossDirectVerifier(movingWindowRPC{f, func(ctx context.Context, h uint64) error {
		if h > durable.Load()+MaxCoverageWindow {
			t.Errorf("read %d too far ahead of durable prefix", h)
			return ErrLimit
		}
		switch h {
		case 104:
			// A four-block barrier would wait here forever.
			select {
			case <-fifth:
			case <-ctx.Done():
				return ErrUnavailable
			}
		case 105:
			close(fifth)
		}
		return nil
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	b, err := c.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	watches := []string{watchedA}
	err = c.WalkWorkspace(ctx, b, anchor100, header101.Timestamp-1, watches, MaxWorkspacePass, func(block CoveredBlock) (bool, error) {
		if block.Header != headers[durable.Load()-100] || (block.Header.Height == 101) != (len(block.Events) == 1) {
			return false, ErrEvidence
		}
		watches[0] = watchedB
		durable.Store(block.Header.Height)
		return true, nil
	})
	if err != nil || durable.Load() != 100+MaxWorkspacePass {
		t.Fatalf("durable=%d error=%v", durable.Load(), err)
	}
}

func TestWalkWorkspaceStopsAtFirstUnprovenHeight(t *testing.T) {
	stale := errors.New("changed generation")
	for _, tc := range []struct {
		name string
		want error
		last uint64
	}{
		{"receipt", ErrUnavailable, 100},
		{"quota", ErrRateLimited, 105},
		{"parent", ErrEvidence, 105},
		{"timestamp", ErrEvidence, 105},
		{"generation", stale, 105},
		{"drain", nil, 104},
		{"cancel", ErrUnavailable, 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, h := fixtureWindow(t, 12)
			wire := &windowFixture{f: f}
			switch tc.name {
			case "receipt":
				wire.faultKey, wire.fault = key("eth_getTransactionReceipt", grossRow(2)["hash"]), ErrUnavailable
			case "quota":
				wire.faultKey, wire.fault = key("eth_getBlockTransactionCountByHash", h[5].Hash), ErrRateLimited
			case "parent", "timestamp":
				bad := h[5]
				if tc.name == "parent" {
					bad.ParentHash = digest(999)
				} else {
					bad.Timestamp = h[4].Timestamp - 1
				}
				f.set(headerMap(bad, []any{}), "eth_getBlockByNumber", numberedTag(bad.Height), true)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := NewSharedGrossDirectVerifier(wire)
			b, err := c.Bound(ctx)
			if err != nil {
				t.Fatal(err)
			}
			last := uint64(100)
			err = c.WalkWorkspace(ctx, b, anchor100, header101.Timestamp-1, []string{watchedA}, 12, func(block CoveredBlock) (bool, error) {
				if block.Header.Height != last+1 {
					t.Fatal("noncontiguous block")
				}
				if tc.name == "generation" && block.Header.Height == 106 {
					return false, stale
				}
				last++
				if tc.name == "cancel" {
					cancel()
				}
				return tc.name != "drain" || last != 101, nil
			})
			if !errors.Is(err, tc.want) || last != tc.last || wire.active.Load() != 0 || wire.peak.Load() > MaxCoverageWindow {
				t.Fatalf("last=%d err=%v active=%d peak=%d", last, err, wire.active.Load(), wire.peak.Load())
			}
		})
	}
}

func TestWalkWorkspaceCheckCountAcrossFullPass(t *testing.T) {
	for _, failed := range []uint64{125, 132, 146} {
		f, h := fixtureWindow(t, 47)
		wire := &windowFixture{f: f, faultKey: key("eth_getBlockTransactionCountByHash", h[failed-101].Hash), fault: ErrRateLimited}
		c := NewSharedGrossDirectVerifier(wire)
		ctx := t.Context()
		b, err := c.Bound(ctx)
		if err != nil {
			t.Fatal(err)
		}
		last := uint64(100)
		walk := func(limit uint64) error {
			return c.WalkWorkspace(ctx, b, anchor100, header101.Timestamp-1, []string{watchedA}, limit, func(block CoveredBlock) (bool, error) {
				if block.Header.Height != last+1 {
					return false, ErrEvidence
				}
				last++
				return true, nil
			})
		}
		before := wire.calls.Load()
		if err := walk(47); !errors.Is(err, ErrOutsideBoundary) || wire.calls.Load() != before || last != 100 {
			t.Fatalf("oversized pass: last=%d err=%v calls=%d", last, err, wire.calls.Load()-before)
		}
		if err := walk(46); !errors.Is(err, ErrRateLimited) || last != failed-1 || wire.active.Load() != 0 || wire.peak.Load() > MaxCoverageWindow {
			t.Fatalf("unverified height %d: last=%d err=%v active=%d peak=%d", failed, last, err, wire.active.Load(), wire.peak.Load())
		}
	}
}
