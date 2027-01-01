package gateway

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

type retryTRXMarket func(context.Context) (tronquote.Quote, error)

func (retryTRXMarket) Qualify(context.Context) error                        { return nil }
func (f retryTRXMarket) Quote(ctx context.Context) (tronquote.Quote, error) { return f(ctx) }

func TestTRXInvoiceRetry(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second error
		timeout       time.Duration
		calls         int
		ok            bool
	}{
		{"fresh", nil, nil, 18, 1, true},
		{"new trade", tronquote.ErrStale, nil, 18, 2, true},
		{"still stale", tronquote.ErrStale, tronquote.ErrStale, 18, 2, false},
		{"revoked", tronquote.ErrStale, tronquote.ErrUnqualified, 18, 2, false},
		{"provider unavailable", tronquote.ErrUnavailable, nil, 18, 1, false},
		{"invalid trade", tronquote.ErrEvidence, nil, 18, 1, false},
		{"unqualified", tronquote.ErrUnqualified, nil, 18, 1, false},
		{"short budget", tronquote.ErrStale, nil, 13, 1, false},
		{"no deadline", tronquote.ErrStale, nil, 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if tc.timeout > 0 {
					timed, cancel := context.WithTimeout(ctx, tc.timeout*time.Second)
					defer cancel()
					ctx = timed
				}
				start := time.Now()
				calls := 0
				rt := &tronRuntime{src: &mountedTRONSource{}, cfg: TRONRuntimeConfig{TRXIssuance: true}}
				rt.quoteTRX = retryTRXMarket(func(r context.Context) (tronquote.Quote, error) {
					calls++
					err := tc.first
					if calls == 2 {
						end, ok := r.Deadline()
						if !ok || time.Until(end) != 6*time.Second || time.Since(start) != 5*time.Second {
							t.Fatal("unbounded or mistimed retry")
						}
						err = tc.second
					}
					if err != nil {
						return tronquote.Quote{}, err
					}
					return tronquote.Quote{RateUSDPerAsset: "0.2973", SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now()}, nil
				})
				q, err := rt.store("").Quote(ctx, tronrail.TRX)
				if calls != tc.calls || time.Since(start) != time.Duration(tc.calls-1)*5*time.Second || rt.trxRetry.Load() {
					t.Fatal("unexpected requests, wait or retry slot", calls, time.Since(start))
				}
				if tc.ok {
					if err != nil || q.Rate != "0.2973" || q.SourceVersion != tronquote.SourceVersion || q.ObservedAt != time.Now() {
						t.Fatal("did not use exact trade", q, err)
					}
				} else if q != (orderstore.TRONQuote{}) || err != orderstore.ErrPaymentNotReady {
					t.Fatal("unexpected public failure", q, err)
				}
			})
		})
	}
}

func TestTRXInvoiceRetryIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
		defer cancel()
		rt := &tronRuntime{src: &mountedTRONSource{}, cfg: TRONRuntimeConfig{TRXIssuance: true, USDTIssuance: true}}
		attempts := 0
		rt.quoteTRX = retryTRXMarket(func(context.Context) (tronquote.Quote, error) {
			attempts++
			return tronquote.Quote{}, tronquote.ErrStale
		})
		rt.quoteUSDT = func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1", ObservedAt: time.Now()}, nil
		}
		call := rt.store("").Quote
		result := make(chan error, 1)
		start := time.Now()
		go func() { _, err := call(ctx, tronrail.TRX); result <- err }()
		synctest.Wait()
		if !rt.trxRetry.Load() || attempts != 1 {
			t.Fatal("first retry not waiting")
		}
		if _, err := call(ctx, tronrail.TRX); err != orderstore.ErrPaymentNotReady {
			t.Fatal("queued extra retry")
		}
		if q, err := call(ctx, tronrail.USDT); err != nil || q.Rate != "1" {
			t.Fatal("independent issuance blocked", err)
		}
		if time.Since(start) != 0 || attempts != 2 {
			t.Fatal("unexpected waiting or reads", attempts)
		}
		cancel()
		if err := <-result; err != orderstore.ErrPaymentNotReady || rt.trxRetry.Load() || attempts != 2 || time.Since(start) != 0 {
			t.Fatal("retry not cancelled", err)
		}
		probe, stop := context.WithTimeout(t.Context(), 18*time.Second)
		defer stop()
		if _, err := rt.fetchQuote(probe, tronrail.TRX); err != orderstore.ErrPaymentNotReady || attempts != 3 || time.Since(start) != 0 {
			t.Fatal("owner probe retried")
		}
	})
}

