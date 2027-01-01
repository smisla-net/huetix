package delivery

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestEthereumWireDomains(t *testing.T) {
	s := EthereumSnapshot{ProjectID: "A", TradeID: "Trade1", OrderID: "demo&=1", Destination: "https://merchant.example/notify", KeyRef: "key", KeyVersion: "1", USD: "0.10", Method: "usdt.erc20", Contract: "0xdac17f958d2ee523a2206206994597c13d831ec7", Recipient: "0x" + strings.Repeat("12", 20), Amount: "0.110000", AmountRaw: "110000", TxID: "0x" + strings.Repeat("ab", 32), EventKind: "erc20_log", EventIndex: 9}
	key := SigningKey{"A", "key", "1", []byte("fixture-key")}
	freeze := func(v EthereumSnapshot) (Message, map[string]any) {
		t.Helper()
		msg, err := FreezeEthereum(v, key)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(msg.Body))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		return msg, m
	}
	m, w := freeze(s)
	// Golden EPUSDT vectors computed independently from sorted key=value
	// lexemes (including the literal &/= order ID), not by the producer.
	if w["signature"] != "7bb4bb03f9807e0f513c89d978370524" {
		t.Fatal("token signature changed")
	}
	if w["event_id"] != "ethereum-mainnet:"+s.TxID+":erc20_log:9" || w["chain_id"] != json.Number("1") || w["crypto"] != "USDT" || w["event_index"] != "9" || w["amount"] != json.Number("0.1") || w["actual_amount"] != "0.110000" || w["actual_amount_raw"] != "110000" || w["tx_hash"] != s.TxID || w["block_transaction_id"] != s.TxID {
		t.Fatal("invalid signed wire")
	}
	again, _ := freeze(s)
	if !bytes.Equal(m.Body, again.Body) {
		t.Fatal("unstable")
	}
	for _, bad := range []func(*EthereumSnapshot){
		func(q *EthereumSnapshot) { q.Contract = "0x55d398326f99059ff775485246999027b3197955" }, func(q *EthereumSnapshot) { q.AmountRaw = "0110000" }, func(q *EthereumSnapshot) { q.Amount = "0.1100001" }, func(q *EthereumSnapshot) { q.ProjectID = "B" }, func(q *EthereumSnapshot) { q.EventIndex = -1 }, func(q *EthereumSnapshot) { q.TxID = "0x" + strings.Repeat("00", 32) }, func(q *EthereumSnapshot) { q.Method = "ethereum.erc20" },
	} {
		copy := s
		bad(&copy)
		if _, e := FreezeEthereum(copy, key); e == nil {
			t.Fatal("invalid snapshot signed")
		}
	}
	s.Method = "usdc.erc20"
	s.Contract = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
	s.EventIndex = 10
	_, u := freeze(s)
	if u["crypto"] != "USDC" || u["event_id"] == w["event_id"] {
		t.Fatal("cross asset/log alias")
	}
	s.Method = "ethereum.eth"
	s.Contract = ""
	s.EventKind = "native_transfer"
	s.Amount = "0.000000000000000001"
	s.AmountRaw = "1"
	if _, err := FreezeEthereum(s, key); err == nil {
		t.Fatal("native fake ordinal accepted")
	}
	s.EventIndex = -1
	_, h := freeze(s)
	if h["signature"] != "b3f52f40e015143f75b55a0eee799433" {
		t.Fatal("native signature changed")
	}
	contract, found := h["token_contract"]
	_, hasIndex := h["event_index"]
	if !found || contract != nil || hasIndex || h["decimals"] != json.Number("18") || h["event_id"] != "ethereum-mainnet:"+s.TxID+":native_transfer" {
		t.Fatal("native shape")
	}
}
