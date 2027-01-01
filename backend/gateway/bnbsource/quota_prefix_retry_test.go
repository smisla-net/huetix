package bnbsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"
)

// Test-only eligibility sketch: no stock worker/config calls this helper.
// The worker must derive generation and anchor from its durable watch snapshot
// without holding a database lock across RPC. Bind the exact reserve lane on
// consecutive passes and record only an actual continuation-read error. Every
// attempt still requires stock RecoveryBoundary and stock CommitBlock watch
// generation and ticket checks. No proof or result lives in this token.
type retryPrefixKey struct {
	reserve                    *Client
	anchor                     Anchor
	blockTime, watchGeneration uint64
}

func eligibleQuotaRetry(ctx context.Context, failed, current retryPrefixKey, cause error) bool {
	return ctx != nil && ctx.Err() == nil && failed == current && current.reserve != nil &&
		current.anchor.Height != 0 && current.anchor.Hash != "" && blockHash(current.anchor.Hash) == current.anchor.Hash &&
		current.blockTime != 0 &&
		AllowsRecovery(cause) && !errors.Is(cause, ErrRateCooldown)
}

func verifyQuotaRetryPrefix(ctx context.Context, c *Client, bound Boundary, previous Anchor, stamp uint64,
	watches []string, width int,
) ([]CoveredBlock, error) {
	if width < 1 || width > MaxCoverageWindow || previous.Height >= bound.Head().Height ||
		uint64(width) > bound.Head().Height-previous.Height {
		return nil, ErrOutsideBoundary
	}
	// Deliberately reuse the stock verifier, not a cached or partial result.
	first, err := c.ReadBlock(ctx, bound, previous, watches)
	if err != nil {
		return nil, err
	}
	if first.Header.Timestamp < stamp {
		return nil, refused("retry prefix time")
	}
	if width == 1 {
		return []CoveredBlock{first}, nil
	}
	tail, err := c.ReadWindow(ctx, bound, first.Header.Anchor(), first.Header.Timestamp, watches, width-1)
	return append([]CoveredBlock{first}, tail...), err
}