func TestTRXInvoiceRetryAcrossSourceChanges(t *testing.T) {
	for _, mode := range []string{"pause", "replace"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
				defer cancel()
				chain := &workspaceChain{}
				m := &workspaceSources{chains: map[string]*workspaceChain{networksettings.TRON: chain}}
				calls := [2]int{}
				generation := func(n int) *chainGeneration {
					rt := &tronRuntime{src: &mountedTRONSource{}, cfg: TRONRuntimeConfig{TRXIssuance: true}}
					rt.quoteTRX = retryTRXMarket(func(context.Context) (tronquote.Quote, error) {
						calls[n]++
						return tronquote.Quote{}, tronquote.ErrStale
					})
					return &chainGeneration{w: &Workers{tron: rt}, version: int64(n + 1)}
				}
				old := generation(0)
				chain.active.Store(old)
				first := m.tronStore(old, "").Quote
				done := make(chan error, 1)
				start := time.Now()
				go func() { _, err := first(ctx, tronrail.TRX); done <- err }()
				synctest.Wait()
				if !m.trxRetry.Load() || calls != [2]int{1, 0} {
					t.Fatal("no pending retry")
				}
				if mode == "pause" {
					old.paused.Store(true)
				} else {
					next := generation(1)
					chain.active.Store(next)
					if _, err := m.tronStore(next, "").Quote(ctx, tronrail.TRX); err != orderstore.ErrPaymentNotReady || time.Since(start) != 0 || calls[1] != 1 {
						t.Fatal("new source acquired a second retry slot")
					}
				}
				if err := <-done; err != orderstore.ErrPaymentNotReady || calls[0] != 1 || m.trxRetry.Load() {
					t.Fatal("retired generation retried or kept the slot")
				}
				if _, err := first(ctx, tronrail.TRX); err != orderstore.ErrPaymentNotReady || time.Since(start) != 5*time.Second || calls[0] != 2 {
					t.Fatal("old generation scheduled another retry")
				}
			})
		})
	}
}

func TestTRXInvoiceRetryStopsDuringRead(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
				defer cancel()
				calls := 0
				rt := &tronRuntime{src: &mountedTRONSource{}, cfg: TRONRuntimeConfig{TRXIssuance: true}}
				rt.quoteTRX = retryTRXMarket(func(read context.Context) (tronquote.Quote, error) {
					calls++
					if calls == 1 {
						return tronquote.Quote{}, tronquote.ErrStale
					}
					if mode == "cancel" {
						cancel()
					}
					<-read.Done()
					// A late response is unusable even if the transport reports success.
					return tronquote.Quote{RateUSDPerAsset: "0.26", SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now()}, nil
				})
				start := time.Now()
				q, err := rt.store("").Quote(ctx, tronrail.TRX)
				want := 11 * time.Second
				if mode == "cancel" {
					want = 5 * time.Second
				}
				if err != orderstore.ErrPaymentNotReady || q != (orderstore.TRONQuote{}) || calls != 2 || rt.trxRetry.Load() || time.Since(start) != want {
					t.Fatal("late trade, leak or overrun", q, err, calls, time.Since(start))
				}
			})
		})
	}
}
