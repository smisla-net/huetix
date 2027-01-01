package owner

import (
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

func TestManualFiatOwnerTermsMatchOrdinaryIssuerValues(t *testing.T) {
	start := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		currency       fiatamount.Currency
		rate, minMinor string
	}{
		{"JPY", "160", "1"},
		{"UAH", "40.00", "20"},
		{"KWD", "0.320", "2"},
	} {
		t.Run(string(tc.currency), func(t *testing.T) {
			terms := manualFiatOwnerTerms{
				FiatPerUSDT: tc.rate, RecordedAt: start.Add(-time.Hour),
				StartsAt: start, ExpiresAt: start.Add(time.Hour),
				MinFiatMinor: tc.minMinor, MaxFiatMinor: "5000",
				MinFiatPerUSDT: "0.001", MaxFiatPerUSDT: "5000", MaxAdjustmentCents: 2,
			}
			if !terms.valid(tc.currency) || terms.FiatPerUSDT != tc.rate {
				t.Fatal("exact saved manual terms refused or rewritten")
			}
			for _, mutate := range []func(*manualFiatOwnerTerms){
				func(x *manualFiatOwnerTerms) { x.MinFiatPerUSDT = "6000" },
				func(x *manualFiatOwnerTerms) { x.MaxFiatPerUSDT = "0.1" },
				func(x *manualFiatOwnerTerms) { x.MinFiatMinor = "6000" },
				func(x *manualFiatOwnerTerms) { x.StartsAt = x.StartsAt.Add(time.Nanosecond) },
				func(x *manualFiatOwnerTerms) { x.MaxAdjustmentCents = 65536 },
				func(x *manualFiatOwnerTerms) { x.MaxAdjustmentCents = -1 },
			} {
				bad := terms
				mutate(&bad)
				if bad.valid(tc.currency) {
					t.Fatal("projection described an unusable saved rule as valid")
				}
			}
		})
	}
	// A well-shaped rule and ordered bounds are not enough when the minimum
	// cannot produce the smallest usable USDT quantum in the ordinary issuer.
	tooSmall := manualFiatOwnerTerms{
		FiatPerUSDT: "40.00", RecordedAt: start, StartsAt: start, ExpiresAt: start.Add(time.Hour),
		MinFiatMinor: "1", MaxFiatMinor: "5000",
		MinFiatPerUSDT: "0.001", MaxFiatPerUSDT: "5000", MaxAdjustmentCents: 2,
	}
	if tooSmall.valid("UAH") || tooSmall.valid("ZZZ") {
		t.Fatal("sub-quantum or unsupported policy passed the owner view")
	}
}