func TestBNBQuotaRetryPrefixEligibility(t *testing.T) {
	a, b := NewVerifier(nil), NewVerifier(nil)
	old := retryPrefixKey{a, anchor100, header101.Timestamp - 1, 3}
	newAnchor, newTime, newWatch := old, old, old
	newAnchor.anchor.Hash, newTime.blockTime, newWatch.watchGeneration = digest(147), old.blockTime+1, old.watchGeneration+1
	for _, tc := range []struct {
		name  string
		now   retryPrefixKey
		cause error
		allow bool
	}{
		{"matching 429", old, ErrRateLimited, true},
		{"matching transport", old, ErrUnavailable, true},
		{"another lane", retryPrefixKey{b, old.anchor, old.blockTime, old.watchGeneration}, ErrRateLimited, false},
		{"another anchor", newAnchor, ErrRateLimited, false},
		{"another stamp", newTime, ErrRateLimited, false},
		{"another watch generation", newWatch, ErrRateLimited, false},
		{"cold or last success", old, nil, false},
		{"no admission yet", old, ErrRateCooldown, false},
		{"rejected evidence", old, errors.Join(ErrEvidence, ErrRateLimited), false},
		{"outside boundary", old, errors.Join(ErrOutsideBoundary, ErrRateLimited), false},
		{"limit", old, errors.Join(ErrLimit, ErrRateLimited), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := eligibleQuotaRetry(t.Context(), old, tc.now, tc.cause); got != tc.allow {
				t.Fatalf("eligibility=%t, want %t", got, tc.allow)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if eligibleQuotaRetry(ctx, old, old, ErrRateLimited) {
		t.Fatal("cancelled retry was eligible")
	}
}

type quotaWireRead struct {
	key string
	at  time.Time
}

func TestBNBQuotaRetryPrefixSavesOnlyDiscardedSuffix(t *testing.T) {
	type result struct {
		blocks           []CoveredBlock
		calls, discarded []int
		peak             int
	}
	run := func(t *testing.T, gated bool) result {
		var out result
		f, heads := fixtureWindow(t, 32)
		saved := Header{100, header101.Timestamp - 1, anchor100.Hash, digest(99)}
		accepted := heads[17]
		for _, h := range append([]Header{saved}, heads...) {
			f.set(headerMap(h, []string{}), "eth_getBlockByNumber", numberedTag(h.Height), false)
		}
		oldestBody, oldestCount := key("eth_getBlockByNumber", numberedTag(heads[0].Height), true),
			key("eth_getBlockTransactionCountByHash", heads[0].Hash)
		now, fail := cooldownEpoch, true
		var mu sync.Mutex
		var seen []quotaWireRead
		// This custom transport does not open sockets. The stock HTTPS client,
		// rolling admission spacing and Retry-After gate still run normally.
		rpc := newHTTPRPC("https://offline.invalid", cooldownTransport(func(r *http.Request) (*http.Response, error) {
			var request struct {
				ID     uint64 `json:"id"`
				Method string `json:"method"`
				Params []any  `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				return nil, err
			}
			k := key(request.Method, request.Params...)
			mu.Lock()
			seen = append(seen, quotaWireRead{k, time.Now()})
			mu.Unlock()
			if fail && k == oldestCount {
				// A deliberately delayed rejection makes potentially wasted
				// reads visible. This is not a provider latency assumption.
				timer := time.NewTimer(800 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-timer.C:
				}
				return fakeCooldownReply(r, http.StatusTooManyRequests, "1")
			}
			answer, err := f.Call(r.Context(), request.Method, request.Params)
			if err != nil {
				return nil, err
			}
			raw := asJSON(struct {
				Version string          `json:"jsonrpc"`
				ID      uint64          `json:"id"`
				Result  json.RawMessage `json:"result"`
			}{"2.0", request.ID, answer})
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(bytes.NewReader(raw))}, nil
		}))
		rpc.now = func() time.Time { return now }
		rpc.pace.interval = (time.Second + 11) / 12
		c, err := NewGrossDirectVerifier(rpc, watchedA)
		if err != nil {
			t.Fatal(err)
		}
		const width = 4
		watch := []string{watchedA}
		// Arms start from the same prior failing continuation, only to
		// isolate what happens on a retry. The head moves each attempt.
		retryErr := error(ErrRateLimited)
		same := retryPrefixKey{c, saved.Anchor(), saved.Timestamp, 3}
		for attempt := 0; attempt < 3; attempt++ {
			head := heads[19+5*attempt]
			f.set(headerMap(head, []string{}), "eth_getBlockByNumber", "finalized", false)
			fail = attempt < 2
			start := len(seen)
			bound, err := c.RecoveryBoundary(t.Context(), retryErr, saved.Anchor(), saved.Timestamp, &accepted)
			if err != nil || bound.Head() != head || len(seen)-start != 5 {
				t.Fatalf("fresh checkpoint reads=%d err=%v", len(seen)-start, err)
			}
			var verified []CoveredBlock
			if gated && eligibleQuotaRetry(t.Context(), same, same, retryErr) {
				verified, err = verifyQuotaRetryPrefix(t.Context(), c, bound, saved.Anchor(), saved.Timestamp, watch, width)
			} else {
				verified, err = c.ReadWindow(t.Context(), bound, saved.Anchor(), saved.Timestamp, watch, width)
			}
			out.calls = append(out.calls, len(seen)-start)
			if fail {
				if !errors.Is(err, ErrRateLimited) || len(verified) != 0 {
					t.Fatalf("rate failure released coverage=%d err=%v", len(verified), err)
				}
				retryErr = err
				n := 0
				for _, r := range seen[start+5:] {
					if r.key != oldestBody && r.key != oldestCount {
						n++
					}
				}
				out.discarded = append(out.discarded, n)
				before := len(seen)
				if _, err := c.Bound(t.Context()); !errors.Is(err, ErrRateCooldown) || len(seen) != before {
					t.Fatalf("cooldown started wire: %v", err)
				}
				now = now.Add(time.Second)
			} else {
				if err != nil || len(verified) != width || len(verified[0].Events) != 1 {
					t.Fatalf("complete window=%d err=%v", len(verified), err)
				}
				out.blocks = verified
			}
			accepted = bound.Head()
		}
		for i, j := 0, 0; j < len(seen); j++ {
			for seen[j].at.Sub(seen[i].at) >= time.Second {
				i++
			}
			out.peak = max(out.peak, j-i+1)
		}
		if out.peak > 12 {
			t.Fatalf("hard local rate exceeded: %d", out.peak)
		}
		return out
	}

	stock := run(t, false)
	gated := run(t, true)
	if !reflect.DeepEqual(stock.blocks, gated.blocks) || stock.calls[2] != gated.calls[2] ||
		!reflect.DeepEqual(gated.calls[:2], []int{7, 7}) || !reflect.DeepEqual(gated.discarded, []int{0, 0}) ||
		stock.discarded[0] == 0 || stock.discarded[1] == 0 ||
		stock.calls[0]-gated.calls[0] != stock.discarded[0] || stock.calls[1]-gated.calls[1] != stock.discarded[1] {
		t.Fatalf("changed coverage or consumed undiscarded work: stock=%v gated=%v", stock.calls, gated.calls)
	}
	t.Logf("same four blocks and event; stock starts=%v discarded=%v peak=%d, gated starts=%v discarded=%v peak=%d",
		stock.calls, stock.discarded, stock.peak, gated.calls, gated.discarded, gated.peak)
}

func TestBNBQuotaRetryPrefixDoesNotOpenInvalidSuffix(t *testing.T) {
	for _, mode := range []string{"count", "parent", "time", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			f, heads := fixtureWindow(t, 4)
			seed, stamp := heads[0], header101.Timestamp-1
			switch mode {
			case "count":
				f.set("0x9", "eth_getBlockTransactionCountByHash", seed.Hash)
			case "parent":
				seed.ParentHash = digest(999)
				f.set(headerMap(seed, []any{grossRow(2)}), "eth_getBlockByNumber", "0x65", true)
			case "time":
				stamp = header101.Timestamp + 1
			}
			c, err := NewGrossDirectVerifier(f, watchedA)
			if err != nil {
				t.Fatal(err)
			}
			b, err := c.Bound(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			expected := ErrEvidence
			if mode == "foreign" {
				c = NewVerifier(f)
				expected = ErrOutsideBoundary
			}
			pos := len(f.recorded())
			out, err := verifyQuotaRetryPrefix(t.Context(), c, b, anchor100, stamp, []string{watchedA}, 4)
			if len(out) != 0 || !errors.Is(err, expected) {
				t.Fatalf("invalid first block released coverage=%d err=%v", len(out), err)
			}
			for _, called := range f.recorded()[pos:] {
				for _, h := range heads[1:] {
					if called == key("eth_getBlockByNumber", numberedTag(h.Height), true) {
						t.Fatal("invalid prefix opened suffix")
					}
				}
			}
		})
	}
}
