package fiatorder

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

func fixedFixture(t *testing.T, value string) (time.Time, IssuanceInput) {
	t.Helper()
	a, err := fiatamount.ParseAmount(fiatamount.RUB, value)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := canonicalPair(fiatamount.RUB)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 600000000, time.UTC)
	return now, IssuanceInput{
		Original: a,
		Evidence: EvidenceV1{Mode: Manual, Pair: pair, EvidenceID: "manual-observation-11",
			Source: ManualSourceV1, SourceRevision: "manual-v11", GlobalRevision: "global-v3",
			ProjectRevision: "project-v4", ManualActor: "operator-fixture", RawFiatPerAsset: "100.000", FiatPerAsset: "100.00",
			EffectiveAt: now.Add(-30 * time.Second), ReceivedAt: now.Add(-45 * time.Second), ValidUntil: now.Add(time.Minute)},
		AmountPolicy: fiatamount.Policy{MinFiatMinor: "1", MaxFiatMinor: "500000",
			MinFiatPerAsset: "1", MaxFiatPerAsset: "400", MaxAdjustmentCents: 4},
		AmountPolicyRevision: "amount-policy-v7", MaxSourceAge: time.Minute, SelectedStep: 1,
	}
}

func TestFixedTermsExactVersionedPersistenceAndReadback(t *testing.T) {
	at, input := fixedFixture(t, "1000")
	terms, err := AtIssuance(at, input)
	if err != nil {
		t.Fatal(err)
	}
	row := terms.DTO()
	if !row.Evidence.ReceivedAt.Before(row.Evidence.EffectiveAt) || row.Evidence.Source != ManualSourceV1 ||
		row.Schema != FixedTermsSchemaV1 || row.Original != (OriginalMoneyV1{OriginalMoneySchemaV1, fiatamount.RUB, "100000", "1000.00", 2}) ||
		row.Pair != input.Evidence.Pair || row.Evidence != input.Evidence || !row.IssuedAt.Equal(at) ||
		!row.SourceFreshUntil.Equal(at.Add(30*time.Second)) ||
		row.Allocation != (AllocationV1{AmountAlgorithmV1, "amount-policy-v7", "10.00", "0.01", "10.01", "10010000000000000000", 1}) {
		t.Fatal("fixed quote did not preserve original/evidence/asset terms")
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var saved FixedTermsV1
	if err = json.Unmarshal(encoded, &saved); err != nil {
		t.Fatal(err)
	}
	future := row.Evidence.ValidUntil.Add(time.Hour)
	if _, err := AtIssuance(future, input); !errors.Is(err, ErrStaleEvidence) {
		t.Fatalf("old evidence unexpectedly allowed new issuance: %v", err)
	}
	restored, err := ReadSavedV1(saved)
	if err != nil || restored.DTO() != row {
		t.Fatalf("same saved quote must survive past source expiry: %v", err)
	}
	replayed, err := json.Marshal(restored.DTO())
	if err != nil || string(replayed) != string(encoded) {
		t.Fatal("scheduled MANUAL evidence did not preserve its exact recorded/starts times and rate lexemes")
	}
	mutable := terms.DTO()
	mutable.Evidence.FiatPerAsset = "125"
	mutable.Original.Minor = "444"
	input.Evidence = mutable.Evidence
	reencoded, err := json.Marshal(terms.DTO())
	if err != nil || string(reencoded) != string(encoded) {
		t.Fatal("copy or later price update changed issued terms")
	}
	if strings.Contains(string(encoded), "\"minor\":100000") || !strings.Contains(string(encoded), "\"payable_raw\":\"10010000000000000000\"") {
		t.Fatal("an exact amount was emitted as a JSON number")
	}
}

func TestFixedTermsSourceTimeDirectionAndMode(t *testing.T) {
	now, in := fixedFixture(t, "1000")
	autoEvidence := func(i *IssuanceInput) {
		i.Evidence.Mode, i.Evidence.ManualActor, i.Evidence.Source, i.Evidence.SourceRevision = Auto, "", "provider-fixture", "provider-v11"
		i.Evidence.ReceivedAt = now.Add(-5 * time.Second)
	}
	for _, tc := range []struct {
		name   string
		change func(*IssuanceInput)
		at     time.Time
		want   error
	}{
		{"one ns inside source age", nil, now.Add(30*time.Second - time.Nanosecond), nil},
		{"at source-age cutoff", nil, now.Add(30 * time.Second), ErrStaleEvidence},
		{"AUTO effective age cannot be refreshed by receipt", func(i *IssuanceInput) {
			autoEvidence(i)
			i.Evidence.ReceivedAt = now
		}, now.Add(30 * time.Second), ErrStaleEvidence},
		{"one ns inside MANUAL expiry", func(i *IssuanceInput) { i.Evidence.ValidUntil = now.Add(time.Second) }, now.Add(time.Second - time.Nanosecond), nil},
		{"at MANUAL expiry", func(i *IssuanceInput) { i.Evidence.ValidUntil = now.Add(time.Second) }, now.Add(time.Second), ErrStaleEvidence},
		{"AUTO received in future", func(i *IssuanceInput) {
			autoEvidence(i)
			i.Evidence.ReceivedAt = now.Add(time.Nanosecond)
		}, now, ErrInvalidEvidence},
		{"AUTO effective after receipt", func(i *IssuanceInput) {
			autoEvidence(i)
			i.Evidence.EffectiveAt = now
		}, now, ErrInvalidEvidence},
		{"MANUAL issued before scheduled start", nil, in.Evidence.EffectiveAt.Add(-time.Nanosecond), ErrInvalidEvidence},
		{"MANUAL issued exactly at scheduled start", nil, in.Evidence.EffectiveAt, nil},
		{"MANUAL recorded after scheduled start", func(i *IssuanceInput) { i.Evidence.ReceivedAt = now }, now, ErrInvalidEvidence},
		{"MANUAL start equals record", func(i *IssuanceInput) { i.Evidence.ReceivedAt = i.Evidence.EffectiveAt }, now, nil},
		{"MANUAL start equals expiry", func(i *IssuanceInput) { i.Evidence.ValidUntil = i.Evidence.EffectiveAt }, now, ErrInvalidEvidence},
		{"MANUAL cannot claim a provider", func(i *IssuanceInput) { i.Evidence.Source = "provider-fixture" }, now, ErrInvalidEvidence},
		{"MANUAL formatting only differs", nil, now, nil},
		{"MANUAL raw and applied rates cannot differ", func(i *IssuanceInput) {
			i.Evidence.RawFiatPerAsset = "100.000000000000000000000000000000000000001"
		}, now, ErrInvalidEvidence},
		{"MANUAL rate cannot ignore integer zeroes", func(i *IssuanceInput) { i.Evidence.RawFiatPerAsset = "10" }, now, ErrInvalidEvidence},
		{"missing source identity", func(i *IssuanceInput) { i.Evidence.EvidenceID = "" }, now, ErrInvalidEvidence},
		{"unknown mode", func(i *IssuanceInput) { i.Evidence.Mode = "automatic" }, now, ErrInvalidEvidence},
		{"no actor for manual", func(i *IssuanceInput) { i.Evidence.ManualActor = "" }, now, ErrInvalidEvidence},
		{"AUTO cannot hide a manual actor", func(i *IssuanceInput) {
			autoEvidence(i)
			i.Evidence.ManualActor = "operator-fixture"
		}, now, ErrInvalidEvidence},
		{"AUTO cannot use the local MANUAL source", func(i *IssuanceInput) {
			autoEvidence(i)
			i.Evidence.Source = ManualSourceV1
		}, now, ErrInvalidEvidence},
		{"synthetic AUTO preserves distinct raw and applied rates", func(i *IssuanceInput) {
			autoEvidence(i)
			i.Evidence.RawFiatPerAsset = "101"
		}, now, nil},
		{"inverted unit", func(i *IssuanceInput) { i.Evidence.Pair.Direction = "asset_per_fiat" }, now, ErrInvalidEvidence},
		{"other fiat pair same numeric value", func(i *IssuanceInput) { i.Evidence.Pair.Currency = fiatamount.USD }, now, ErrInvalidEvidence},
		{"other asset decimals", func(i *IssuanceInput) { i.Evidence.Pair.Decimals = 6 }, now, ErrInvalidEvidence},
		{"malformed raw rate", func(i *IssuanceInput) { i.Evidence.RawFiatPerAsset = "1e2" }, now, ErrInvalidEvidence},
		{"malformed applied rate", func(i *IssuanceInput) { i.Evidence.FiatPerAsset = "100.00 RUB" }, now, ErrInvalidEvidence},
		{"no approved time bound", func(i *IssuanceInput) { i.MaxSourceAge = 0 }, now, ErrInvalidTerms},
		{"not an approved allocation step", func(i *IssuanceInput) { i.SelectedStep = 5 }, now, fiatamount.ErrAdjustment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := in
			if tc.change != nil {
				tc.change(&c)
			}
			if _, err := AtIssuance(tc.at, c); !errors.Is(err, tc.want) {
				t.Fatalf("error %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFixedTermsQuantizationAndSavedCorruption(t *testing.T) {
	now, in := fixedFixture(t, "1.00")
	in.SelectedStep = 0
	in.Evidence.RawFiatPerAsset, in.Evidence.FiatPerAsset = "8.00000000000000000000000000000000001", "8.00000000000000000000000000000000001"
	tight, err := AtIssuance(now, in)
	if err != nil || tight.DTO().Allocation.PayableRaw != "120000000000000000" || tight.DTO().Allocation.PayableAsset != "0.12" {
		t.Fatalf("exact single-rounding witness failed: %v", err)
	}
	original := tight.DTO()
	for _, mutate := range []func(*FixedTermsV1){
		func(v *FixedTermsV1) { v.Schema = "new-unknown-profile" },
		func(v *FixedTermsV1) { v.Original.Scale = 3 },
		func(v *FixedTermsV1) { v.Original.Minor = "101" },
		func(v *FixedTermsV1) { v.Original.Decimal = "1" },
		func(v *FixedTermsV1) { v.Pair.ChainID = 1 },
		func(v *FixedTermsV1) { v.Evidence.Pair.Currency = fiatamount.USD },
		func(v *FixedTermsV1) { v.Evidence.FiatPerAsset = "8" },
		func(v *FixedTermsV1) { v.Evidence.RawFiatPerAsset = "8" },
		func(v *FixedTermsV1) { v.Evidence.ReceivedAt = v.IssuedAt },
		func(v *FixedTermsV1) { v.Evidence.Source = "provider-fixture" },
		func(v *FixedTermsV1) { v.IssuedAt = v.Evidence.EffectiveAt.Add(-time.Nanosecond) },
		func(v *FixedTermsV1) { v.SourceFreshUntil = v.IssuedAt },
		func(v *FixedTermsV1) { v.Allocation.Algorithm = "unchecked-float" },
		func(v *FixedTermsV1) { v.Allocation.PayableRaw = "120000000000000001" },
		func(v *FixedTermsV1) { v.Allocation.Adjustment = "0.01" },
		func(v *FixedTermsV1) { v.Allocation.Step = 101 },
	} {
		m := original
		mutate(&m)
		if _, err := ReadSavedV1(m); err == nil {
			t.Fatal("malformed saved terms were accepted")
		}
	}
}
