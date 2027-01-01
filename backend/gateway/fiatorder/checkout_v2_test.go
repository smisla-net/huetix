package fiatorder

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

func fixedCheckoutFixture(t *testing.T) (CheckoutRowV2, FixedTerms) {
	t.Helper()
	at, in := fixedFixture(t, "1000.00")
	in.SelectedStep = 0
	terms, err := AtIssuance(at, in)
	if err != nil {
		t.Fatal(err)
	}
	created := at.Truncate(time.Second)
	return CheckoutRowV2{
		TradeID: "CHECKOUTTEST000001", Method: "usdt.bep20", Recipient: "0x" + strings.Repeat("a", 40),
		PayableRaw: "10000000000000000000", Status: "waiting",
		CreatedAt: created, ExpiresAt: created.Add(1200 * time.Second),
	}, terms
}

func TestFixedCheckoutV2KeepsExactOriginalAndCrypto(t *testing.T) {
	row, terms := fixedCheckoutFixture(t)
	view, err := ProjectCheckoutV2(row, terms)
	if err != nil || view.Schema != CheckoutSchemaV2 ||
		view.TradeID != row.TradeID || view.Status != "waiting" || view.Fiat != fiatamount.RUB ||
		view.Money != "1000.00" || view.Minor != "100000" || view.Scale != 2 ||
		view.Method != "usdt.bep20" || view.ChainID != 56 || view.TokenContract != terms.DTO().Pair.TokenContract ||
		view.Asset != "USDT" || view.AssetDecimals != 18 || view.Rate != "100.00" || view.RateUnit != "RUB/USDT" ||
		view.ActualAmount != "10.00" || view.PayableRaw != row.PayableRaw || view.Recipient != row.Recipient ||
		!view.CreatedAt.Equal(row.CreatedAt) || !view.ExpiresAt.Equal(row.ExpiresAt) {
		t.Fatalf("saved RUB-to-USDT checkout projection mismatch: %v", err)
	}
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if json.Unmarshal(body, &fields) != nil || len(fields) != 19 || fields["money"] != "1000.00" ||
		fields["minor"] != "100000" || fields["actual_amount_raw"] != row.PayableRaw {
		t.Fatal("versioned public fields or exact decimal encoding changed")
	}
	for _, private := range []string{
		terms.DTO().Evidence.ManualActor, terms.DTO().Evidence.EvidenceID, terms.DTO().Evidence.ProjectRevision,
		"quote_evidence", "raw_fiat_per_asset", "source_revision", "price_usd",
	} {
		if strings.Contains(string(body), private) {
			t.Fatal("private evidence or a fake USD valuation escaped the checkout")
		}
	}

	// A stale current quote has no authority to change a saved invoice.
	older := terms.DTO()
	restored, err := ReadSavedV1(older)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"waiting", "paid", "expired", "cancelled"} {
		row.Status = status
		got, err := ProjectCheckoutV2(row, restored)
		if err != nil || got.Status != status || got.Rate != view.Rate || got.PayableRaw != view.PayableRaw {
			t.Fatalf("persisted status or money was changed: %v", err)
		}
	}
}

func TestFixedCheckoutV2RejectsInconsistentOrderFacts(t *testing.T) {
	row, terms := fixedCheckoutFixture(t)
	for _, change := range []func(*CheckoutRowV2){
		func(r *CheckoutRowV2) { r.TradeID = "wrong" },
		func(r *CheckoutRowV2) { r.Method = "usdc.bep20" },
		func(r *CheckoutRowV2) { r.Recipient = terms.DTO().Pair.TokenContract },
		func(r *CheckoutRowV2) { r.PayableRaw = "10000000000000000001" },
		func(r *CheckoutRowV2) { r.Status = "confirmed-by-quote" },
		func(r *CheckoutRowV2) { r.CreatedAt = r.CreatedAt.Add(time.Microsecond) },
		func(r *CheckoutRowV2) { r.ExpiresAt = r.ExpiresAt.Add(-time.Microsecond) },
	} {
		c := row
		change(&c)
		if _, err := ProjectCheckoutV2(c, terms); !errors.Is(err, ErrInvalidCheckoutV2) {
			t.Fatal("unbound row facts were served")
		}
	}
	if _, err := ProjectCheckoutV2(row, FixedTerms{}); !errors.Is(err, ErrInvalidCheckoutV2) {
		t.Fatal("missing fixed terms were served")
	}
}
