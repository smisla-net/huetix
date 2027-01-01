package usdcstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestLegacyCompatGoldenUSDCBytesAndGuards(t *testing.T) {
	var doc struct {
		Shared struct {
			External string `json:"external"`
			Secret   string `json:"secret"`
		} `json:"shared"`
		Cases []struct {
			Inputs struct {
				Recipient   string `json:"recipient"`
				SavedPrice  string `json:"saved_price"`
				SavedActual string `json:"saved_actual"`
				Raw         string `json:"raw"`
				Tx          string `json:"txid"`
				Ordinal     uint64 `json:"ordinal"`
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
		t.Fatal("expected the BSC USDC golden")
	}
	v := doc.Cases[0]
	version, err := strconv.ParseInt(v.Delivery.KeyVersion, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	bound := payable{project: v.Delivery.Project, trade: v.Delivery.Trade, external: doc.Shared.External,
		usd: v.Inputs.SavedPrice, amount: v.Inputs.SavedActual, raw: v.Inputs.Raw,
		destination: v.Delivery.Destination, key: doc.Shared.Secret, version: version}
	event := settlement.Key{ChainID: 56, TxHash: v.Inputs.Tx, Ordinal: v.Inputs.Ordinal}
	wire, err := freezeUSDC(bound, v.Inputs.Recipient, event)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire, []byte(v.Wire)) {
		t.Fatalf("synthetic signed bytes differ\n got %s\nwant %s", wire, v.Wire)
	}
	for _, tc := range []struct {
		name   string
		change func(*payable)
	}{
		{"raw-amount-drift", func(p *payable) { p.raw = "1" }},
		{"missing-saved-generation", func(p *payable) { p.version = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := bound
			tc.change(&bad)
			got, err := freezeUSDC(bad, v.Inputs.Recipient, event)
			if !errors.Is(err, settlement.ErrInvalid) || len(got) != 0 {
				t.Fatal("invalid USDC binding emitted a body or unsafe error")
			}
		})
	}
}
