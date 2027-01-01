package settlement

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

func fixedFiatV2Fixture(t *testing.T) (fixedFiatV2LockedRow, Event) {
	t.Helper()
	issued := time.Date(2026, 1, 2, 3, 4, 5, 600000000, time.UTC)
	created := issued.Truncate(time.Second)
	original, err := fiatamount.ParseAmount(fiatamount.RUB, "1000.00")
	if err != nil {
		t.Fatal("fixture amount")
	}
	q, err := fiatamount.BSCUSDTPair(fiatamount.RUB)
	if err != nil {
		t.Fatal("fixture pair")
	}
	evidence := fiatorder.EvidenceV1{
		Pair: fiatorder.PairV1{Currency: q.Fiat, Method: q.Method, ChainID: q.ChainID, TokenContract: q.TokenContract, Decimals: q.AssetDecimals, Direction: q.Direction},
		Mode: fiatorder.Manual, Source: fiatorder.ManualSourceV1, SourceRevision: "manual-v2", EvidenceID: "fixture-observation",
		GlobalRevision: "fixture-global", ProjectRevision: "fixture-project", ManualActor: "private-synthetic-actor",
		RawFiatPerAsset: "100.00", FiatPerAsset: "100.00", EffectiveAt: issued.Add(-15 * time.Second),
		ReceivedAt: issued.Add(-30 * time.Second), ValidUntil: issued.Add(time.Minute),
	}
	saved, err := fiatorder.AtIssuance(issued, fiatorder.IssuanceInput{
		Original: original, Evidence: evidence, MaxSourceAge: time.Minute,
		AmountPolicy:         fiatamount.Policy{MinFiatMinor: "1", MaxFiatMinor: "500000", MinFiatPerAsset: "1", MaxFiatPerAsset: "400", MaxAdjustmentCents: 4},
		AmountPolicyRevision: "fixture-policy-v2",
	})
	if err != nil {
		t.Fatal("fixture terms")
	}
	wire, err := json.Marshal(saved.DTO())
	if err != nil {
		t.Fatal("fixture saved bytes")
	}
	project, recipient := "prj_"+strings.Repeat("a", 32), "0x"+strings.Repeat("b", 40)
	e := Event{
		Key:      Key{ChainID: ChainID, TxHash: "0x" + strings.Repeat("11", 32), Ordinal: 7},
		Contract: USDT, Recipient: recipient, RawAmount: "10000000000000000000",
		BlockHeight: 102, BlockTime: uint64(created.Add(time.Second).Unix()),
	}
	return fixedFiatV2LockedRow{
		Order: Order{
			ProjectID: project, TradeID: "RUBWAITINGCHECK001", ExternalID: "r-demo-001", ChainID: ChainID,
			Contract: USDT, Recipient: recipient, RawAmount: e.RawAmount, FinalUSDT: "10.0000",
			FirstHeight: 101, CreatedAt: created, ExpiresAt: created.Add(1200 * time.Second), State: Waiting,
			Callback: Snapshot{Destination: "https://merchant.example.org/synthetic", KeyVersion: "2"},
		},
		Method: q.Method, AmountPolicy: fiatorder.AmountAlgorithmV1, SavedTerms: string(wire),
		FixedCallbackVersion: "2", BindingProject: project, BindingVersion: "2", BindingProfile: "huetix-paid-v2",
		BaseUSDT: "10.000", AdjustmentUSDT: "0", SourceRevision: evidence.SourceRevision, SourceObservedAt: evidence.EffectiveAt,
	}, e
}

