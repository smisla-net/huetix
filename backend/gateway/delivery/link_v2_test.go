package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/linkv2"
)

func TestLinkV2CallbackFreeze(t *testing.T) {
	terms := linkv2.Terms{
		Quote:       linkv2.Quote{MaxAdjustmentCents: new(uint16), Currency: "JPY", Amount: "1001", Minor: "1001", Scale: 0, Rate: "100", Method: linkv2.ManualBSCMethod, USD: "10.01", USDPrice: "1", Source: "manual-rule+fixture", Observed: "2026-12-17T18:00:00Z"},
		Destination: "https://checked.shop.example/receipt", KeyVersion: "token-v7", SigningKey: "synthetic high entropy key", Mode: "custom", Reference: "ref&A=<Workspace>",
	}
	txid := strings.Repeat("a", 64)
	external := "paylink2:" + strings.Repeat("b", 32)
	for _, test := range []struct {
		method, amount string
		decimals       int
		hash, event    string
	}{
		{"usdt.bep20", "0.000000000000000001", 18, "0x" + txid, "56:0x" + txid + ":1"},
		{"usdc.bep20", "0.000000000000000001", 18, "0x" + txid, "56:0x" + txid + ":2"},
		{"bsc.bnb", "0.000000000000000001", 18, "0x" + txid, "56:0x" + txid + ":native_transfer"},
		{"ethereum.eth", "0.000000000000000001", 18, "0x" + txid, "eip155:1:0x" + txid + ":native_transfer"},
		{"usdt.erc20", "0.000001", 6, "0x" + txid, "eip155:1:0x" + txid + ":transfer:1"},
		{"usdc.erc20", "0.000001", 6, "0x" + txid, "eip155:1:0x" + txid + ":transfer:2"},
		{"ton.gram", "0.000000001", 9, txid, "ton-mainnet:0:" + strings.Repeat("c", 64) + ":" + txid},
		{"usdt.ton", "0.000001", 6, txid, "ton-mainnet:0:" + strings.Repeat("d", 64) + ":" + txid},
		{"tron.trx", "0.000001", 6, txid, "tron-mainnet:" + txid + ":native_transfer:-1"},
		{"usdt.trc20", "0.000001", 6, txid, "tron-mainnet:" + txid + ":transfer:1"},
		{"bitcoin.btc", "0.00000001", 8, txid, "bitcoin:main:" + txid + ":0"},
		{"litecoin.ltc", "0.00000001", 8, txid, "litecoin:main:" + txid + ":1"},
	} {
		t.Run(test.method, func(t *testing.T) {
			paid := LinkV2Payment{EventID: test.event, ExternalID: external, Method: test.method, USD: "10.01", RawAmount: "1", TxID: test.hash}
			msg, err := freezeLinkV2("project-1", "trade-1", paid, terms)
			if err != nil || msg.KeyRef != linkv2.Format || msg.KeyVersion != terms.KeyVersion || msg.Destination != terms.Destination || len(msg.Body) > 4096 {
				t.Fatalf("callback freeze failed: %v", err)
			}
			if bytes.Contains(msg.Body, []byte(terms.SigningKey)) || bytes.Contains(msg.Body, []byte(terms.Destination)) {
				t.Fatal("private delivery fields leaked")
			}
			var envelope struct {
				Payload   json.RawMessage
				Signature string
			}
			var payload linkV2Payload
			if json.Unmarshal(msg.Body, &envelope) != nil || json.Unmarshal(envelope.Payload, &payload) != nil {
				t.Fatal("invalid JSON")
			}
			mac := hmac.New(sha256.New, []byte(terms.SigningKey))
			mac.Write([]byte("huetix-paylink-v2\x00"))
			mac.Write(envelope.Payload)
			if envelope.Signature != hex.EncodeToString(mac.Sum(nil)) {
				t.Fatal("signature mismatch")
			}
			if payload.EventID != test.event || payload.Status != "paid" || payload.Method != test.method || payload.TxID != test.hash ||
				payload.ProjectID != "project-1" || payload.TradeID != "trade-1" || payload.ExternalID != external || payload.Reference != terms.Reference ||
				payload.Quote != terms.Quote.Published() || bytes.Contains(envelope.Payload, []byte("max_adjustment_cents")) || payload.Amount != test.amount || payload.RawAmount != "1" || payload.Decimals != test.decimals {
				t.Fatal("callback changed the exact settlement facts")
			}
			again, err := freezeLinkV2("project-1", "trade-1", paid, terms)
			if err != nil || !bytes.Equal(msg.Body, again.Body) {
				t.Fatal("identical event produced different bytes")
			}
		})
	}
	paid := LinkV2Payment{EventID: "any-event", Method: "ton.gram", USD: "10.02", ExternalID: external, RawAmount: "1", TxID: txid}
	if _, err := freezeLinkV2("project-1", "trade-1", paid, terms); !errors.Is(err, ErrInput) {
		t.Fatal("wrong price accepted")
	}
	paid.USD = "10.01"
	terms.Destination = "https://127.0.0.1/notify"
	if _, err := freezeLinkV2("project-1", "trade-1", paid, terms); !errors.Is(err, ErrDestination) {
		t.Fatal("invalid destination accepted")
	}
}

func TestLinkV2OverlayIsolationAndFailure(t *testing.T) {
	legacy := Message{ProjectID: "fixture-project", TradeID: "fixture-trade", Destination: "https://original.example/notify", KeyRef: "project-callback", KeyVersion: "4", Body: []byte("{old callback bytes}")}
	same := func(msg Message) bool {
		return msg.ProjectID == legacy.ProjectID && msg.TradeID == legacy.TradeID && msg.Destination == legacy.Destination && msg.KeyRef == legacy.KeyRef && msg.KeyVersion == legacy.KeyVersion && bytes.Equal(msg.Body, legacy.Body)
	}
	ctx := t.Context()
	ordinary, err := OverlayLinkV2(ctx, nil, legacy, LinkV2Payment{ExternalID: "paylink:ab"})
	if err != nil || !same(ordinary) {
		t.Fatal("regular settlement changed or tried to query V2 terms")
	}
	paid := LinkV2Payment{ExternalID: "paylink2:" + strings.Repeat("a", 32)}
	unavailable := errors.New("fixture unavailable")
	load := func(_ context.Context, _ *sql.Tx, project, trade, external, method, usd string) (linkv2.Terms, bool, error) {
		if project != legacy.ProjectID || trade != legacy.TradeID || external != paid.ExternalID || method != paid.Method || usd != paid.USD {
			t.Fatal("overlay looked up different terms")
		}
		return linkv2.Terms{}, false, unavailable
	}
	msg, err := overlayLinkV2(ctx, nil, legacy, paid, load)
	if !errors.Is(err, unavailable) || len(msg.Body) != 0 {
		t.Fatal("failed V2 lookup leaked unsigned legacy fallback")
	}
	absent := func(context.Context, *sql.Tx, string, string, string, string, string) (linkv2.Terms, bool, error) {
		return linkv2.Terms{}, false, nil
	}
	msg, err = overlayLinkV2(ctx, nil, legacy, paid, absent)
	if err != nil || !same(msg) {
		t.Fatal("unrelated external reference changed original callback")
	}
}
