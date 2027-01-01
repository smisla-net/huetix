package paidwire

import (
	"strings"
	"testing"
)

func TestFlatReceiverVectors(t *testing.T) {
	// These expected bytes come from independent merchant acceptance fixtures.
	const project = "prj_a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	const order = "Récépissé &订单=一<2>"
	const trade = "SynthCallback00001"
	const key = "fixture-only-callback-key-A-Zero-2026"
	hexHash := func(pair string) string { return "0x" + strings.Repeat(pair, 32) }
	evmRecipient := "0x" + strings.Repeat("31", 20)
	vectors := []struct {
		id     string
		p      Payment
		encode func(Payment, []byte) ([]byte, error)
		want   string
	}{
		{
			id: "bsc-usdt-large-price",
			p: Payment{TradeID: trade, OrderID: order, USD: "9007199254740993.01", Actual: "0.000000000000000001",
				Recipient: evmRecipient, TxID: hexHash("52")},
			encode: BSCUSDT,
			want:   `{"actual_amount":"0.000000000000000001","amount":9007199254740993.01,"block_transaction_id":"0x5252525252525252525252525252525252525252525252525252525252525252","order_id":"Récépissé \u0026订单=一\u003c2\u003e","signature":"3a0acec4afcaf6725b3711484e2aebae","status":2,"token":"0x3131313131313131313131313131313131313131","trade_id":"SynthCallback00001"}`,
		},
		{
			id: "tron.trx",
			p: Payment{TradeID: trade, OrderID: order, USD: "12.3", Actual: "0.000001",
				Recipient: "TETK3PZ6nXV39WT7PwfviU9beWm95cwKRo", TxID: strings.Repeat("58", 32)},
			encode: func(p Payment, key []byte) ([]byte, error) {
				return TRON(p, TRONFields{Method: "tron.trx", AmountRaw: "1", EventKind: "native_transfer", EventIndex: 0}, key)
			},
			want: `{"actual_amount":"0.000001","actual_amount_raw":"1","amount":12.3,"block_transaction_id":"5858585858585858585858585858585858585858585858585858585858585858","decimals":6,"event_index":"0","event_kind":"native_transfer","network":"tron-mainnet","order_id":"Récépissé \u0026订单=一\u003c2\u003e","signature":"feaf8c8db2a0188b0bf0ec620ef414a4","status":2,"token":"TETK3PZ6nXV39WT7PwfviU9beWm95cwKRo","token_contract":"","trade_id":"SynthCallback00001","trade_type":"tron.trx"}`,
		},
		{
			id: "ethereum.eth",
			p: Payment{TradeID: trade, OrderID: order, USD: "12.3", Actual: "0.000000000000000001",
				Recipient: evmRecipient, TxID: hexHash("61")},
			encode: func(p Payment, key []byte) ([]byte, error) {
				return Ethereum(p, EthereumFields{
					ProjectID: project, Method: "ethereum.eth", Asset: "ETH", AmountRaw: "1",
					EventID: "ethereum-mainnet:" + p.TxID + ":native_transfer", EventKind: "native_transfer",
					Decimals: 18, EventIndex: -1,
				}, key)
			},
			want: `{"actual_amount":"0.000000000000000001","actual_amount_raw":"1","amount":12.3,"block_transaction_id":"0x6161616161616161616161616161616161616161616161616161616161616161","chain_id":1,"crypto":"ETH","decimals":18,"event_id":"ethereum-mainnet:0x6161616161616161616161616161616161616161616161616161616161616161:native_transfer","event_kind":"native_transfer","network":"ethereum-mainnet","order_id":"Récépissé \u0026订单=一\u003c2\u003e","project_id":"prj_a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1","signature":"884f7a5e84099e0fae83f6397200185e","status":2,"token":"0x3131313131313131313131313131313131313131","token_contract":null,"trade_id":"SynthCallback00001","trade_type":"ethereum.eth","tx_hash":"0x6161616161616161616161616161616161616161616161616161616161616161"}`,
		},
		{
			id: "usdt.erc20",
			p: Payment{TradeID: trade, OrderID: order, USD: "12.3", Actual: "12.300000",
				Recipient: evmRecipient, TxID: hexHash("59")},
			encode: func(p Payment, key []byte) ([]byte, error) {
				return Ethereum(p, EthereumFields{
					ProjectID: project, Method: "usdt.erc20", Asset: "USDT", AmountRaw: "12300000",
					Contract: "0xdac17f958d2ee523a2206206994597c13d831ec7", EventID: "ethereum-mainnet:" + p.TxID + ":erc20_log:0",
					EventKind: "erc20_log", Decimals: 6, EventIndex: 0,
				}, key)
			},
			want: `{"actual_amount":"12.300000","actual_amount_raw":"12300000","amount":12.3,"block_transaction_id":"0x5959595959595959595959595959595959595959595959595959595959595959","chain_id":1,"crypto":"USDT","decimals":6,"event_id":"ethereum-mainnet:0x5959595959595959595959595959595959595959595959595959595959595959:erc20_log:0","event_index":"0","event_kind":"erc20_log","network":"ethereum-mainnet","order_id":"Récépissé \u0026订单=一\u003c2\u003e","project_id":"prj_a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1","signature":"3616c0c2db757633131d3a058e370a78","status":2,"token":"0x3131313131313131313131313131313131313131","token_contract":"0xdac17f958d2ee523a2206206994597c13d831ec7","trade_id":"SynthCallback00001","trade_type":"usdt.erc20","tx_hash":"0x5959595959595959595959595959595959595959595959595959595959595959"}`,
		},
	}
	for _, v := range vectors {
		t.Run(v.id, func(t *testing.T) {
			got, err := v.encode(v.p, []byte(key))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != v.want {
				t.Fatalf("wire bytes differ\ngot  %s\nwant %s", got, v.want)
			}
		})
	}
}

func TestFlatEncodingErrorsAreRedacted(t *testing.T) {
	for _, tc := range []struct {
		name, usd, order string
	}{
		{name: "invalid JSON number", usd: "invalid-private-amount", order: "fixture"},
		{name: "missing JSON number", usd: "", order: "fixture"},
		{name: "body too large", usd: "12.3", order: strings.Repeat("fixture", 1024)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := BSCUSDT(Payment{
				TradeID: "fixture", OrderID: tc.order, USD: tc.usd, Actual: "1.1",
				Recipient: "fixture", TxID: "fixture",
			}, []byte("fixture-only-private-key"))
			if body != nil || err != errBody {
				t.Fatal("expected no body and the redacted encoding error")
			}
		})
	}
}