func TestFixedFiatV2ExactWireAndNoLegacyFallback(t *testing.T) {
	r, e := fixedFiatV2Fixture(t)
	o, err := qualifyFixedFiatV2(r.Order.ProjectID, r)
	if err != nil || o.Policy != Cent || o.booking == nil || o.PriceUSD != "" ||
		o.Callback.KeyRef != "project-callback-fixed-fiat-v2" || o.Callback.KeyVersion != "2" || r.Order.booking != nil {
		t.Fatal("typed projection did not bind its own saved callback")
	}
	// Known independent vector: exact JSON, binary stable receipt-local event
	// identity, and hexadecimal SHA-256 HMAC with the literal ASCII LF.
	const unsigned = `{"event_id":"5fbdb8b1f1f4209d5b7361338026f4eb9b0ad50d52633f42b7d8b5ba3dea8590","project_id":"prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","trade_id":"RUBWAITINGCHECK001","external_order_id":"r-demo-001","fiat":"RUB","original_amount":"1000.00","original_minor":"100000","original_scale":2,"trade_type":"usdt.bep20","chain_id":56,"token_contract":"0x55d398326f99059ff775485246999027b3197955","asset":"USDT","asset_decimals":18,"recipient":"0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","actual_amount":"10.00","actual_amount_raw":"10000000000000000000","tx_hash":"0x1111111111111111111111111111111111111111111111111111111111111111","receipt_log_ordinal":7,"key_version":"2"}`
	const signature = "7b4278be94ec5fc39748c46dfe88c1f86658afd600271fc7b19656c345ac3dcd"
	encoded := base64.RawURLEncoding.EncodeToString([]byte(unsigned))
	want := `{"profile":"huetix-paid-v2","payload":"` + encoded + `","signature":"` + signature + `"}`
	legacyCalls := 0
	legacy := func(context.Context, Event, Order, []byte) ([]byte, error) {
		legacyCalls++
		return nil, errors.New("typed facts are never legacy USD")
	}
	db := &fake{event: e, order: o}
	ctx := context.Background()
	db.failComplete = true
	if _, err := Settle(ctx, db, e.Key, legacy); err == nil || db.box != nil || db.result != nil || db.order.State != Waiting {
		t.Fatal("typed fake-transaction rollback left partial Paid/effect")
	}
	db.failComplete, db.unknownAfter = false, true
	got, err := Settle(ctx, db, e.Key, legacy)
	if err != nil || got.Disposition != Booked || db.freshCalls != 1 || db.order.State != Paid ||
		db.box == nil || db.box.Snapshot != o.Callback || !bytes.Equal(db.box.SignedBody, []byte(want)) || legacyCalls != 0 {
		t.Fatal("typed exact signed vector or outcome recovery changed")
	}
	db.unknownAfter = false
	db.order.Callback = Snapshot{Destination: "https://other.example.org/synthetic", KeyRef: "project-callback", KeyVersion: "9"}
	replay, err := Settle(ctx, db, e.Key, legacy)
	if err != nil || replay != got || db.box.Snapshot != o.Callback || !bytes.Equal(db.box.SignedBody, []byte(want)) || legacyCalls != 0 {
		t.Fatal("typed replay rerouted or resigned frozen v2")
	}
	otherProject := o
	otherProject.ProjectID = "prj_" + strings.Repeat("b", 32)
	wrongVersion := o
	wrongVersion.Callback.KeyVersion = "3"
	wrongDestination := o
	wrongDestination.Callback.Destination = "https://other.example.org/fixture"
	for _, bad := range []Order{otherProject, wrongVersion, wrongDestination} {
		body, err := o.booking.materialize(ctx, e, bad, []byte("synthetic-key"))
		if !errors.Is(err, ErrInvalid) || len(body) != 0 {
			t.Fatal("sealed v2 signer accepted substitute order authority")
		}
	}
}

