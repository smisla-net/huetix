package orderstore

import (
	"errors"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

func TestCommonManualFiatIntentCanonicalAndRailScoped(t *testing.T) {
	const method = fiatamount.BSCUSDTMethod
	a, err := ParseManualFiatIntentV2("same-ref", method, "UAH", "10.4")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseManualFiatIntentV2("same-ref", method, "UAH", "10.40")
	if err != nil || a.Original().Currency() != b.Original().Currency() || a.Original().Scale() != 2 ||
		a.Original().Minor() != "1040" || a.Original().Minor() != b.Original().Minor() {
		t.Fatal("equivalent canonical price changed")
	}
	for _, x := range []struct{ method, currency, amount string }{
		{method, "JPY", "12.0"}, {method, "KWD", "1.0010"}, {method, "uah", "10.40"}, {method, "XXX", "1.20"},
		{"usdt.erc20", "UAH", "10.40"}, {method, "USD", "1e1"}, {method, "UAH", "0.00"},
	} {
		if _, err := ParseManualFiatIntentV2("same-ref", x.method, x.currency, x.amount); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid create intent admitted: %+v", x)
		}
	}
}

func TestCommonManualFiatPlannerUsesSharedExactSlotAndExclusiveWindow(t *testing.T) {
	start := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	now := start.Add(3*time.Second + 101234*time.Microsecond)
	intent, err := ParseManualFiatIntentV2("one-slot", fiatamount.BSCUSDTMethod, "JPY", "1999")
	if err != nil {
		t.Fatal(err)
	}
	pair := intent.Pair()
	rule := fiatorder.ManualRuleV2{
		Pair: fiatorder.PairV1{Currency: pair.Fiat, Method: pair.Method, ChainID: pair.ChainID, TokenContract: pair.TokenContract,
			Decimals: pair.AssetDecimals, Direction: pair.Direction},
		ProjectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ActorID: "operator-fixture", GlobalRevision: "global.1",
		ProjectRevision: "project.1", PolicyRevision: "amount.1", FiatPerAsset: "200",
		RecordedAt: start.Add(-time.Second), StartsAt: start, ExpiresAt: start.Add(time.Hour),
		Bounds: fiatorder.ManualBoundsV2{MinFiatMinor: "100", MaxFiatMinor: "1000000",
			MinFiatPerAsset: "100", MaxFiatPerAsset: "300", MaxAdjustmentCents: 2},
	}
	choose := func(created time.Time, base string) (int64, error) {
		if !created.Equal(now.Truncate(time.Second)) || base != "10.00" {
			t.Fatalf("inexact allocation inputs: %s %s", created, base)
		}
		return 2, nil
	}
	result, err := planCommonManualAllocation(intent, rule, now, choose)
	if err != nil {
		t.Fatal(err)
	}
	if result.terms.Allocation.PayableAsset != "10.02" || result.terms.Allocation.PayableRaw != "10020000000000000000" ||
		result.terms.Original.Decimal != "1999" || result.terms.Original.Scale != 0 || !sameCommonManualTerms(result.encoded, string(result.encoded)) {
		t.Fatal("terms and shared reservation diverged")
	}
	if _, err := planCommonManualAllocation(intent, rule, now, func(time.Time, string) (int64, error) {
		return 3, nil
	}); !errors.Is(err, ErrAmountCapacity) {
		t.Fatalf("rule overrun: %v", err)
	}
	for _, invalid := range []time.Time{rule.StartsAt.Add(-time.Microsecond), rule.ExpiresAt} {
		if _, err := planCommonManualAllocation(intent, rule, invalid, func(time.Time, string) (int64, error) {
			t.Fatal("out-of-window rule reached allocation")
			return 0, nil
		}); !errors.Is(err, ErrPaymentNotReady) {
			t.Fatalf("out-of-window result: %v", err)
		}
	}
}
