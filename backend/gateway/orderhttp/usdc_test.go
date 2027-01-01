package orderhttp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

const (
	usdcFixtureOrigin = "https://buyer.example.org"
	usdcFixtureRef    = "shared-order"
	usdcFixtureA      = "prj_11111111111111111111111111111111"
	usdcFixtureB      = "prj_22222222222222222222222222222222"
	usdcFixtureTradeA = "111111111111111111"
	usdcFixtureTradeB = "222222222222222222"
	usdcFixtureToA    = "0x1111111111111111111111111111111111111111"
	usdcFixtureToB    = "0x2222222222222222222222222222222222222222"
)

func usdcHTTPInvoice() usdcstore.Invoice {
	// These exact amount/raw spellings are also asserted by the real issuer's
	// PostgreSQL test. No exchange rate, wallet or live endpoint is used here.
	at := time.Date(2026, 12, 4, 4, 58, 0, 0, time.UTC)
	return usdcstore.Invoice{
		ProjectID: usdcFixtureA, ExternalID: usdcFixtureRef, TradeID: usdcFixtureTradeA,
		Method: usdcstore.Method, Contract: usdcstore.Contract, ChainID: 56, Decimals: usdcstore.Decimals,
		Recipient: usdcFixtureToA, PriceUSD: "12.50", RateUSDPerUSDC: "1.00",
		Amount: "12.50", RawAmount: "12500000000000000000",
		AmountPolicy: usdcstore.AmountPolicy, CallbackProfile: usdcstore.CallbackProfile,
		PaymentURL: usdcFixtureOrigin + checkoutPrefix + usdcFixtureTradeA,
		Status:     "waiting", CreatedAt: at, ExpiresAt: at.Add(20 * time.Minute),
	}
}

type testUSDCBuyerEnvelope struct {
	StatusCode int           `json:"status_code"`
	Message    string        `json:"message"`
	Data       buyerUSDCInfo `json:"data"`
	RequestID  string        `json:"request_id"`
}

