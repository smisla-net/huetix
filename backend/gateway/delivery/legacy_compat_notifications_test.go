package delivery

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/linkv2"
)

type legacyCompatSelectors struct {
	Project     string `json:"project"`
	Trade       string `json:"trade"`
	Destination string `json:"destination"`
	KeyRef      string `json:"key_ref"`
	KeyVersion  string `json:"key_version"`
}

type legacyCompatShared struct {
	legacyCompatSelectors
	External string `json:"external"`
	Secret   string `json:"secret"`
}

type legacyCompatInputs struct {
	Method      string       `json:"method"`
	SavedPrice  string       `json:"saved_price"`
	SavedActual string       `json:"saved_actual"`
	Recipient   string       `json:"recipient"`
	Raw         string       `json:"raw"`
	Tx          string       `json:"txid"`
	Memo        string       `json:"memo"`
	Contract    string       `json:"contract"`
	Index       *int64       `json:"index"`
	Network     string       `json:"network"`
	External    string       `json:"external"`
	Reference   string       `json:"reference"`
	EventID     string       `json:"event_id"`
	HookMode    string       `json:"hook_mode"`
	Quote       linkv2.Quote `json:"quote"`
}

type legacyCompatVector struct {
	ID       string                `json:"id"`
	Profile  string                `json:"profile"`
	Inputs   legacyCompatInputs    `json:"inputs"`
	Delivery legacyCompatSelectors `json:"delivery"`
	Wire     string                `json:"wire"`
}

func legacyCompatRead(t *testing.T) (legacyCompatShared, []legacyCompatVector) {
	t.Helper()
	var doc struct {
		Shared legacyCompatShared   `json:"shared"`
		Cases  []legacyCompatVector `json:"cases"`
	}
	raw, err := os.ReadFile("testdata/legacy_compat_notifications.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) != 15 {
		t.Fatalf("callback vector count = %d, want 15", len(doc.Cases))
	}
	return doc.Shared, doc.Cases
}

func (shared legacyCompatShared) signingKey() SigningKey {
	return SigningKey{ProjectID: shared.Project, Ref: shared.KeyRef, Version: shared.KeyVersion,
		Secret: []byte(shared.Secret)}
}

func (shared legacyCompatShared) usdSnapshot(input legacyCompatInputs) Snapshot {
	return Snapshot{ProjectID: shared.Project, TradeID: shared.Trade, OrderID: shared.External,
		Destination: shared.Destination, KeyRef: shared.KeyRef, KeyVersion: shared.KeyVersion,
		USD: input.SavedPrice, USDT: input.SavedActual, Recipient: input.Recipient}
}