func TestFixedFiatV2RejectsPartialOrCorruptLockedRow(t *testing.T) {
	row, _ := fixedFiatV2Fixture(t)
	for _, tc := range []struct {
		name   string
		change func(*fixedFiatV2LockedRow)
	}{
		{"cross tenant order", func(r *fixedFiatV2LockedRow) { r.Order.ProjectID = "prj_" + strings.Repeat("b", 32) }},
		{"cross tenant binding", func(r *fixedFiatV2LockedRow) { r.BindingProject = "prj_" + strings.Repeat("b", 32) }},
		{"unsupported profile", func(r *fixedFiatV2LockedRow) { r.BindingProfile = "epusdt-bsc-v1" }},
		{"wrong profile bytes", func(r *fixedFiatV2LockedRow) { r.BindingProfile += " " }},
		{"foreign version", func(r *fixedFiatV2LockedRow) { r.BindingVersion = "3" }},
		{"noncanonical version", func(r *fixedFiatV2LockedRow) {
			r.FixedCallbackVersion, r.BindingVersion, r.Order.Callback.KeyVersion = "02", "02", "02"
		}},
		{"old pointer substitution", func(r *fixedFiatV2LockedRow) { r.Order.Callback.KeyVersion = "1" }},
		{"legacy key ref", func(r *fixedFiatV2LockedRow) { r.Order.Callback.KeyRef = "project-callback" }},
		{"missing destination", func(r *fixedFiatV2LockedRow) { r.Order.Callback.Destination = "" }},
		{"unrelated chain", func(r *fixedFiatV2LockedRow) { r.Order.ChainID = 1 }},
		{"unsupported method", func(r *fixedFiatV2LockedRow) { r.Method = "usdc.bep20" }},
		{"copied price", func(r *fixedFiatV2LockedRow) { r.Order.PriceUSD = "1000.00" }},
		{"present legacy price", func(r *fixedFiatV2LockedRow) { r.LegacyUSDPrice = true }},
		{"present legacy rate", func(r *fixedFiatV2LockedRow) { r.LegacyUSDRate = true }},
		{"legacy allocation policy", func(r *fixedFiatV2LockedRow) { r.AmountPolicy = CentPolicy }},
		{"prequalified legacy", func(r *fixedFiatV2LockedRow) { r.Order.Policy = LegacyWholeSecond }},
		{"non-RUB quote", func(r *fixedFiatV2LockedRow) { r.SavedTerms = strings.ReplaceAll(r.SavedTerms, "RUB", "USD") }},
		{"unknown source", func(r *fixedFiatV2LockedRow) { r.SourceRevision = "later-manual-revision" }},
		{"source timestamp drift", func(r *fixedFiatV2LockedRow) { r.SourceObservedAt = r.SourceObservedAt.Add(time.Second) }},
		{"invalid terms", func(r *fixedFiatV2LockedRow) { r.SavedTerms = "{}" }},
		{"partial terms", func(r *fixedFiatV2LockedRow) { r.SavedTerms = "" }},
		{"decimal base drift", func(r *fixedFiatV2LockedRow) { r.BaseUSDT = "9.99" }},
		{"decimal adjustment drift", func(r *fixedFiatV2LockedRow) { r.AdjustmentUSDT = "0.01" }},
		{"exponential adjustment", func(r *fixedFiatV2LockedRow) { r.AdjustmentUSDT = "0e0" }},
		{"raw amount drift", func(r *fixedFiatV2LockedRow) { r.Order.RawAmount = "10000000000000000001" }},
		{"unsupported state", func(r *fixedFiatV2LockedRow) { r.Order.State = "Received" }},
		{"window drift", func(r *fixedFiatV2LockedRow) { r.Order.ExpiresAt = r.Order.ExpiresAt.Add(time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := row
			tc.change(&copy)
			o, err := qualifyFixedFiatV2(row.Order.ProjectID, copy)
			if !errors.Is(err, ErrInvalid) || o != (Order{}) {
				t.Fatal("corrupt typed row fell through or produced a booking")
			}
		})
	}
}

func TestFixedFiatV2UsesSameAmbiguityRuleAcrossCurrencies(t *testing.T) {
	row, e := fixedFiatV2Fixture(t)
	rub, err := qualifyFixedFiatV2(row.Order.ProjectID, row)
	if err != nil {
		t.Fatal("fixture typed projection")
	}
	usd := rub
	usd.TradeID, usd.PriceUSD, usd.Callback.KeyRef, usd.booking = "USDWAITINGCHECK001", "10.00", "project-callback", nil
	out, _, err := Match(e, rub.ProjectID, []Order{rub, usd})
	if err != nil || out.Disposition != Ambiguous {
		t.Fatal("currency precedence cannot hide a matching legacy obligation")
	}
}
