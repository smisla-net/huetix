package gateway

import (
	"testing"
	"time"
)

func TestNativeBuyerPreviewRollingBudget(t *testing.T) {
	s := nativeBuyerPass{}
	now := time.Now()
	for range 40 {
		if !s.budget(now) {
			t.Fatal("early limit")
		}
		s.debits = append(s.debits, now)
	}
	for _, d := range []time.Duration{0, time.Second, 9 * time.Minute, 10*time.Minute - time.Nanosecond} {
		if s.budget(now.Add(d)) {
			t.Fatal("throttle reopened too early", d)
		}
	}
	if !s.budget(now.Add(10*time.Minute)) || len(s.debits) != 0 {
		t.Fatal("budget did not recover")
	}
}

func TestNativePreviewClockAndSkippedTicks(t *testing.T) {
	// Repeated/slow ticks can't turn a gap into a positive. A skipped preview
	// block remains unknown: only reading BuyerBlock can produce a match.
	for _, tc := range []struct{ last, fence, final, head, want int64 }{
		{0, 100, 100, 109, 108}, {108, 100, 100, 109, 109}, {109, 100, 100, 109, 110},
		{109, 100, 100, 111, 110}, {109, 100, 100, 140, 137}, {109, 138, 100, 140, 139},
		{109, 100, 139, 140, 140}, {109, 100, 140, 140, 141}, {189, 100, 100, 140, 139},
	} {
		if n := nextNativeBuyerHeight(tc.last, tc.fence, tc.final, tc.head); n != tc.want {
			t.Fatalf("%+v: %d", tc, n)
		}
	}
}
