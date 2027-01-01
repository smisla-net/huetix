package bnbsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type cooldownTransport func(*http.Request) (*http.Response, error)

func (f cooldownTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeCooldownReply(r *http.Request, status int, hints ...string) (*http.Response, error) {
	h := http.Header{"Content-Type": {"application/json"}}
	for _, hint := range hints {
		h.Add("Retry-After", hint)
	}
	body := "PRIVATE_REMOTE_BODY"
	if status == http.StatusOK {
		var raw struct {
			ID uint64 `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			return nil, err
		}
		body = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":"0x38"}`, raw.ID)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
}

var cooldownEpoch = time.Date(2026, 12, 7, 4, 30, 0, 0, time.UTC)

func TestBNBRetryAfterRequiresSingletonAndClamps(t *testing.T) {
	for _, x := range []struct {
		name  string
		hints []string
		want  time.Duration
	}{
		{"seconds", []string{" 17\t"}, 17 * time.Second},
		{"date", []string{cooldownEpoch.Add(63 * time.Second).Format(http.TimeFormat)}, 63 * time.Second},
		{"zero", []string{"0"}, time.Second},
		{"past", []string{cooldownEpoch.Add(-time.Hour).Format(http.TimeFormat)}, time.Second},
		{"huge-seconds", []string{strings.Repeat("9", 32)}, 24 * time.Hour},
		{"huge-date", []string{cooldownEpoch.Add(48 * time.Hour).Format(http.TimeFormat)}, 24 * time.Hour},
		{"missing", nil, 40 * time.Second}, {"empty", []string{""}, 40 * time.Second},
		{"multiple", []string{"20", "30"}, 40 * time.Second}, {"joined", []string{"20, 30"}, 40 * time.Second},
		{"negative", []string{"-2"}, 40 * time.Second}, {"signed", []string{"+3"}, 40 * time.Second},
		{"fraction", []string{"2.5"}, 40 * time.Second},
	} {
		t.Run(x.name, func(t *testing.T) {
			if got := retryAfter429(x.hints, cooldownEpoch); got != x.want {
				t.Fatalf("delay %s, want %s", got, x.want)
			}
		})
	}
}

func TestBNB429GateSharedBetweenPreviewAndFinancial(t *testing.T) {
	for _, previewFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(previewFirst), func(t *testing.T) {
			now := cooldownEpoch
			n := 0
			rpc := newHTTPRPC("https://fixture.invalid/PRIVATE_PATH", cooldownTransport(func(r *http.Request) (*http.Response, error) {
				n++
				if n == 1 {
					return fakeCooldownReply(r, 429, "12")
				}
				return fakeCooldownReply(r, 200)
			}))
			rpc.now = func() time.Time { return now }
			first, other := NewVerifier(rpc), NewVerifier(&sampleRPC{rpc: rpc})
			if previewFirst {
				first, other = other, first
			}
			_, err := first.call(t.Context(), "eth_chainId")
			if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrRateLimited) || errors.Is(err, ErrRateCooldown) || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("429 classification %v", err)
			}
			now = now.Add(12*time.Second - time.Nanosecond)
			for _, c := range []*Client{first, other} {
				_, err = c.call(t.Context(), "eth_chainId")
				if !errors.Is(err, ErrRateCooldown) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRateLimited) {
					t.Fatalf("cooldown classification %v", err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = rpc.Call(ctx, "eth_chainId", []any{})
			if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRateCooldown) || n != 1 {
				t.Fatalf("cancellation/cooldown went to wire: %d %v", n, err)
			}
			now = now.Add(time.Nanosecond)
			got, err := other.call(t.Context(), "eth_chainId")
			if err != nil || string(got) != `"0x38"` || n != 2 {
				t.Fatalf("exact expiry did not resume: %d %q %v", n, got, err)
			}
		})
	}
}

func TestBNBNoCooldownForOtherStatusOrClient(t *testing.T) {
	for _, code := range []int{403, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			n := 0
			rpc := newHTTPRPC("https://fixture.invalid/", cooldownTransport(func(r *http.Request) (*http.Response, error) {
				n++
				if n == 1 {
					return fakeCooldownReply(r, code, "300")
				}
				return fakeCooldownReply(r, 200)
			}))
			c := NewVerifier(rpc)
			_, err := c.call(t.Context(), "eth_chainId")
			if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRateLimited) || errors.Is(err, ErrRateCooldown) {
				t.Fatalf("wrong error: %v", err)
			}
			if _, err = c.call(t.Context(), "eth_chainId"); err != nil || n != 2 {
				t.Fatalf("other status suppressed wire: %d %v", n, err)
			}
		})
	}
	a := NewVerifier(newHTTPRPC("https://fixture.invalid/a", cooldownTransport(func(r *http.Request) (*http.Response, error) { return fakeCooldownReply(r, 429) })))
	b := NewVerifier(newHTTPRPC("https://fixture.invalid/b", cooldownTransport(func(r *http.Request) (*http.Response, error) { return fakeCooldownReply(r, 200) })))
	if _, err := a.call(t.Context(), "eth_chainId"); !errors.Is(err, ErrRateLimited) {
		t.Fatal(err)
	}
	if _, err := b.call(t.Context(), "eth_chainId"); err != nil {
		t.Fatalf("separate transport was blocked: %v", err)
	}
}

func TestBNB429GateKeepsMaximumDespiteInFlightSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var count atomic.Int32
	var elapsed atomic.Int64
	entered := make(chan int, 2)
	oldOK, oldShort := make(chan struct{}), make(chan struct{})
	rpc := newHTTPRPC("https://fixture.invalid/", cooldownTransport(func(r *http.Request) (*http.Response, error) {
		i := int(count.Add(1))
		if i < 3 {
			entered <- i
			ch := oldOK
			if i == 2 {
				ch = oldShort
			}
			select {
			case <-ch:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		switch i {
		case 2:
			return fakeCooldownReply(r, 429, "5")
		case 3:
			return fakeCooldownReply(r, 429, "50")
		default:
			return fakeCooldownReply(r, 200)
		}
	}))
	rpc.now = func() time.Time { return cooldownEpoch.Add(time.Duration(elapsed.Load())) }
	c := NewVerifier(rpc)
	call := func() error { _, err := c.call(ctx, "eth_chainId"); return err }
	start := func(want int) <-chan error {
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case got := <-entered:
			if got != want {
				t.Fatalf("wire order: %d, want %d", got, want)
			}
		case <-ctx.Done():
			t.Fatal("prior call did not enter the wire")
		}
		return done
	}
	doneOK, doneShort := start(1), start(2)
	if err := call(); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("latest 429: %v", err)
	}
	elapsed.Store(int64(4 * time.Second))
	close(oldOK)
	if err := <-doneOK; err != nil {
		t.Fatalf("pre-admitted success: %v", err)
	}
	close(oldShort)
	if err := <-doneShort; !errors.Is(err, ErrRateLimited) {
		t.Fatalf("pre-admitted shorter 429: %v", err)
	}
	elapsed.Store(int64(49 * time.Second))
	if err := call(); !errors.Is(err, ErrRateCooldown) || count.Load() != 3 {
		t.Fatalf("old responses shortened gate: %d %v", count.Load(), err)
	}
	elapsed.Store(int64(50 * time.Second))
	if err := call(); err != nil || count.Load() != 4 {
		t.Fatalf("did not reopen at max deadline: %d %v", count.Load(), err)
	}
}
