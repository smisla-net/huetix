package fiatorder

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

func manualNowV2() time.Time {
	return time.Date(2026, 12, 9, 12, 15, 0, 123000, time.UTC)
}

func makeManualCaseV2(t *testing.T, c fiatamount.Currency, decimal, rate string) (fiatamount.ManualAmountV2, ManualRuleV2) {
	t.Helper()
	m, err := fiatamount.ParseManualAmountV2(c, decimal)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ManualPairV2(c)
	if err != nil {
		t.Fatal(err)
	}
	now := manualNowV2()
	return m, ManualRuleV2{
		Pair: p, ProjectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		GlobalRevision: "g-2", ProjectRevision: "p-3", ActorID: "fixture-owner", PolicyRevision: "amount-v2",
		FiatPerAsset: rate, RecordedAt: now.Add(-time.Minute), StartsAt: now, ExpiresAt: now.Add(time.Hour),
		Bounds: ManualBoundsV2{
			MinFiatMinor: m.Minor(), MaxFiatMinor: m.Minor(),
			MinFiatPerAsset: rate, MaxFiatPerAsset: rate, MaxAdjustmentCents: fiatamount.ManualMaxAdjustmentV2,
		},
	}
}

func manualTermsWireV2(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestManualV2AllThirtyCurrenciesShareTheSameMoneyTerms(t *testing.T) {
	// Independent roster oracle from SIX List One's ISO minor units. The
	// currencies are a selected product table, not every special ISO code.
	want := map[fiatamount.Currency]uint8{}
	for scale, codes := range []string{
		"JPY KRW VND CLP", "",
		"USD EUR CHF GBP CNY RUB UAH BYN KZT PLN CZK NOK SEK DKK AUD CAD NZD SGD HKD INR TRY AED SAR",
		"KWD BHD OMR",
	} {
		for _, s := range strings.Fields(codes) {
			want[fiatamount.Currency(s)] = uint8(scale)
		}
	}
	list := fiatamount.ManualDenominationsV2()
	if len(list) != 30 || len(want) != 30 {
		t.Fatal("manual V2 roster not the exact 30 currencies")
	}
	seen := make(map[fiatamount.Currency]bool, 30)
	for _, d := range list {
		v, ok := want[d.Currency]
		if !ok || seen[d.Currency] || v != d.MinorUnits {
			t.Fatal("unknown, duplicate or wrong scale")
		}
		seen[d.Currency] = true
		t.Run(string(d.Currency), func(t *testing.T) {
			input, rate, expectedBase, expectedPayable := "2.01", "2", "1.01", "1.05"
			expectedMinor, expectedRaw := "201", "1050000000000000000"
			switch d.MinorUnits {
			case 0:
				input, rate, expectedBase, expectedPayable = "200", "200", "1.00", "1.04"
				expectedMinor, expectedRaw = "200", "1040000000000000000"
			case 3:
				input, rate, expectedMinor = "3.015", "3", "3015"
			}
			m, rule := makeManualCaseV2(t, d.Currency, input, rate)
			parsed, err := fiatamount.ParseManualMinorV2(d.Currency, m.Minor())
			if err != nil || parsed != m || m.Decimal() != input || m.Scale() != v {
				t.Fatal("integer, decimal and unit were not canonical")
			}
			if _, err := fiatamount.ParseManualAmountV2(d.Currency, "1."+strings.Repeat("1", int(v)+1)); !errors.Is(err, fiatamount.ErrInvalidAmount) {
				t.Fatal("fiat overprecision was rounded instead of rejected")
			}
			terms, err := NewManualTermsV2(manualNowV2(), m, rule, fiatamount.ManualMaxAdjustmentV2)
			if err != nil || terms.Schema != ManualTermsSchemaV2 || terms.Original.Schema != ManualOriginalMoneySchemaV2 ||
				terms.Pair.Currency != d.Currency || terms.Original.Decimal != input || terms.Original.Scale != v ||
				terms.Rule.FiatPerAsset != rate || terms.Allocation.Algorithm != ManualAmountAlgorithmV2 ||
				terms.Allocation.BaseAsset != expectedBase || terms.Allocation.PayableAsset != expectedPayable ||
				terms.Allocation.Adjustment != "0.04" {
				t.Fatalf("wrong saved money, field or mapping: %v", err)
			}
			// Model JSONB's lexical reordering/spacing without breaking the
			// historical typed identity. Provider/clock state is never read.
			var reordered map[string]json.RawMessage
			if err := json.Unmarshal([]byte(manualTermsWireV2(t, terms)), &reordered); err != nil {
				t.Fatal(err)
			}
			stored, err := json.MarshalIndent(reordered, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeManualTermsV2(string(stored))
			if err != nil || got != terms {
				t.Fatal("saved terms lost meaning during reorder/replay")
			}
			// The checkout projection uses the saved terms, never a new quote.
			// The known ordinary HTTP/PG fixture covers JPY separately.
			created := manualNowV2().Truncate(time.Second)
			row := CheckoutRowV2{
				TradeID: "ABC123ABC123ABC123", Status: "waiting", Method: "usdt.bep20",
				Recipient: "0x1111111111111111111111111111111111111111", PayableRaw: expectedRaw,
				CreatedAt: created, ExpiresAt: created.Add(20 * time.Minute),
			}
			checkout, err := ProjectManualCheckoutV3(row, got)
			if err != nil {
				t.Fatalf("saved %s terms did not reach checkout: %v", d.Currency, err)
			}
			var wire map[string]json.RawMessage
			wantWire := map[string]any{
				"schema": "huetix-bsc-usdt-checkout-v3", "status": "waiting", "trade_id": row.TradeID,
				"trade_type": "usdt.bep20", "chain_id": 56, "asset": "USDT", "asset_decimals": 18,
				"token_contract": "0x55d398326f99059ff775485246999027b3197955",
				"fiat":           string(d.Currency), "money": input, "minor": expectedMinor, "scale": v,
				"rate": rate, "rate_unit": string(d.Currency) + "/USDT", "recipient": row.Recipient,
				"actual_amount": expectedPayable, "actual_amount_raw": expectedRaw,
				"created_at_utc": created, "expired_at_utc": row.ExpiresAt,
			}
			if err := json.Unmarshal([]byte(manualTermsWireV2(t, checkout)), &wire); err != nil || len(wire) != len(wantWire) {
				t.Fatal("checkout is not the exact public wire shape")
			}
			for key, value := range wantWire {
				if string(wire[key]) != manualTermsWireV2(t, value) {
					t.Fatalf("checkout field %q lost the exact saved value", key)
				}
			}
			row.PayableRaw = "1"
			if _, err := ProjectManualCheckoutV3(row, got); !errors.Is(err, ErrInvalidCheckoutV2) {
				t.Fatal("checkout accepted a raw amount different from saved terms")
			}
		})
	}
	list[0].MinorUnits = 7
	if d, ok := fiatamount.LookupManualDenominationV2(list[0].Currency); !ok || d.MinorUnits == 7 {
		t.Fatal("caller changed the immutable catalog")
	}
}

func TestManualV2ExactHalfUpAndSharedNativeReservationKey(t *testing.T) {
	for _, tc := range []struct {
		currency                fiatamount.Currency
		price, rate, asset, raw string
	}{
		{"JPY", "200", "200", "1.00", "1000000000000000000"},
		{"JPY", "201", "200", "1.01", "1010000000000000000"},
		{"KWD", "3.014", "3", "1.00", "1000000000000000000"},
		{"KWD", "3.015", "3", "1.01", "1010000000000000000"},
		{"UAH", "41.20", "40", "1.03", "1030000000000000000"},
		{"BYN", "3.33", "3.20", "1.04", "1040000000000000000"},
		{"KZT", "515.00", "500", "1.03", "1030000000000000000"},
	} {
		m, r := makeManualCaseV2(t, tc.currency, tc.price, tc.rate)
		got, err := NewManualTermsV2(manualNowV2(), m, r, 0)
		if err != nil || got.Allocation.PayableAsset != tc.asset || got.Allocation.PayableRaw != tc.raw {
			t.Fatalf("%s wrong exact matching amount: %v", tc.currency, err)
		}
	}
	// Arithmetic cannot reserve a slot. This is the adversarial overlap
	// which a later transactional test must actually exhaust or allocate.
	a, ra := makeManualCaseV2(t, "UAH", "41.20", "40")
	b, rb := makeManualCaseV2(t, "KZT", "515.00", "500")
	legacy, err := fiatamount.ParseAmount(fiatamount.USD, "1.03")
	if err != nil {
		t.Fatal(err)
	}
	p, err := fiatamount.BSCUSDTPair(fiatamount.USD)
	if err != nil {
		t.Fatal(err)
	}
	q, err := fiatamount.Calculate(legacy, fiatamount.RateInput{Pair: p, FiatPerAsset: "1"}, fiatamount.Policy{
		MinFiatMinor: "103", MaxFiatMinor: "103", MinFiatPerAsset: "1", MaxFiatPerAsset: "1", MaxAdjustmentCents: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := uint16(0); i <= fiatamount.ManualMaxAdjustmentV2; i++ {
		l, err := q.Candidate(i)
		if err != nil {
			t.Fatal(err)
		}
		x, e1 := NewManualTermsV2(manualNowV2(), a, ra, i)
		y, e2 := NewManualTermsV2(manualNowV2(), b, rb, i)
		if e1 != nil || e2 != nil || x.Allocation.PayableRaw != l.PayableRaw || y.Allocation.PayableRaw != l.PayableRaw ||
			x.Pair.TokenContract != p.TokenContract || y.Pair.ChainID != p.ChainID || x.Original == y.Original {
			t.Fatal("one raw reservation space split by original currency")
		}
	}
}

func TestManualV2RejectsMalformedMoneyAndCrossScopeFacts(t *testing.T) {
	for _, s := range []string{"0", "0.000", "01", "1.0001", "1.", ".5", "+1", "-1", "1e0", "１", "1,23", " 1", strings.Repeat("1", 30)} {
		if _, err := fiatamount.ParseManualAmountV2("BHD", s); !errors.Is(err, fiatamount.ErrInvalidAmount) {
			t.Fatal("malformed, inexact or unbounded fiat input admitted")
		}
	}
	for _, c := range []fiatamount.Currency{"", "usd", "BYR", "XAU", "XDR", "CNH", "USDT"} {
		if _, err := fiatamount.ParseManualAmountV2(c, "1"); !errors.Is(err, fiatamount.ErrUnsupportedCurrency) {
			t.Fatal("unselected, metal, fund or non-fiat code admitted")
		}
	}
	for _, s := range []string{"0200", "200.0", "-200", "0", strings.Repeat("9", 30)} {
		if _, err := fiatamount.ParseManualMinorV2("JPY", s); !errors.Is(err, fiatamount.ErrInvalidAmount) {
			t.Fatal("unbounded or noncanonical atomic fiat input")
		}
	}

	m, rule := makeManualCaseV2(t, "JPY", "201", "200")
	now := manualNowV2()
	for _, when := range []time.Time{now.Add(-time.Microsecond), rule.ExpiresAt, rule.ExpiresAt.Add(time.Microsecond)} {
		if _, err := NewManualTermsV2(when, m, rule, 0); !errors.Is(err, ErrStaleEvidence) {
			t.Fatal("rule activated outside half-open window")
		}
	}
	if _, err := NewManualTermsV2(now.Add(time.Nanosecond), m, rule, 0); !errors.Is(err, ErrInvalidTerms) {
		t.Fatal("sub-PG precision issuance time accepted")
	}
	if _, err := NewManualTermsV2(now, m, rule, 5); !errors.Is(err, fiatamount.ErrAdjustment) {
		t.Fatal("fifth adjustment accepted")
	}
	other, err := fiatamount.ParseManualAmountV2("KRW", "201")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewManualTermsV2(now, other, rule, 0); !errors.Is(err, ErrInvalidTerms) {
		t.Fatal("manual rate crossed to a different fiat with same scale")
	}
	for _, change := range []func(*ManualRuleV2){
		func(r *ManualRuleV2) { r.Pair.ChainID = 1 },
		func(r *ManualRuleV2) { r.Pair.TokenContract = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" },
		func(r *ManualRuleV2) { r.Pair.Direction = "asset_per_fiat" },
		func(r *ManualRuleV2) { r.ProjectID = "global" },
		func(r *ManualRuleV2) { r.ProjectRevision = "" },
		func(r *ManualRuleV2) { r.ActorID = "not a reference" },
		func(r *ManualRuleV2) { r.RecordedAt = r.StartsAt.Add(time.Microsecond) },
		func(r *ManualRuleV2) { r.Bounds.MaxFiatMinor = "200" },
		func(r *ManualRuleV2) { r.Bounds.MaxAdjustmentCents = 5 },
		func(r *ManualRuleV2) { r.FiatPerAsset = "0" },
		func(r *ManualRuleV2) { r.FiatPerAsset = "2e2" },
		func(r *ManualRuleV2) { r.FiatPerAsset = strings.Repeat("9", 65) },
	} {
		bad := rule
		change(&bad)
		if _, err := NewManualTermsV2(now, m, bad, 0); !errors.Is(err, ErrInvalidEvidence) {
			t.Fatal("corrupt/manual cross-scope evidence accepted")
		}
	}

	terms, err := NewManualTermsV2(now, m, rule, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ManualTermsV2){
		func(v *ManualTermsV2) { v.Original.Scale = 2 },
		func(v *ManualTermsV2) { v.Original.Minor = "210" },
		func(v *ManualTermsV2) { v.Original.Decimal = "0201" },
		func(v *ManualTermsV2) { v.Pair.Currency = "KRW" },
		func(v *ManualTermsV2) { v.Allocation.PayableRaw = "1000000000000000000" },
		func(v *ManualTermsV2) { v.Allocation.Algorithm = AmountAlgorithmV1 },
		func(v *ManualTermsV2) { v.IssuedAt = v.Rule.ExpiresAt },
	} {
		copy := terms
		change(&copy)
		if _, err := DecodeManualTermsV2(manualTermsWireV2(t, copy)); err == nil {
			t.Fatal("tampered persisted manual terms accepted")
		}
	}
	raw := manualTermsWireV2(t, terms)
	for _, bad := range []string{
		"null", raw + "{}", strings.Replace(raw, `"scale":0`, `"scale":null`, 1),
		strings.Replace(raw, `"scale":0`, `"scale":0,"scale":0`, 1),
		strings.Replace(raw, `"scale":0`, `"Scale":0`, 1),
		strings.Replace(raw, `"manual_rule":{`, `"manual_rule":{"mode":"AUTO",`, 1),
		strings.Replace(raw, `,"global_revision":"g-2"`, "", 1),
		raw + strings.Repeat(" ", ManualTermsV2MaxBytes),
	} {
		if _, err := DecodeManualTermsV2(bad); err == nil {
			t.Fatal("unknown or ambiguous persisted shape admitted")
		}
	}

	// Publishable rule shape alone is not admission on a scheduled clock.
	rule.StartsAt = now.Add(time.Minute)
	if decoded, err := DecodeManualRuleV2(manualTermsWireV2(t, rule)); err != nil || decoded != rule {
		t.Fatal("scheduled immutable rule could not be loaded")
	}
	if _, err := NewManualTermsV2(now, m, rule, 0); !errors.Is(err, ErrStaleEvidence) {
		t.Fatal("scheduled rule admitted issuance")
	}
}

func TestManualV2LeavesV1AndLegacyUSDSeparate(t *testing.T) {
	if _, err := ProjectLegacyUSD("1.03"); err != nil {
		t.Fatal("legacy USD projection changed")
	}
	if _, err := OriginalMoney("EUR", "1.03"); err == nil {
		t.Fatal("new currency enabled in the old saved contract")
	}
	for _, currency := range []fiatamount.Currency{"USD", "RUB"} {
		a, r := makeManualCaseV2(t, currency, "1.03", "1")
		x, err := NewManualTermsV2(manualNowV2(), a, r, 0)
		if err != nil || x.Schema == FixedTermsSchemaV1 {
			t.Fatal("new typed order reused old encoding")
		}
		if _, err := ReadSavedJSONV1(manualTermsWireV2(t, x)); err == nil {
			t.Fatal("V2 could be relabelled as V1/legacy")
		}
	}
}
