package gateway

import (
	"context"
	"maps"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
	"github.com/shopspring/decimal"
)

func marketMissingTRX() *workspaceMarketSnapshot {
	return &workspaceMarketSnapshot{
		until:    time.Now().Add(time.Minute),
		fiat:     map[string]decimal.Decimal{"EUR": decimal.New(8, -1), "CNY": decimal.New(7, 0)},
		rates:    map[string]owner.MarketRate{"bitcoin.btc": {Rate: "50000", Source: "fixture", Observed: time.Now()}},
		trxAfter: time.Now().Add(workspaceTRXCooldown),
	}
}

func TestWorkspaceTRXEstimateSharesRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := marketMissingTRX()
		until := s.until
		old := s.current()
		before := maps.Clone(old)
		var calls atomic.Int32
		resume := make(chan struct{})
		trade := time.Now().Add(-time.Second)
		fetch := func(ctx context.Context) (tronquote.Quote, error) {
			calls.Add(1)
			<-resume
			return tronquote.Quote{RateUSDPerAsset: "0.25", SourceVersion: tronquote.SourceVersion, ObservedAt: trade}, nil
		}
		ctx := context.Background()
		noRead := func(parent context.Context, method, code string) {
			t.Helper()
			if got := s.invoiceRates(parent, method, code, fetch); !maps.Equal(got, before) {
				t.Fatal("unexpected estimate before recovery")
			}
		}
		noRead(ctx, "tron.trx", "EUR")
		time.Sleep(10 * time.Second)
		noRead(ctx, "tron.trx", "USD")
		noRead(ctx, "usdt.trc20", "EUR")
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if s.invoiceRates(cancelled, "tron.trx", "EUR", fetch) != nil {
			t.Fatal("accepted cancelled estimate")
		}
		const readers = 24
		result := make(chan map[string]owner.MarketRate, readers)
		for i := range readers {
			go func() { result <- s.invoiceRates(ctx, "tron.trx", []string{"EUR", "CNY"}[i%2], fetch) }()
		}
		synctest.Wait()
		if len(result) != 0 || calls.Load() != 1 || !maps.Equal(s.current(), before) {
			t.Fatal("recovery failed to isolate display reads or coalesce estimates")
		}
		noRead(ctx, "usdt.ton", "CNY")
		short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
		defer stop()
		if s.invoiceRates(short, "tron.trx", "EUR", fetch) != nil {
			t.Fatal("cancelled waiter used market")
		}
		if short.Err() == nil {
			t.Fatal("waiter did not observe cancellation")
		}
		close(resume)
		want := maps.Clone(before)
		for _, suffix := range []string{"", "@kraken"} {
			want["tron.trx"+suffix] = owner.MarketRate{Rate: "0.25", Source: tronquote.SourceVersion, Observed: trade}
			for code, rate := range map[string]string{"EUR": "0.2", "CNY": "1.75"} {
				want["tron.trx/"+code+suffix] = owner.MarketRate{Rate: rate, Source: tronquote.SourceVersion + "/" + workspaceFiatSource, Observed: trade}
			}
		}
		for range readers {
			if !maps.Equal(<-result, want) {
				t.Fatal("missing, changed or inconsistent rate")
			}
		}
		time.Sleep(20 * time.Second)
		if !maps.Equal(s.invoiceRates(ctx, "tron.trx", "EUR", fetch), want) || calls.Load() != 1 || !maps.Equal(old, before) || s.until != until {
			t.Fatal("changed prior snapshot, extended expiry or repeated a successful read")
		}
	})
}

func TestWorkspaceTRXEstimateRepeatsOnlyStale(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := marketMissingTRX()
		s.fiat = nil
		ctx := context.Background()
		calls := 0
		read := func() map[string]owner.MarketRate {
			return s.invoiceRates(ctx, "tron.trx", "EUR", func(context.Context) (tronquote.Quote, error) {
				calls++
				if calls == 1 {
					return tronquote.Quote{}, tronquote.ErrStale
				}
				return tronquote.Quote{RateUSDPerAsset: "0.23", SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now()}, nil
			})
		}
		time.Sleep(10 * time.Second)
		read()
		time.Sleep(10*time.Second - time.Nanosecond)
		for range 12 {
			if len(read()) != 1 || calls != 1 {
				t.Fatal("stale trade bypassed cooldown")
			}
		}
		time.Sleep(time.Nanosecond)
		if got := read(); calls != 2 || len(got) != 3 || got["tron.trx"].Rate != "0.23" || got["tron.trx/EUR"].Rate != "" {
			t.Fatal("must not invent a missing FX rate")
		}
	})
}

