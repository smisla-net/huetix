package bnbstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"
)

func TestLegacyCompatGoldenBNBBytesAndGuards(t *testing.T) {
	var doc struct {
		Shared struct {
			External string `json:"external"`
			Secret   string `json:"secret"`
		} `json:"shared"`
		Cases []struct {
			Inputs struct {
				Recipient string `json:"recipient"`
				Raw       string `json:"raw"`
				Tx        string `json:"txid"`
				LockedUSD string `json:"locked_usd"`
			} `json:"inputs"`
			Delivery struct {
				Project     string `json:"project"`
				Trade       string `json:"trade"`
				Destination string `json:"destination"`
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
	if len(doc.Cases) != 1 {
		t.Fatal("expected the BNB golden")
	}
	v := doc.Cases[0]
	version, err := strconv.ParseInt(v.Delivery.KeyVersion, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	// The production lock reads trim_scale(price_usd)::text from the saved row.
	bound := nativePayable{trade: v.Delivery.Trade, external: doc.Shared.External, usd: v.Inputs.LockedUSD,
		destination: v.Delivery.Destination, secret: doc.Shared.Secret, version: version}
	paid := nativeObservation{txHash: v.Inputs.Tx, project: v.Delivery.Project, recipient: v.Inputs.Recipient, raw: v.Inputs.Raw}
	const eventPrefix = "bsc.bnb:56:"
	event := eventPrefix + v.Inputs.Tx
	wire, err := freezeNativeCallback(paid, bound, event)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire, []byte(v.Wire)) {
		t.Fatalf("synthetic signed bytes differ\n got %s\nwant %s", wire, v.Wire)
	}
	t.Run("fraction-bnb-quantum", func(t *testing.T) {
		bad := paid
		wei, err := strconv.ParseUint(bad.raw, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		bad.raw = strconv.FormatUint(wei+1, 10)
		got, err := freezeNativeCallback(bad, bound, event)
		if !errors.Is(err, ErrInvalid) || len(got) != 0 {
			t.Fatal("fractional native quantum emitted a body or unsafe error")
		}
	})
	t.Run("mismatched-event", func(t *testing.T) {
		got, err := freezeNativeCallback(paid, bound, "fictional-other-paid-event")
		if !errors.Is(err, ErrInvalid) || len(got) != 0 {
			t.Fatal("other BNB event emitted a body or unsafe error")
		}
	})
}
