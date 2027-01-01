package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

type ownerTRONLateFixtureQuote func() tronquote.Quote

func (ownerTRONLateFixtureQuote) Qualify(context.Context) error {
	panic("unexpected market qualification")
}

func (f ownerTRONLateFixtureQuote) Quote(context.Context) (tronquote.Quote, error) {
	return f(), nil
}

func TestTRONOwnerCheckDoesNotReuseReadinessRevokedWhileQuoting(t *testing.T) {
	for _, mode := range []string{"revoked", "late_timeout"} {
		t.Run(mode, func(t *testing.T) {
			parent, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			state := owner.TRONProjectState{CallbackCompatible: true}
			usdtReady := true
			var late context.Context
			var reads, quotes, reasons []string
			rt := &tronRuntime{
				src: &mountedTRONSource{},
				cfg: TRONRuntimeConfig{USDTIssuance: true, TRXIssuance: true},
				quoteUSDT: func(context.Context) (orderstore.TONQuote, error) {
					quotes = append(quotes, tronrail.USDT)
					return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1", ObservedAt: time.Now()}, nil
				},
				quoteTRX: ownerTRONLateFixtureQuote(func() tronquote.Quote {
					quotes = append(quotes, tronrail.TRX)
					// An independent scan revokes only USDT after its quote.
					usdtReady = mode == "late_timeout"
					return tronquote.Quote{RateUSDPerAsset: "0.25", ObservedAt: time.Now()}
				}),
			}
			ready := func(ctx context.Context, method string) (bool, error) {
				reads = append(reads, method)
				if len(reads) <= 2 {
					if ctx != parent {
						t.Fatal("existing initial readiness context changed")
					}
				} else {
					if late == nil {
						deadline, ok := ctx.Deadline()
						if remain := time.Until(deadline); !ok || remain <= 0 || remain > 750*time.Millisecond || ctx == parent {
							t.Fatal("missing short owner-only late readiness deadline")
						}
						late = ctx
					} else if ctx != late {
						t.Fatal("late Ready SELECTs did not share their budget")
					}
					if mode == "late_timeout" && method == tronrail.TRX {
						<-ctx.Done()
						if !errors.Is(ctx.Err(), context.DeadlineExceeded) || parent.Err() != nil {
							t.Fatal("parent context ended instead of the owner-only budget")
						}
						return false, ctx.Err()
					}
				}
				return method != tronrail.USDT || usdtReady, nil
			}
			scan := func(ctx context.Context, method string) *owner.TRONScanStatus {
				if late == nil || ctx != late || len(reads) != 4 || ctx.Err() != nil {
					t.Fatal("late diagnostic did not use the remaining shared budget after both reads")
				}
				reasons = append(reasons, method)
				return &owner.TRONScanStatus{Reason: "history_rechecking"}
			}
			if err := rt.observeOwnerTRONMethods(parent, &state, ready, scan); err != nil {
				t.Fatal(err)
			}
			if !state.USDT.IssuanceEnabled || !state.TRX.IssuanceEnabled ||
				!slices.Equal(reads, []string{tronrail.USDT, tronrail.TRX, tronrail.USDT, tronrail.TRX}) ||
				!slices.Equal(quotes, []string{tronrail.USDT, tronrail.TRX}) {
				t.Fatal("owner Check changed issuance or widened the read/quote scope")
			}
			switch mode {
			case "revoked":
				if state.USDT.ReceivingReady || state.USDT.QuoteReady || state.USDT.Scan == nil ||
					state.USDT.Scan.Reason != "history_rechecking" || !slices.Equal(reasons, []string{tronrail.USDT}) {
					t.Fatal("owner Check retained a revoked USDT receiving/quote verdict")
				}
				if !state.TRX.ReceivingReady || !state.TRX.QuoteReady || state.TRX.Scan != nil {
					t.Fatal("independent TRX readiness did not survive USDT revocation")
				}
			case "late_timeout":
				if !state.USDT.ReceivingReady || !state.USDT.QuoteReady || state.USDT.Scan != nil {
					t.Fatal("late TRX timeout hid an independently revalidated USDT rail")
				}
				if state.TRX.ReceivingReady || state.TRX.QuoteReady || state.TRX.Scan != nil || len(reasons) != 0 {
					t.Fatal("late TRX timeout retained old permission or invented a scanner reason")
				}
			}
		})
	}
}
