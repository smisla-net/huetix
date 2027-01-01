package bnbstore_test

import (
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

var amountNow = time.Date(2026, 12, 4, 5, 15, 0, 0, time.UTC)

func quoteBNB(rate string) bnbstore.NativeQuote {
	return bnbstore.NativeQuote{
		Method: "bsc.bnb", RateUSDPerAsset: rate, SourceVersion: "kraken-spot-bnb-usd-v1",
		ObservedAt: amountNow.Add(-30 * time.Second),
	}
}

func planFor(t *testing.T, price, rate string) bnbstore.NativeAmountPlan {
	t.Helper()
	p, err := bnbstore.PlanBNBAmounts(price, quoteBNB(rate), amountNow)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBNBOneCentFixtureAndExactUint256Boundary(t *testing.T) {
	p := planFor(t, "0.01", "600.00000000000000000000")
	a := p.Candidates()
	wantTerms := bnbstore.NativeTerms{PriceUSD: "0.01", RateUSDPerBNB: "600.00000000000000000000",
		QuoteSourceVersion: "kraken-spot-bnb-usd-v1", AmountPolicy: "bsc-bnb-rounded-up-reserve-v1",
		QuoteObservedAt: amountNow.Add(-30 * time.Second)}
	if p.Terms() != wantTerms || len(a) != 101 {
		t.Fatalf("unexpected frozen terms/candidates: %+v %d", p.Terms(), len(a))
	}
	if want := (bnbstore.NativeAmount{BaseBNB: "0.00001667", AdjustmentBNB: "0", PayableBNB: "0.00001667",
		BaseWei: "16670000000000", AdjustmentWei: "0", PayableWei: "16670000000000"}); a[0] != want {
		t.Fatalf("one-cent base = %+v, want %+v", a[0], want)
	}
	if last := a[len(a)-1]; last.PayableBNB != "0.00001767" || last.AdjustmentBNB != "0.000001" ||
		last.PayableWei != "17670000000000" || last.AdjustmentWei != "1000000000000" {
		t.Fatalf("wrong upper candidate %+v", last)
	}
	a[0].PayableWei = "1"
	if p.Candidates()[0].PayableWei != "16670000000000" {
		t.Fatal("a caller changed the previously calculated plan")
	}
	// A syntactically valid rate can imply more than uint256 wei. Decline
	// rather than overflowing or promising an arbitrary smaller amount.
	if _, err := bnbstore.PlanBNBAmounts("10", quoteBNB("0."+strings.Repeat("0", 61)+"1"), amountNow); !errors.Is(err, bnbstore.ErrNativeCapacity) {
		t.Fatalf("overflow did not close issuance: %v", err)
	}
}

func TestNativeUpliftCanLimitCandidatesOrRejectTheBase(t *testing.T) {
	// Ten percent limits the first case, one absolute cent the second,
	// where both independently leave exactly 51 eligible slots.
	for _, tc := range []struct {
		price, rate, first, last string
	}{
		{"0.01", "2000", "0.000005", "0.0000055"},
		{"1.00", "20000", "0.00005", "0.0000505"},
	} {
		p := planFor(t, tc.price, tc.rate)
		all := p.Candidates()
		if len(all) != 51 || all[0].PayableBNB != tc.first || all[50].PayableBNB != tc.last {
			t.Fatalf("incorrect bounded candidates at %s @ %s: %+v", tc.price, tc.rate, all)
		}
	}
	if a := planFor(t, "1.00", "100000000").Candidates(); len(a) != 1 || a[0].PayableWei != "10000000000" {
		t.Fatalf("one-unit exact base: %+v", a)
	}
	if _, err := bnbstore.PlanBNBAmounts("0.01", quoteBNB("1000000000"), amountNow); !errors.Is(err, bnbstore.ErrNativeCapacity) {
		t.Fatalf("base above maximum USD uplift did not fail: %v", err)
	}
}

func TestBNBCandidateValueAndWeiInvariants(t *testing.T) {
	rat := func(s string) *big.Rat {
		t.Helper()
		n, ok := new(big.Rat).SetString(s)
		if !ok {
			t.Fatalf("bad decimal %s", s)
		}
		return n
	}
	unit := big.NewInt(10000000000)
	fullScale := big.NewRat(1000000000000000000, 1)
	for _, price := range []string{"0.01", "0.10", "1", "800.00", "994438264.99"} {
		for _, rate := range []string{"0.001", "0.99999", "675.149999999999999", "1000.123", "19999.999", "1000000"} {
			p := planFor(t, price, rate)
			usd, rateR := rat(price), rat(rate)
			maxExtra := new(big.Rat).Quo(usd, big.NewRat(10, 1))
			if maxExtra.Cmp(big.NewRat(1, 100)) > 0 {
				maxExtra.SetFrac64(1, 100)
			}
			all := p.Candidates()
			if len(all) == 0 || len(all) > 101 {
				t.Fatalf("price %s rate %s: candidate count %d", price, rate, len(all))
			}
			var prior *big.Int
			for _, a := range all {
				raw, ok := new(big.Int).SetString(a.PayableWei, 10)
				if !ok || raw.Sign() <= 0 || raw.BitLen() > 256 || new(big.Int).Rem(raw, unit).Sign() != 0 {
					t.Fatalf("not a positive uint256 raw quantum: %+v", a)
				}
				exactRaw := new(big.Rat).Mul(rat(a.PayableBNB), fullScale)
				if exactRaw.Cmp(new(big.Rat).SetInt(raw)) != 0 {
					t.Fatalf("display and raw differ: %+v", a)
				}
				gross := new(big.Rat).Mul(rat(a.PayableBNB), rateR)
				delta := new(big.Rat).Sub(gross, usd)
				if delta.Sign() < 0 || delta.Cmp(maxExtra) > 0 {
					t.Fatalf("price %s rate %s: out-of-bound uplift %s (%+v)", price, rate, delta, a)
				}
				if prior != nil && new(big.Int).Sub(raw, prior).Cmp(unit) != 0 {
					t.Fatalf("non-unique or skipped candidate %s after %s", raw, prior)
				}
				if prior == nil {
					before := new(big.Rat).Sub(gross, new(big.Rat).Mul(rateR, big.NewRat(1, 100000000)))
					if before.Cmp(usd) >= 0 {
						t.Fatal("base was not the smallest non-undercharging amount")
					}
				}
				prior = raw
			}
		}
	}
}

func TestBNBRejectsMalformedOrUnqualifiedQuoteAndPrice(t *testing.T) {
	for _, price := range []string{"", "0", "0.0", "0.001", "1.001", ".01", "1.", "01.00", "-1", "1e1",
		"1 ", strings.Repeat("9", 32)} {
		if _, err := bnbstore.PlanBNBAmounts(price, quoteBNB("600"), amountNow); !errors.Is(err, bnbstore.ErrNativePrice) {
			t.Fatalf("malformed/unsupported input price %q: %v", price, err)
		}
	}
	for _, rate := range []string{"", "0", "1e1", "1.", ".1", "-1", "01", "1,00", " 600", strings.Repeat("1", 65)} {
		if _, err := bnbstore.PlanBNBAmounts("1", quoteBNB(rate), amountNow); !errors.Is(err, bnbstore.ErrNativeQuote) {
			t.Fatalf("malformed quote rate %q: %v", rate, err)
		}
	}
	for _, change := range []func(*bnbstore.NativeQuote){
		func(q *bnbstore.NativeQuote) { q.Method = "usdc.bep20" },
		func(q *bnbstore.NativeQuote) { q.SourceVersion = "unspecified-spot" },
		func(q *bnbstore.NativeQuote) { q.ObservedAt = time.Time{} },
		func(q *bnbstore.NativeQuote) { q.ObservedAt = amountNow.Add(-5*time.Minute - time.Nanosecond) },
		func(q *bnbstore.NativeQuote) { q.ObservedAt = amountNow.Add(time.Nanosecond) },
		func(q *bnbstore.NativeQuote) { q.ObservedAt = amountNow.In(time.FixedZone("not UTC", 3600)) },
	} {
		q := quoteBNB("600")
		change(&q)
		if _, err := bnbstore.PlanBNBAmounts("1", q, amountNow); !errors.Is(err, bnbstore.ErrNativeQuote) {
			t.Fatalf("bad quote coordinates accepted: %+v: %v", q, err)
		}
	}
	q := quoteBNB("600")
	q.ObservedAt = amountNow.Add(-5 * time.Minute)
	if p, err := bnbstore.PlanBNBAmounts("1", q, amountNow); err != nil || p.Terms().PriceUSD != "1.00" || p.Terms().QuoteObservedAt != q.ObservedAt {
		t.Fatalf("exact cutoff/cents normalization: %+v %v", p, err)
	}
}

func TestBNBReservationPlanningHasNativeScopeAndNoOverCapFallback(t *testing.T) {
	p := planFor(t, "0.01", "2000")
	a := p.Candidates()
	watchA := bnbstore.Watch{ProjectID: projectA, Recipient: addressA, StartHeight: 101, StartParentHash: hash(100)}
	watchB := bnbstore.Watch{ProjectID: projectB, Recipient: addressB, StartHeight: 101, StartParentHash: hash(100)}
	key := func(chain uint64, method, recipient, wei string) bnbstore.NativeReservationKey {
		return bnbstore.NativeReservationKey{ChainID: chain, Method: method, Recipient: recipient, PayableWei: wei}
	}
	occupied := map[bnbstore.NativeReservationKey]struct{}{
		key(56, "usdc.bep20", addressA, a[0].PayableWei): {},
		key(56, "usdt.bep20", addressA, a[0].PayableWei): {},
		key(1, "bsc.bnb", addressA, a[1].PayableWei):     {},
		key(56, "bsc.bnb", addressB, a[1].PayableWei):    {},
	}
	original, err := p.FirstAvailable(watchA, occupied)
	if err != nil || original.Watch != watchA || original.Terms != p.Terms() ||
		original.Amount != a[0] || original.Key != key(56, "bsc.bnb", addressA, a[0].PayableWei) {
		t.Fatalf("other asset/coordinate interfered: %+v %v", original, err)
	}

	occupied[original.Key] = struct{}{}
	next, err := p.FirstAvailable(watchA, occupied)
	if err != nil || next.Amount != a[1] {
		t.Fatalf("exact collision did not bump one quantum: %+v %v", next, err)
	}
	other, err := p.FirstAvailable(watchB, occupied)
	if err != nil || other.Amount != a[0] || other.Watch.ProjectID != projectB {
		t.Fatalf("project B not independently planned: %+v %v", other, err)
	}
	for _, c := range a {
		occupied[key(56, "bsc.bnb", addressA, c.PayableWei)] = struct{}{}
	}
	if got, err := p.FirstAvailable(watchA, occupied); !errors.Is(err, bnbstore.ErrNativeCapacity) || got != (bnbstore.NativeReservationProposal{}) {
		t.Fatalf("returned a fallback outside the amount policy: %+v %v", got, err)
	}

	watchA.StartParentHash = ""
	if got, err := p.FirstAvailable(watchA, nil); !errors.Is(err, bnbstore.ErrInvalid) || got != (bnbstore.NativeReservationProposal{}) {
		t.Fatalf("planning before watch initialization: %+v %v", got, err)
	}
}
