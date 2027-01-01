package delivery

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcutil/base58"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
)

func TestTRONFrozenWireBindsNetworkAssetAndEvent(t *testing.T) {
	s := TRONSnapshot{ProjectID: "prj-a", TradeID: "trade-a", OrderID: "demo-42", Destination: "https://receiver.example.org/callback",
		KeyRef: "project-callback", KeyVersion: "1", USD: "0.10", Method: "usdt.trc20", Contract: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t",
		Recipient: base58.CheckEncode(bytes.Repeat([]byte{0x12}, 20), 0x41), Amount: "0.10", AmountRaw: "100000",
		TxID: strings.Repeat("ab", 32), EventKind: "trc20_log", EventIndex: 9}
	key := SigningKey{ProjectID: s.ProjectID, Ref: s.KeyRef, Version: s.KeyVersion, Secret: []byte("test-tron-callback-secret")}
	original, err := FreezeTRON(s, key)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := FreezeTRON(s, key)
	if err != nil || !bytes.Equal(original.Body, retry.Body) {
		t.Fatal("frozen producer is not deterministic")
	}
	d := json.NewDecoder(bytes.NewReader(original.Body))
	d.UseNumber()
	fields := map[string]any{}
	if err = d.Decode(&fields); err != nil {
		t.Fatal(err)
	}
	sig, ok := fields["signature"].(string)
	delete(fields, "signature")
	if !ok || !merchanttest.VerifyFlatSignature(fields, string(key.Secret), sig) || fields["actual_amount"] != "0.10" ||
		fields["network"] != "tron-mainnet" || fields["decimals"] != json.Number("6") || fields["event_index"] != "9" ||
		fields["actual_amount_raw"] != "100000" || fields["token_contract"] != s.Contract {
		t.Fatal(fields)
	}
	for _, f := range []string{"network", "trade_type", "decimals", "actual_amount_raw", "token_contract", "event_kind", "event_index"} {
		before := fields[f]
		fields[f] = "different"
		if merchanttest.VerifyFlatSignature(fields, string(key.Secret), sig) {
			t.Errorf("%s not covered by signature", f)
		}
		fields[f] = before
	}
	second := s
	second.EventIndex++
	newLog, e := FreezeTRON(second, key)
	if e != nil || bytes.Equal(newLog.Body, original.Body) {
		t.Fatal("same tx with a distinct log collapsed")
	}
	second.AmountRaw = "100001"
	if _, e = FreezeTRON(second, key); e == nil {
		t.Fatal("inconsistent atomic units signed")
	}
	native := s
	native.Method = "tron.trx"
	native.Contract = ""
	native.EventKind = "native_transfer"
	native.EventIndex = 0
	if _, e = FreezeTRON(native, key); e != nil {
		t.Fatal(e)
	}
	native.EventIndex = 1
	if _, e = FreezeTRON(native, key); e == nil {
		t.Fatal("unsupported native ordinal signed")
	}
}
