package delivery

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
	ta "github.com/xssnick/tonutils-go/address"
)

func TestTONUsesFrozenSharedSignatureWithTypedProfile(t *testing.T) {
	s := TONSnapshot{ProjectID: "prj-a", TradeID: "trade-a", OrderID: "demo-42", Destination: "https://receiver.example.org/callback", KeyRef: "project-callback", KeyVersion: "1",
		USD: "10.00", Amount: "3.333333334", AmountRaw: "3333333334", Recipient: ta.NewAddress(0, 0, bytes.Repeat([]byte{0x11}, 32)).Bounce(false).String(),
		Memo: "42651839"}
	key := SigningKey{ProjectID: s.ProjectID, Ref: s.KeyRef, Version: s.KeyVersion, Secret: []byte("test-ton-callback-secret")}
	receiving := strings.Repeat("31", 32)
	msg, e := FreezeTON(s, receiving, key)
	if e != nil {
		t.Fatal(e)
	}
	d := json.NewDecoder(bytes.NewReader(msg.Body))
	d.UseNumber()
	var m map[string]any
	if e = d.Decode(&m); e != nil {
		t.Fatal(e)
	}
	sign, ok := m["signature"].(string)
	delete(m, "signature")
	if !ok || len(m) != 12 || !merchanttest.VerifyFlatSignature(m, string(key.Secret), sign) || m["amount"] != json.Number("10") || m["decimals"] != json.Number("9") ||
		m["trade_type"] != "ton.gram" || m["network"] != "ton-mainnet" || m["memo"] != s.Memo || m["actual_amount_raw"] != s.AmountRaw || m["block_transaction_id"] != receiving {
		t.Fatal(m)
	}
	m["memo"] = "83916274"
	if merchanttest.VerifyFlatSignature(m, string(key.Secret), sign) {
		t.Fatal("memo missing from signature")
	}
	s.AmountRaw = "3333333333"
	if _, e = FreezeTON(s, receiving, key); e == nil {
		t.Fatal("inconsistent atomic units signed")
	}
}
