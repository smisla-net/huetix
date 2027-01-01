package fiatamount

import (
	"errors"
	"strings"
	"testing"
)

func fixturePair(t *testing.T, fiat Currency) Pair {
	t.Helper()
	pair, err := BSCUSDTPair(fiat)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func fixtureAmount(t *testing.T, fiat Currency, v string) Amount {
	t.Helper()
	a, err := ParseAmount(fiat, v)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestParseFixedFiatMajorToMinor(t *testing.T) {
	for _, arm := range []struct {
		input, minor, decimal string
	}{
		{"0.01", "1", "0.01"},
		{"1", "100", "1.00"},
		{"1.2", "120", "1.20"},
		{"1.20", "120", "1.20"},
		{"1000.01", "100001", "1000.01"},
	} {
		a := fixtureAmount(t, RUB, arm.input)
		if a.Currency() != RUB || a.Minor() != arm.minor || a.Decimal() != arm.decimal {
			t.Errorf("input %q = %+v, want RUB %s/%s", arm.input, a, arm.minor, arm.decimal)
		}
	}
	usd := fixtureAmount(t, USD, "123.45")
	rub := fixtureAmount(t, RUB, "123.45")
	if usd == rub || usd.Minor() != rub.Minor() {
		t.Fatal("fiat identity collapsed or minor units drifted")
	}
	for _, code := range []Currency{"", "rub", "EUR", "CNY", "JPY"} {
		if _, err := ParseAmount(code, "1"); !errors.Is(err, ErrUnsupportedPair) {
			t.Errorf("currency %q was not refused: %v", code, err)
		}
	}
	for _, s := range []string{"", "0", "0.00", "+1.00", "-1", "01", "1.", ".1", "0.001", "1e3", "1,00", " 1", "1 ", "１", strings.Repeat("9", 30)} {
		if _, err := ParseAmount(RUB, s); !errors.Is(err, ErrInvalidAmount) {
			t.Errorf("input %q was not refused: %v", s, err)
		}
	}
}

func TestRUBFixedQuoteAndCollisionCandidateStayExact(t *testing.T) {
	p := Policy{MinFiatMinor: "100", MaxFiatMinor: "100000", MinFiatPerAsset: "100", MaxFiatPerAsset: "125", MaxAdjustmentCents: 100}
	pair := fixturePair(t, RUB)
	a := fixtureAmount(t, RUB, "1000.00")
	for _, tc := range []struct{ rate, rateField, base, step0, step1 string }{
		{"100.00", "100.00", "10.00", "10000000000000000000", "10010000000000000000"},
		{"125", "125", "8.00", "8000000000000000000", "8010000000000000000"},
	} {
		q, err := Calculate(a, RateInput{Pair: pair, FiatPerAsset: tc.rate}, p)
		if err != nil || q.Fiat() != a || q.AppliedRate() != tc.rateField || q.BaseAsset() != tc.base || q.AdjustmentCap() != 100 {
			t.Fatalf("quote %s: %+v %v", tc.rate, q, err)
		}
		first, err := q.Candidate(0)
		if err != nil || first != (Candidate{tc.base, "0.00", tc.base, tc.step0}) {
			t.Fatalf("step zero: %+v %v", first, err)
		}
		next, err := q.Candidate(1)
		if err != nil || next.BaseAsset != first.BaseAsset || next.AdjustmentAsset != "0.01" || next.PayableRaw != tc.step1 {
			t.Fatalf("next proposed candidate: %+v %v", next, err)
		}
		last, err := q.Candidate(100)
		if err != nil || last.AdjustmentAsset != "1.00" {
			t.Fatalf("last proposed candidate: %+v %v", last, err)
		}
		if _, err := q.Candidate(101); !errors.Is(err, ErrAdjustment) {
			t.Fatalf("unapproved adjustment: %v", err)
		}
	}
}

func TestSingleRoundAtExactHalfAndBothSides(t *testing.T) {
	p := Policy{MinFiatMinor: "100", MaxFiatMinor: "100", MinFiatPerAsset: "1", MaxFiatPerAsset: "400", MaxAdjustmentCents: 0}
	pair, amount := fixturePair(t, RUB), fixtureAmount(t, RUB, "1")
	for _, tc := range []struct {
		rate, base, raw string
		err             error
	}{
		{"7.99999999999999999999999999999999999", "0.13", "130000000000000000", nil},
		{"8", "0.13", "130000000000000000", nil},
		{"8.00000000000000000000000000000000001", "0.12", "120000000000000000", nil},
		{"200", "0.01", "10000000000000000", nil},
		{"200.000000000000000001", "", "", ErrBelowQuantum},
	} {
		q, err := Calculate(amount, RateInput{Pair: pair, FiatPerAsset: tc.rate}, p)
		if !errors.Is(err, tc.err) || q.BaseAsset() != tc.base {
			t.Fatalf("rate %s: %+v %v instead of %s/%v", tc.rate, q, err, tc.base, tc.err)
		}
		if err == nil {
			got, err := q.Candidate(0)
			if err != nil || got.PayableRaw != tc.raw {
				t.Fatalf("atomic rate %s: %+v %v", tc.rate, got, err)
			}
			if _, err := q.Candidate(1); !errors.Is(err, ErrAdjustment) {
				t.Fatalf("zero cap permits adjustment: %v", err)
			}
		}
	}
}

func TestInvalidPairPolicyRateAndAtomicOverflow(t *testing.T) {
	a := fixtureAmount(t, RUB, "99")
	pair := fixturePair(t, RUB)
	p := Policy{MinFiatMinor: "1", MaxFiatMinor: "10000", MinFiatPerAsset: "1", MaxFiatPerAsset: "500"}
	for _, change := range []func(*Pair){
		func(q *Pair) { q.Fiat = USD },
		func(q *Pair) { q.Method = "usdt.erc20" },
		func(q *Pair) { q.ChainID = 1 },
		func(q *Pair) { q.TokenContract = "0x" + strings.Repeat("a", 40) },
		func(q *Pair) { q.AssetDecimals = 6 },
		func(q *Pair) { q.Direction = "asset_per_fiat" },
	} {
		wrong := pair
		change(&wrong)
		if _, err := Calculate(a, RateInput{wrong, "2"}, p); !errors.Is(err, ErrUnsupportedPair) {
			t.Fatalf("accepted wrong pair %+v: %v", wrong, err)
		}
	}
	for _, invalid := range []string{"", "0", "-2", "2e2", "002", "1/2", "NaN", "1.0.0", "0." + strings.Repeat("0", 64) + "1"} {
		if _, err := Calculate(a, RateInput{pair, invalid}, p); !errors.Is(err, ErrInvalidRate) {
			t.Errorf("unqualified decimal %q was not refused: %v", invalid, err)
		}
	}
	for _, outside := range []string{"0.9999999999999999999", "500.0000000000000000001"} {
		if _, err := Calculate(a, RateInput{pair, outside}, p); !errors.Is(err, ErrRateBounds) {
			t.Errorf("out-of-policy rate %q was not refused: %v", outside, err)
		}
	}
	if _, err := Calculate(fixtureAmount(t, RUB, "100.01"), RateInput{pair, "2"}, p); !errors.Is(err, ErrAmountBounds) {
		t.Fatalf("out-of-policy amount: %v", err)
	}
	for _, change := range []func(*Policy){
		func(q *Policy) { q.MinFiatMinor = "" },
		func(q *Policy) { q.MinFiatMinor = "10001" },
		func(q *Policy) { q.MinFiatPerAsset = "0" },
		func(q *Policy) { q.MinFiatPerAsset = "501" },
		func(q *Policy) { q.MaxAdjustmentCents = 101 },
	} {
		wrong := p
		change(&wrong)
		if _, err := Calculate(a, RateInput{pair, "2"}, wrong); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("accepted missing/invalid policy %+v: %v", wrong, err)
		}
	}
	tiny := "0." + strings.Repeat("0", 62) + "1"
	unbounded := Policy{MinFiatMinor: "1", MaxFiatMinor: "10000", MinFiatPerAsset: tiny, MaxFiatPerAsset: "1"}
	if _, err := Calculate(a, RateInput{pair, tiny}, unbounded); !errors.Is(err, ErrAtomicOverflow) {
		t.Fatalf("accepted conversion wider than uint256: %v", err)
	}
	if _, err := (Quote{}).Candidate(0); !errors.Is(err, ErrAdjustment) {
		t.Fatalf("zero quote cannot propose a reservation: %v", err)
	}
}
