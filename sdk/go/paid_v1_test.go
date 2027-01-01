package merchant

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Signature generated independently using the existing EPUSDT merchant
// fixture's signer, then rendered with the stock sender's sorted/escaped JSON.
const stockPaidV1Golden = `{"actual_amount":"12.31","amount":12.3,"block_transaction_id":"0xabababababababababababababababababababababababababababababababab","order_id":"demo=42\u0026batch=1","signature":"8ace86a74e2ef5548bd267947d2da2fb","status":2,"token":"0x1111111111111111111111111111111111111111","trade_id":"A1b2C3d4E5f6G7h8J9"}`

const stockPaidV1SHA = "5d01b56461f2dfae89905f84c7c097fac7eb749490282fad3b66628c08b3825e"

func stockPaidV1Binding() PaidV1Binding {
	chain := int64(56)
	contract, raw := manualFiatContract, "12310000000000000000"
	return PaidV1Binding{
		ProjectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", KeyVersion: 1,
		SigningKey: []byte("synthetic-stock-v1-A-fixture-only"),
		Saved: Order{
			TradeID: "A1b2C3d4E5f6G7h8J9", ExternalOrderID: "demo=42&batch=1",
			Address:   "0x1111111111111111111111111111111111111111",
			TradeType: defaultMethod, Fiat: "USD", Money: "12.30",
			Crypto: "USDT", Amount: "12.3100", ChainID: &chain,
			TokenContract: &contract, AmountRaw: &raw,
			ExpiredAt: 1, Status: Waiting, // late signed delivery still verifies
		},
	}
}

func stockPaidV1Request(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "https://shop.example.test/huetix/v1", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestPaidV1StockExactCallback(t *testing.T) {
	binding := stockPaidV1Binding()
	d, err := ReadPaidV1(stockPaidV1Request(stockPaidV1Golden))
	if err != nil || d.TradeIDHint() != binding.Saved.TradeID {
		t.Fatal("stock callback did not expose its isolated lookup hint")
	}
	out, err := d.Verify(binding)
	want := PaidV1Event{
		ProjectID: binding.ProjectID, TradeID: binding.Saved.TradeID,
		ExternalOrderID: binding.Saved.ExternalOrderID,
		TxHash:          "0xabababababababababababababababababababababababababababababababab",
		WireSHA256:      stockPaidV1SHA,
	}
	if err != nil || out != want {
		t.Fatal("independent signature or exact-wire fingerprint mismatch")
	}
	if leaked := fmt.Sprintf("%#v %#v", binding, d); strings.Contains(leaked, string(binding.SigningKey)) ||
		strings.Contains(leaked, binding.Saved.ExternalOrderID) {
		t.Fatal("formatter included private verification inputs")
	}

	// The legacy signature covers canonical fields; merchant-side exact
	// replay still needs to compare the original wire digest independently.
	reformatted, err := ReadPaidV1(stockPaidV1Request(" " + stockPaidV1Golden))
	if err != nil {
		t.Fatal("same supported fields did not parse")
	}
	got, err := reformatted.Verify(binding)
	if err != nil || got.TradeID != want.TradeID || got.WireSHA256 == want.WireSHA256 {
		t.Fatal("distinct original bytes did not produce a distinct digest")
	}

	for _, tt := range []struct {
		name string
		edit func(*http.Request)
	}{
		{"method", func(r *http.Request) { r.Method = http.MethodGet }},
		{"type absent", func(r *http.Request) { r.Header.Del("Content-Type") }},
		{"type repeated", func(r *http.Request) { r.Header.Add("Content-Type", "application/json") }},
		{"encoded", func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }},
		{"incomplete length", func(r *http.Request) { r.ContentLength++ }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := stockPaidV1Request(stockPaidV1Golden)
			tt.edit(r)
			if d, err := ReadPaidV1(r); err == nil || d.TradeIDHint() != "" {
				t.Fatal("invalid HTTP profile exposed a lookup hint")
			}
		})
	}
	for _, tt := range []struct{ name, body string }{
		{"missing amount", strings.Replace(stockPaidV1Golden, `"amount":12.3,`, "", 1)},
		{"wrong numeric type", strings.Replace(stockPaidV1Golden, `"amount":12.3`, `"amount":"12.3"`, 1)},
		{"duplicate field", strings.Replace(stockPaidV1Golden, `"status":2`, `"status":2,"status":2`, 1)},
		{"trailing token", stockPaidV1Golden + "{}"},
		{"oversized", strings.Repeat(" ", paidV1MaxBody) + stockPaidV1Golden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if d, err := ReadPaidV1(stockPaidV1Request(tt.body)); err == nil || d.TradeIDHint() != "" {
				t.Fatal("invalid callback body exposed a lookup hint")
			}
		})
	}
	for _, tt := range []struct {
		name string
		edit func(*PaidV1Binding)
	}{
		{"foreign shop key", func(b *PaidV1Binding) {
			b.ProjectID = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			b.SigningKey = []byte("synthetic-stock-v1-B-fixture-only")
		}},
		{"wrong key", func(b *PaidV1Binding) { b.SigningKey = []byte("wrong-synthetic") }},
		{"absent generation", func(b *PaidV1Binding) { b.KeyVersion = 0 }},
		{"another saved order", func(b *PaidV1Binding) { b.Saved.ExternalOrderID = "demo-43" }},
		{"another amount", func(b *PaidV1Binding) { b.Saved.Amount = "12.32" }},
		{"another asset", func(b *PaidV1Binding) { b.Saved.Crypto = "USDC" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := stockPaidV1Binding()
			tt.edit(&b)
			if event, err := d.Verify(b); err == nil || event != (PaidV1Event{}) {
				t.Fatal("verification disclosed evidence for a mismatching binding")
			}
		})
	}
}