func usdcBuyerHTTP(t *testing.T, tradeID string, o usdcstore.Invoice) *httptest.ResponseRecorder {
	t.Helper()
	// Non-registered local handler for the typed producer/consumer boundary.
	// The stock owner's and merchant's auth/router remain outside this slice.
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TradeID string `json:"trade_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		view, ok := usdcBuyerWire(body.TradeID, o)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(testUSDCBuyerEnvelope{StatusCode: 200, Message: "success", Data: view}); err != nil {
			t.Fatal(err)
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, infoPath, strings.NewReader(`{"trade_id":"`+tradeID+`"}`)))
	return w
}

func TestUSDCBuyerHTTPExactAllStates(t *testing.T) {
	o := usdcHTTPInvoice()
	want := map[string]any{
		"trade_id": o.TradeID, "status": float64(1), "reselect": false,
		"network":    map[string]any{"network": "bsc", "crypto": "USDC", "name": "USDC (BEP20)"},
		"trade_type": "usdc.bep20", "fiat": "USD", "money": "12.50", "token": o.Recipient,
		"actual_amount": "12.50", "actual_amount_raw": "12500000000000000000",
		"amount_policy": "m0-usdc-cent-allocation-v1",
		"created_at":    float64(o.CreatedAt.Unix()), "expired_at": float64(o.ExpiresAt.Unix()),
		"created_at_utc": "2026-12-04T04:58:00Z", "expired_at_utc": "2026-12-04T05:18:00Z",
		"chain_id": float64(56), "token_contract": "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d", "decimals": float64(18),
	}
	for _, state := range []struct {
		label  string
		status float64
	}{{"waiting", 1}, {"paid", 2}, {"expired", 3}, {"cancelled", 4}} {
		t.Run(state.label, func(t *testing.T) {
			o.Status, want["status"] = state.label, state.status
			w := usdcBuyerHTTP(t, usdcFixtureTradeA, o)
			var got map[string]any
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
				!reflect.DeepEqual(got, map[string]any{"status_code": float64(200), "message": "success", "data": want, "request_id": ""}) {
				t.Fatalf("wrong or extra keys, new quote, wrong status, or private values: %d %s", w.Code, w.Body.String())
			}
		})
	}
	if bad := usdcBuyerHTTP(t, usdcFixtureTradeB, o); bad.Code != 503 || bad.Body.Len() != 0 {
		t.Fatalf("buyer trade mismatch projected a different order: %d %s", bad.Code, bad.Body.String())
	}
}

func TestUSDCBuyerHTTPRejectInconsistentStoredRecord(t *testing.T) {
	for name, mutate := range map[string]func(*usdcstore.Invoice){
		"old_USDT":    func(o *usdcstore.Invoice) { o.Method = "usdt.bep20" },
		"old_TON":     func(o *usdcstore.Invoice) { o.Method = "usdt.ton" },
		"wrong_chain": func(o *usdcstore.Invoice) { o.ChainID = 1 },
		"wrong_pin":   func(o *usdcstore.Invoice) { o.Contract = orderstore.TokenContract },
		"wrong_scale": func(o *usdcstore.Invoice) { o.Decimals = 6 },
		"wrong_raw":   func(o *usdcstore.Invoice) { o.RawAmount = "12500000000000000001" },
		"raw_padding": func(o *usdcstore.Invoice) { o.RawAmount = "0" + o.RawAmount },
		"exponent":    func(o *usdcstore.Invoice) { o.Amount = "1.25e1" },
		"same_token":  func(o *usdcstore.Invoice) { o.Recipient = o.Contract },
		"USDT_token":  func(o *usdcstore.Invoice) { o.Recipient = orderstore.TokenContract },
		"zero_wallet": func(o *usdcstore.Invoice) { o.Recipient = "0x" + strings.Repeat("0", 40) },
		"bad_policy":  func(o *usdcstore.Invoice) { o.AmountPolicy = orderstoreLegacyAmountPolicy },
		"bad_state":   func(o *usdcstore.Invoice) { o.Status = "confirming" },
		"bad_window":  func(o *usdcstore.Invoice) { o.ExpiresAt = o.CreatedAt },
		"bad_profile": func(o *usdcstore.Invoice) { o.CallbackProfile = "" },
		"overflow": func(o *usdcstore.Invoice) {
			o.Amount = "115792089237316195423570985008687907853269984665640564039458.00"
			o.RawAmount = "115792089237316195423570985008687907853269984665640564039458000000000000000000"
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := usdcHTTPInvoice()
			mutate(&o)
			w := usdcBuyerHTTP(t, o.TradeID, o)
			if w.Code != 503 || w.Body.Len() != 0 {
				t.Fatalf("invalid row produced public JSON: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

const orderstoreLegacyAmountPolicy = "legacy-half-up18"

func TestUSDCOwnerAndMerchantWireScoped(t *testing.T) {
	h := Handler{config: Config{CheckoutOrigin: usdcFixtureOrigin}}
	a := usdcHTTPInvoice()
	b := a
	b.ProjectID, b.TradeID, b.Recipient = usdcFixtureB, usdcFixtureTradeB, usdcFixtureToB
	b.PaymentURL = usdcFixtureOrigin + checkoutPrefix + b.TradeID
	for _, o := range []usdcstore.Invoice{a, b} {
		m, ok := h.usdcMerchantWire(o.ProjectID, usdcFixtureRef, o)
		if !ok || m.TradeID != o.TradeID || m.PaymentURL != o.PaymentURL || m.Address != o.Recipient ||
			m.Amount != "12.50" || m.AmountRaw != "12500000000000000000" || m.Network != "bsc" || m.Crypto != "USDC" ||
			m.TradeType != o.Method || m.ChainID != 56 || m.TokenContract != o.Contract || m.Decimals != 18 || m.RateUnit != "USD/USDC" {
			t.Fatalf("merchant projection: %+v / %t", m, ok)
		}
		post, ok := h.usdcMerchantCreateWire(o.ProjectID, usdcFixtureRef, o)
		mp, mpErr := json.Marshal(post)
		mg, mgErr := json.Marshal(m)
		if !ok || mpErr != nil || mgErr != nil ||
			!bytes.Contains(mp, []byte(`"received_amount":null`)) || bytes.Contains(mg, []byte(`"received_amount"`)) ||
			bytes.Contains(mp, []byte(o.CallbackProfile)) || bytes.Contains(mp, []byte(`"project_id"`)) {
			t.Fatalf("merchant POST/GET contract/privacy: %s / %s", mp, mg)
		}
		created, ok := h.usdcOwnerCreate(o.ProjectID, usdcFixtureRef, o)
		if !ok || created.CheckoutURL != o.PaymentURL || created.Address != o.Recipient {
			t.Fatalf("owner create projection: %+v / %t", created, ok)
		}
		history, ok := h.usdcOwnerHistory(o.ProjectID, "", "not_started", o)
		if !ok || history.ProjectID != o.ProjectID || history.ExternalOrderID != usdcFixtureRef || history.TradeID != o.TradeID ||
			history.CheckoutURL == nil || *history.CheckoutURL != o.PaymentURL || history.AmountRaw != o.RawAmount ||
			history.Address != o.Recipient || history.Decimals != 18 || history.TokenContract != o.Contract {
			t.Fatalf("owner history projection: %+v / %t", history, ok)
		}
	}
	if _, ok := h.usdcMerchantWire(a.ProjectID, a.ExternalID, b); ok {
		t.Fatal("a same reference from a different project crossed the merchant boundary")
	}
	if _, ok := h.usdcMerchantWire(a.ProjectID, "other-ref", a); ok {
		t.Fatal("a different external reference crossed the merchant boundary")
	}
	if _, ok := h.usdcOwnerCreate(a.ProjectID, a.ExternalID, b); ok {
		t.Fatal("a same reference from a different project crossed owner create")
	}
	if _, ok := h.usdcOwnerHistory(a.ProjectID, "", "not_started", b); ok {
		t.Fatal("a row from a different project entered owner list")
	}
	if _, ok := h.usdcOwnerHistory(a.ProjectID, b.TradeID, "not_started", a); ok {
		t.Fatal("a different trade entered owner detail")
	}
	if _, ok := h.usdcOwnerHistory(a.ProjectID, a.TradeID, "acknowledged", a); ok {
		t.Fatal("waiting row invented merchant credit")
	}
	paid := a
	paid.Status = "paid"
	if detail, ok := h.usdcOwnerHistory(a.ProjectID, a.TradeID, "retry", paid); !ok || detail.PaymentState != "paid" || detail.DeliveryState != "retry" {
		t.Fatalf("paid and delivery statuses must remain distinct: %+v / %t", detail, ok)
	}
	a.PaymentURL = "https://retired.example.org" + checkoutPrefix + a.TradeID
	if _, ok := h.usdcMerchantWire(a.ProjectID, a.ExternalID, a); ok {
		t.Fatal("merchant must not return an untrusted payment URL")
	}
	if _, ok := h.usdcOwnerCreate(a.ProjectID, a.ExternalID, a); ok {
		t.Fatal("owner create must not return an untrusted payment URL")
	}
	if history, ok := h.usdcOwnerHistory(a.ProjectID, a.TradeID, "not_started", a); !ok || history.CheckoutURL != nil {
		t.Fatalf("history should survive retired checkout without returning its link: %+v / %t", history, ok)
	}
}

func TestUSDCBuyerJSONToCheckoutQR(t *testing.T) {
	for _, status := range []string{"waiting", "expired", "paid", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			o := usdcHTTPInvoice()
			o.Status = status
			w := usdcBuyerHTTP(t, o.TradeID, o)
			if w.Code != 200 {
				t.Fatalf("HTTP status %d", w.Code)
			}
			checkBSCBuyerQR(t, "usdc.bep20", status, w.Body.Bytes())
		})
	}
}