func legacyCompatMaterialize(t *testing.T, shared legacyCompatShared, v legacyCompatVector, key SigningKey) (Message, error) {
	t.Helper()
	in := v.Inputs
	var index int64
	if in.Index != nil {
		index = *in.Index
	}
	switch v.Profile {
	case "paid-v1-bsc-usdt":
		return Freeze(shared.usdSnapshot(in), in.Tx, key)
	case "epusdt-ton-memo-v1":
		s := TONSnapshot{ProjectID: shared.Project, TradeID: shared.Trade, OrderID: shared.External,
			Destination: shared.Destination, KeyRef: shared.KeyRef, KeyVersion: shared.KeyVersion,
			USD: in.SavedPrice, Amount: in.SavedActual, AmountRaw: in.Raw, Recipient: in.Recipient, Memo: in.Memo}
		if in.Method == "ton.gram" {
			return FreezeTON(s, in.Tx, key)
		}
		if in.Method != "usdt.ton" {
			t.Fatalf("unknown TON fixture method %q", in.Method)
		}
		return FreezeTONUSDT(s, in.Tx, key)
	case "epusdt-tron-amount-v1":
		kind := "trc20_log"
		if in.Method == "tron.trx" {
			kind = "native_transfer"
		}
		return FreezeTRON(TRONSnapshot{ProjectID: shared.Project, TradeID: shared.Trade, OrderID: shared.External,
			Destination: shared.Destination, KeyRef: shared.KeyRef, KeyVersion: shared.KeyVersion,
			USD: in.SavedPrice, Method: in.Method, Contract: in.Contract, Recipient: in.Recipient,
			Amount: in.SavedActual, AmountRaw: in.Raw, TxID: in.Tx, EventKind: kind, EventIndex: int(index)}, key)
	case "epusdt-ethereum-v1":
		kind := "erc20_log"
		if in.Method == "ethereum.eth" {
			kind = "native_transfer"
			if in.Index == nil {
				index = -1
			}
		}
		return FreezeEthereum(EthereumSnapshot{ProjectID: shared.Project, TradeID: shared.Trade, OrderID: shared.External,
			Destination: shared.Destination, KeyRef: shared.KeyRef, KeyVersion: shared.KeyVersion,
			USD: in.SavedPrice, Method: in.Method, Contract: in.Contract, Recipient: in.Recipient,
			Amount: in.SavedActual, AmountRaw: in.Raw, TxID: in.Tx, EventKind: kind, EventIndex: int(index)}, key)
	case "paid-utxo":
		atoms, err := strconv.ParseInt(in.Raw, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return FreezeUTXO(UTXOSnapshot{Project: shared.Project, Trade: shared.Trade, External: shared.External,
			URL: shared.Destination, Version: shared.KeyVersion, USD: in.SavedPrice, Address: in.Recipient,
			Network: in.Network, TxID: in.Tx, Vout: uint32(index), Atoms: atoms}, key)
	case "huetix-paylink-v2":
		return legacyCompatLink(t, shared, in)
	default:
		t.Fatalf("unhandled fixture profile %q", v.Profile)
		return Message{}, nil
	}
}

func legacyCompatLink(t *testing.T, shared legacyCompatShared, in legacyCompatInputs) (Message, error) {
	t.Helper()
	ordinary := Message{ProjectID: shared.Project, TradeID: shared.Trade, KeyRef: shared.KeyRef,
		Destination: "https://ordinary.example/callback", KeyVersion: "6", Body: []byte("stock fallback")}
	paid := LinkV2Payment{EventID: in.EventID, ExternalID: in.External, Method: in.Method,
		USD: in.SavedPrice, RawAmount: in.Raw, TxID: in.Tx}
	load := func(_ context.Context, _ *sql.Tx, project, trade, external, method, usd string) (linkv2.Terms, bool, error) {
		if project != shared.Project || trade != shared.Trade || external != in.External ||
			method != in.Method || usd != in.SavedPrice {
			t.Fatal("Paylink queried a different saved order selector")
		}
		// ForSettlement resolves missing merchant references before the pure projector.
		ref := in.Reference
		if ref == "" {
			ref = external
		}
		return linkv2.Terms{Quote: in.Quote, Mode: in.HookMode, Destination: shared.Destination,
			KeyVersion: shared.KeyVersion, SigningKey: shared.Secret, Reference: ref}, true, nil
	}
	return overlayLinkV2(t.Context(), nil, ordinary, paid, load)
}

func TestLegacyCompatGoldenDeliverySelectorsAndBytes(t *testing.T) {
	shared, vectors := legacyCompatRead(t)
	for _, v := range vectors {
		t.Run(v.ID, func(t *testing.T) {
			msg, err := legacyCompatMaterialize(t, shared, v, shared.signingKey())
			if err != nil {
				t.Fatalf("production projector: %v", err)
			}
			selectors := legacyCompatSelectors{msg.ProjectID, msg.TradeID, msg.Destination, msg.KeyRef, msg.KeyVersion}
			if selectors != v.Delivery {
				t.Fatal("project, trade, destination, key reference or generation changed")
			}
			if !bytes.Equal(msg.Body, []byte(v.Wire)) {
				t.Fatalf("synthetic signed bytes differ\n got %s\nwant %s", msg.Body, v.Wire)
			}
		})
	}
}

func TestLegacyCompatGoldenDeliveryGuards(t *testing.T) {
	shared, vectors := legacyCompatRead(t)
	byID := make(map[string]legacyCompatVector, len(vectors))
	for _, v := range vectors {
		byID[v.ID] = v
	}
	zero, one := int64(0), int64(1)
	for _, tc := range []struct {
		name, base string
		change     func(*legacyCompatInputs, *SigningKey)
	}{
		{"wrong-project", "bsc-usdt-unicode", func(_ *legacyCompatInputs, k *SigningKey) {
			k.ProjectID = "prj_other"
			k.Secret = []byte("other-fixture-only-key")
		}},
		{"wrong-key-reference", "bsc-usdt-unicode", func(_ *legacyCompatInputs, k *SigningKey) { k.Ref = "other-callback" }},
		{"wrong-key-generation", "bsc-usdt-unicode", func(_ *legacyCompatInputs, k *SigningKey) { k.Version = "8" }},
		{"missing-amount", "bsc-usdt-unicode", func(in *legacyCompatInputs, _ *SigningKey) { in.SavedPrice = "" }},
		{"zero-sale", "bsc-usdt-unicode", func(in *legacyCompatInputs, _ *SigningKey) { in.SavedActual = "0.000000000000000000" }},
		{"excess-scale", "ton.gram", func(in *legacyCompatInputs, _ *SigningKey) { in.SavedActual = "2.0000000011" }},
		{"ton-raw-drift", "ton.gram", func(in *legacyCompatInputs, _ *SigningKey) { in.Raw = "2000000000" }},
		{"missing-memo", "usdt.ton", func(in *legacyCompatInputs, _ *SigningKey) { in.Memo = "" }},
		{"wrong-tron-event-position", "tron.trx", func(in *legacyCompatInputs, _ *SigningKey) { in.Index = &one }},
		{"wrong-eth-event-shape", "ethereum.eth", func(in *legacyCompatInputs, _ *SigningKey) { in.Index = &zero }},
		{"utxo-cap", "litecoin:main", func(in *legacyCompatInputs, _ *SigningKey) { in.Raw = "8400000000000001" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, found := byID[tc.base]
			if !found {
				t.Fatal("missing positive guard baseline")
			}
			key := shared.signingKey()
			tc.change(&v.Inputs, &key)
			got, err := legacyCompatMaterialize(t, shared, v, key)
			if !errors.Is(err, ErrInput) || len(got.Body) != 0 || got.Destination != "" ||
				got.ProjectID != "" || got.TradeID != "" || got.KeyRef != "" || got.KeyVersion != "" {
				t.Fatal("malformed input did not fail closed with a safe error")
			}
		})
	}
}
