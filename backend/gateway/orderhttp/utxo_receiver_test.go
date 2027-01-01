package orderhttp

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

func TestMerchantReceiverExpectation(t *testing.T) {
	for _, profile := range []struct{ method, network, address string }{
		{utxo.Bitcoin, "bitcoin:main", "bc1qrc0pu8s7rc0pu8s7rc0pu8s7rc0pu8s7clmajm"},
		{utxo.Litecoin, "litecoin:main", "ltc1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqvj308j"},
	} {
		fields := map[string]string{"trade_type": profile.method}
		if e, ok := merchantReceiverExpectation(fields); !ok || e != nil {
			t.Fatal("legacy request changed")
		}
		fields["expected_project_id"], fields["expected_network"] = projectA, profile.network
		fields["expected_address"], fields["expected_callback_version"] = profile.address, "9223372036854775807"
		want := utxo.ExpectedReceiver{ProjectID: projectA, Network: profile.network, Address: profile.address, CallbackVersion: 9223372036854775807}
		if e, ok := merchantReceiverExpectation(fields); !ok || e == nil || *e != want {
			t.Fatal("required receiver lost precision")
		}
		for _, key := range []string{"expected_address", "expected_callback_version", "expected_network", "expected_project_id"} {
			value := fields[key]
			delete(fields, key)
			if _, ok := merchantReceiverExpectation(fields); ok {
				t.Fatalf("missing %s accepted", key)
			}
			fields[key] = value
		}
		for _, version := range []string{"", "0", "01", "+1", " 1", "-1", "1.0", "1e2", "9223372036854775808"} {
			fields["expected_callback_version"] = version
			if _, ok := merchantReceiverExpectation(fields); ok {
				t.Errorf("bad version %q accepted", version)
			}
		}
	}
}

func TestMerchantReceiverGuardsDoNotFallThrough(t *testing.T) {
	e, f := buildEngine(t)
	headers := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token('a')}
	guard := `"expected_project_id":"` + projectA + `","expected_network":"bitcoin:main","expected_address":"bc1qrc0pu8s7rc0pu8s7rc0pu8s7rc0pu8s7clmajm","expected_callback_version":"7"`
	for _, extra := range []string{guard, `"expected_project_id":""`, `"expected_callback_version":7`, guard + `,"expected_callback_version":"7"`} {
		body := `{"external_order_id":"new","trade_type":"usdt.bep20","money":"0.50","fiat":"USD",` + extra + `}`
		request(t, e, "POST", checkoutOrigin+MerchantPath, body, headers, 400)
	}
	// Even a full expectation cannot activate Bitcoin on an unconfigured server.
	body := `{"external_order_id":"new","trade_type":"bitcoin.btc","payment_contract":"bitcoin-v1","money":"0.50","fiat":"USD",` + guard + `}`
	reply := request(t, e, "POST", checkoutOrigin+MerchantPath, body, headers, 400)
	if f.createCalls != 0 || strings.Contains(reply.Body.String(), "payment_url") {
		t.Fatal("guarded request reached another issuer")
	}
}

func TestVerifiedReceiverOnlyOnBoundMerchantPost(t *testing.T) {
	h := &Handler{config: Config{CheckoutOrigin: checkoutOrigin}}
	now := time.Unix(1797184800, 0).UTC()
	invoice := utxo.Invoice{Project: projectA, External: "order-1", Trade: tradeA, Method: utxo.Bitcoin, Network: "bitcoin:main",
		Address: "bc1qrc0pu8s7rc0pu8s7rc0pu8s7rc0pu8s7clmajm", Script: "0014" + strings.Repeat("1e", 20),
		CallbackVersion: 9007199254740993, Atoms: 500, USD: "0.5", Rate: "100000", Depth: 3, LastHeight: 960000, CheckedHeight: 959994,
		State: "waiting", Created: now, Expires: now.Add(time.Hour)}
	for key := range utxoBuyer(invoice) {
		switch key {
		case "verified_receiver", "project_id", "callback_version", "external_order_id", "signing_key", "destination":
			t.Fatalf("buyer exposure: %s", key)
		}
	}
	for _, verified := range []bool{true, false} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		h.sendUTXOMerchant(c, invoice, 200, verified)
		var packet struct{ Data map[string]any }
		if json.Unmarshal(w.Body.Bytes(), &packet) != nil || packet.Data["payment_url"] != checkoutOrigin+checkoutPrefix+tradeA ||
			packet.Data["amount_raw"] != "500" || packet.Data["address_raw"] != invoice.Script {
			t.Fatal("wrong checkout")
		}
		ack, ok := packet.Data["verified_receiver"].(map[string]any)
		if ok != verified || verified && (len(ack) != 2 || ack["project_id"] != projectA || ack["callback_version"] != strconv.FormatInt(invoice.CallbackVersion, 10)) {
			t.Fatal("unexpected merchant binding")
		}
	}
}
