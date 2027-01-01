package tonworker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

func TestSavedTONStopNeedsPositiveProviderEvidence(t *testing.T) {
	account, e := tonsource.ParseAddress("0:" + strings.Repeat("1", 64))
	if e != nil {
		t.Fatal(e)
	}
	foreign, e := tonsource.ParseAddress("0:" + strings.Repeat("2", 64))
	if e != nil {
		t.Fatal(e)
	}
	b := tonsource.Boundary{MCSeqno: 1000, Profile: tonsource.ProfileFinalized}
	saved := tonsource.Cursor{LT: 50, Hash: [32]byte{1}}
	actual := tonsource.Cursor{LT: 50, Hash: [32]byte{2}}
	direct := tonsource.Transaction{Account: account, Cursor: actual, MCSeqno: 999, Profile: b.Profile}
	child := direct
	child.Cursor = tonsource.Cursor{LT: 60, Hash: [32]byte{3}}
	child.Prev = actual
	other := direct
	other.Account = foreign
	future := direct
	future.MCSeqno = 1001
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"definitive row", &tonsource.SavedCursorConflict{Expected: saved, Actual: actual, Observed: direct}, true},
		{"definitive predecessor", &tonsource.SavedCursorConflict{Expected: saved, Actual: actual, Observed: child, ViaPredecessor: true}, true},
		{"pruned", tonsource.ErrHistoryGap, false},
		{"bare or malformed contradiction", fmt.Errorf("read: %w", tonsource.ErrHistoryConflict), false},
		{"wrong expected", &tonsource.SavedCursorConflict{Expected: actual, Actual: actual, Observed: direct}, false},
		{"foreign account", &tonsource.SavedCursorConflict{Expected: saved, Actual: actual, Observed: other}, false},
		{"above pinned boundary", &tonsource.SavedCursorConflict{Expected: saved, Actual: actual, Observed: future}, false},
		{"unlinked observation", &tonsource.SavedCursorConflict{Expected: saved, Actual: actual, Observed: child}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, ok := positiveStopConflict(test.err, account, b, saved)
			if ok != test.want {
				t.Fatalf("positive proof=%v want %v", ok, test.want)
			}
		})
	}
}

func TestTONUSDTGetterThrottleDoesNotDisableNativeHistory(t *testing.T) {
	const native, jetton = "native-wallet", "jetton-wallet"
	now := time.Now()
	w := Worker{observed: map[string]time.Time{native: now, jetton: now}, boundUSDT: map[string]tonsource.JettonBinding{jetton: {}}}
	w.applySourceThrottle(&usdtGetterFailure{cause: &tonsource.HTTPError{Status: 429, RetryAfter: 7 * time.Second, HasRetryAfter: true}}, now)
	if !w.retryAt.IsZero() || w.usdtRetryAt.Sub(now) != 7*time.Second || !w.Ready(native) || w.Ready(jetton) {
		t.Fatal("USDT getter restriction contaminated native or ignored Retry-After")
	}
	w.markObserved(jetton, true)
	w.applySourceThrottle(&tonsource.HTTPError{Status: 503}, now)
	if w.retryAt.Sub(now) != 40*time.Second || w.Ready(native) || w.Ready(jetton) {
		t.Fatal("shared source throttle failed to inhibit both TON rails")
	}
}

type discoveryOwnerSelectionProbe struct {
	calls atomic.Int32
	err   error
}

func (p *discoveryOwnerSelectionProbe) Connect(context.Context) (driver.Conn, error) {
	p.calls.Add(1)
	return nil, p.err
}
func (*discoveryOwnerSelectionProbe) Driver() driver.Driver { return nil }

func TestTONDiscoveryHonorsFinancialGetterHold(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault *tonsource.HTTPError
	}{
		{"explicit-429", &tonsource.HTTPError{Status: 429, RetryAfter: time.Minute, HasRetryAfter: true}},
		{"backoff-503", &tonsource.HTTPError{Status: 503}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Stop exactly where ordinary discovery begins owner selection.
			// No external DB or provider connection is made by this test.
			probe := &discoveryOwnerSelectionProbe{err: errors.New("owner selection reached")}
			db := sql.OpenDB(probe)
			defer db.Close()
			now := time.Now()
			w := Worker{
				db: db, discoverUSDT: true, afterLookup: "previous-owner",
				observed: map[string]time.Time{"native": now},
			}
			w.applySourceThrottle(&usdtGetterFailure{cause: tc.fault}, now)
			if err := w.discoverStep(t.Context()); err != nil || probe.calls.Load() != 0 ||
				w.afterLookup != "previous-owner" || !w.nextLookup.IsZero() || !w.Ready("native") || !w.retryAt.IsZero() {
				t.Fatal("getter hold consumed discovery work or blocked native readiness")
			}
			// Reach the existing deadline without a real-time sleep. The very
			// next pass must select an owner; no extra cadence was armed.
			w.usdtRetryAt = time.Now()
			if err := w.discoverStep(t.Context()); !errors.Is(err, probe.err) || probe.calls.Load() != 1 {
				t.Fatalf("discovery did not resume ordinary owner selection: %v", err)
			}
		})
	}
}
