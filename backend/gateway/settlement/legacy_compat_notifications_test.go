package settlement

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

func TestLegacyCompatGoldenTypedFiatBytesAndSelectors(t *testing.T) {
	var doc struct {
		Shared struct {
			External string `json:"external"`
			Secret   string `json:"secret"`
		} `json:"shared"`
		Cases []struct {
			ID      string `json:"id"`
			Profile string `json:"profile"`
			Inputs  struct {
				Fiat        fiatamount.Currency `json:"fiat"`
				FiatPrice   string              `json:"fiat_price"`
				Minor       string              `json:"minor"`
				Scale       uint8               `json:"scale"`
				Recipient   string              `json:"recipient"`
				SavedActual string              `json:"saved_actual"`
				Raw         string              `json:"raw"`
				Tx          string              `json:"txid"`
				Ordinal     uint64              `json:"ordinal"`
			} `json:"inputs"`
			Delivery struct {
				Project     string `json:"project"`
				Trade       string `json:"trade"`
				Destination string `json:"destination"`
				KeyRef      string `json:"key_ref"`
				KeyVersion  string `json:"key_version"`
			} `json:"delivery"`
			Wire string `json:"wire"`
		} `json:"cases"`
	}
	raw, err := os.ReadFile("testdata/legacy_compat_notifications.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) != 3 {
		t.Fatalf("callback vector count = %d, want 3", len(doc.Cases))
	}
	for _, v := range doc.Cases {
		t.Run(v.ID, func(t *testing.T) {
			in, out := v.Inputs, v.Delivery
			pair, err := fiatorder.ManualPairV2(in.Fiat)
			if err != nil {
				t.Fatal(err)
			}
			event := Event{Key: Key{ChainID: 56, TxHash: in.Tx, Ordinal: in.Ordinal},
				Recipient: in.Recipient, Contract: pair.TokenContract, RawAmount: in.Raw, BlockHeight: 102, BlockTime: 1767323046}
			bound := Order{ProjectID: out.Project, TradeID: out.Trade, ExternalID: doc.Shared.External,
				Recipient: in.Recipient, Contract: pair.TokenContract, RawAmount: in.Raw, FinalUSDT: in.SavedActual,
				ChainID: pair.ChainID, State: Waiting,
				Callback: Snapshot{Destination: out.Destination, KeyRef: out.KeyRef, KeyVersion: out.KeyVersion}}
			var booking *sealedBSCBooking
			switch v.Profile {
			case "huetix-paid-v2":
				booking = sealFixedFiatPaidV2Booking(bound, fiatorder.CheckoutV2{TradeID: out.Trade,
					Method: pair.Method, ChainID: pair.ChainID, TokenContract: pair.TokenContract,
					Asset: "USDT", AssetDecimals: pair.Decimals, Fiat: in.Fiat, Money: in.FiatPrice,
					Minor: in.Minor, Scale: in.Scale, Recipient: in.Recipient, ActualAmount: in.SavedActual,
					PayableRaw: in.Raw})
			case "huetix-paid-v3":
				booking = sealManualFiatPaidV3(bound, fiatorder.ManualTermsV2{
					Original: fiatorder.ManualOriginalMoneyV2{Currency: in.Fiat, Decimal: in.FiatPrice,
						Minor: in.Minor, Scale: in.Scale},
					Pair: pair, Allocation: fiatorder.AllocationV1{PayableAsset: in.SavedActual, PayableRaw: in.Raw}})
			default:
				t.Fatalf("unhandled typed fiat profile %q", v.Profile)
			}
			body, err := booking.materialize(t.Context(), event, bound, []byte(doc.Shared.Secret))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body, []byte(v.Wire)) {
				t.Fatalf("synthetic signed bytes differ\n got %s\nwant %s", body, v.Wire)
			}
			for _, mismatch := range []struct {
				name   string
				change func(*Order)
			}{
				{"project", func(o *Order) { o.ProjectID = "prj_other" }},
				{"trade", func(o *Order) { o.TradeID = "other-order" }},
				{"generation", func(o *Order) { o.Callback.KeyVersion = "8" }},
				{"reference", func(o *Order) { o.Callback.KeyRef = "project-callback" }},
				{"destination", func(o *Order) { o.Callback.Destination = "https://other.example/paid" }},
			} {
				t.Run("wrong-"+mismatch.name, func(t *testing.T) {
					changed := bound
					mismatch.change(&changed)
					got, err := booking.materialize(t.Context(), event, changed, []byte(doc.Shared.Secret))
					if !errors.Is(err, ErrInvalid) || len(got) != 0 {
						t.Fatal("foreign selector emitted a typed body or unsafe error")
					}
				})
			}
		})
	}
}

func TestLegacyCompatGoldenWrongTypedProfile(t *testing.T) {
	row, _ := fixedFiatV2Fixture(t)
	positive, err := qualifyFixedFiatV2(row.Order.ProjectID, row)
	if err != nil || positive.booking == nil {
		t.Fatal("valid historical RUB binding must qualify before the mismatch control")
	}
	row.BindingProfile = "huetix-paid-v3"
	got, err := qualifyFixedFiatV2(row.Order.ProjectID, row)
	if !errors.Is(err, ErrInvalid) || got != (Order{}) {
		t.Fatal("v3 profile supplied in place of historical v2 produced a booking")
	}
}
