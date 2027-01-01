package orderhttp

import (
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func TestDemoDisplayUSDTRate(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	fresh := owner.MarketRate{Rate: "0.97", Source: "fixture", Observed: now}
	if got := displayUSDTRate(fresh, now); got != "0.97" {
		t.Fatalf("display rate = %q, want 0.97", got)
	}
	for _, tc := range []struct{ input, want string }{
		{"0.9812345678901234567", ""},
		{"0.9812345678901234560", "0.981234567890123456"},
		{"1000000000000000000000000000000000000", ""},
		{"100000000000000000000000000000000000", "100000000000000000000000000000000000"},
		{"1e999999", ""},
	} {
		sample := fresh
		sample.Rate = tc.input
		if got := displayUSDTRate(sample, now); got != tc.want {
			t.Errorf("display rate for %q = %q, want %q", tc.input, got, tc.want)
		}
	}
	stale := fresh
	stale.Observed = now.Add(-6 * time.Minute)
	for _, price := range []owner.MarketRate{stale, {}, {Rate: "0", Source: fresh.Source, Observed: now}} {
		if got := displayUSDTRate(price, now); got != "" {
			t.Fatalf("unexpected display rate %q for missing, stale, or invalid sample", got)
		}
	}
}