func TestWorkspaceTRXEstimateRejectsUnusableRead(t *testing.T) {
	for _, reason := range []string{"initial-unavailable", "unavailable", "unqualified", "evidence", "future", "old", "zero", "other", "timeout", "expiry"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := marketMissingTRX()
				if reason == "initial-unavailable" {
					s.trxAfter = time.Time{}
				}
				time.Sleep(10 * time.Second)
				if reason == "expiry" {
					time.Sleep(49 * time.Second)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				calls := 0
				fetch := func(read context.Context) (tronquote.Quote, error) {
					calls++
					q := tronquote.Quote{RateUSDPerAsset: "0.25", SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now()}
					switch reason {
					case "unavailable":
						return q, tronquote.ErrUnavailable
					case "unqualified":
						return q, tronquote.ErrUnqualified
					case "evidence":
						return q, tronquote.ErrEvidence
					case "other":
						q.SourceVersion = "wrong"
					case "zero":
						q.RateUSDPerAsset = "0"
					case "future":
						q.ObservedAt = q.ObservedAt.Add(5*time.Second + 1)
					case "old":
						q.ObservedAt = q.ObservedAt.Add(-time.Minute - 1)
					case "timeout", "expiry":
						want := 4 * time.Second
						if reason == "expiry" {
							want = time.Second
						}
						<-read.Done()
						if time.Since(q.ObservedAt) != want {
							t.Fatal("read outlived its budget")
						}
					}
					return q, nil
				}
				want := 1
				if reason == "initial-unavailable" {
					want = 0
				}
				if got := s.invoiceRates(ctx, "tron.trx", "EUR", fetch); (reason == "expiry") != (got == nil) || len(got) > 1 || calls != want || s.trxPending != nil {
					t.Fatal("accepted invalid quote or left pending read")
				}
				time.Sleep(15 * time.Second)
				s.invoiceRates(ctx, "tron.trx", "EUR", fetch)
				if calls != want || len(s.current()) != 1 {
					t.Fatal("retried terminal failure")
				}
			})
		})
	}
}

func TestWorkspaceTRXEstimateCancelledLeader(t *testing.T) {
	for _, phase := range []string{"transport", "response"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := marketMissingTRX()
				time.Sleep(10 * time.Second)
				parent := context.Background()
				ctx, cancel := context.WithCancel(parent)
				defer cancel()
				busy := make(chan struct{})
				var calls atomic.Int32
				fetch := func(read context.Context) (tronquote.Quote, error) {
					if calls.Add(1) == 1 {
						close(busy)
						<-read.Done()
						if phase == "transport" {
							return tronquote.Quote{}, tronquote.ErrUnavailable
						}
					}
					return tronquote.Quote{RateUSDPerAsset: "0.25", SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now()}, nil
				}
				done := make(chan map[string]owner.MarketRate, 1)
				go func() { done <- s.invoiceRates(ctx, "tron.trx", "EUR", fetch) }()
				<-busy
				cancel()
				if <-done != nil {
					t.Fatal("cancelled leader returned data")
				}
				if len(s.invoiceRates(parent, "tron.trx", "EUR", fetch)) != 1 || calls.Load() != 1 {
					t.Fatal("cancel bypassed cooldown")
				}
				time.Sleep(workspaceTRXCooldown)
				if s.invoiceRates(parent, "tron.trx", "EUR", fetch)["tron.trx/EUR"].Rate != "0.2" || calls.Load() != 2 {
					t.Fatal("cancel disabled future estimates")
				}
			})
		})
	}
}

func TestWorkspaceTRXEstimateExpiredWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := marketMissingTRX()
		time.Sleep(59 * time.Second)
		s.trxPending = make(chan struct{})
		result := make(chan map[string]owner.MarketRate, 1)
		go func() { result <- s.invoiceRates(context.Background(), "tron.trx", "EUR", nil) }()
		synctest.Wait()
		time.Sleep(time.Second)
		close(s.trxPending)
		if <-result != nil {
			t.Fatal("a delayed waiter reused an expired snapshot")
		}
	})
}
