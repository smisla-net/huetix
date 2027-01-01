package orderhttp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestBuyerHistoryAndScopedConfirmation(t *testing.T) {
	e, f := buildEngine(t)
	now := time.Now().UTC().Truncate(time.Second)
	saved := orderstore.Order{
		TradeID: tradeA, ProjectID: projectA, ExternalOrderID: "private reference",
		Recipient: "0x1111111111111111111111111111111111111111", ChainID: orderstore.ChainID,
		TokenContract: orderstore.TokenContract, CreatedAt: now.Add(-time.Minute + 125*time.Millisecond),
		ExpiresAt: now.Add(time.Minute + 750*time.Millisecond), StartHeight: 123, CallbackVersion: 13,
		PriceUSD: "12.30", PayableUSDT: "12.310000000000000001", PayableRaw: "12310000000000000001",
		AmountPolicy: "legacy-half-up18", RateUSDPerUSDT: "0.999", Status: "waiting",
	}
	other := saved
	other.TradeID, other.ProjectID, other.Recipient = tradeB, projectB, "0x2222222222222222222222222222222222222222"
	f.rows[projectB] = other
	calls := 0
	hasObservation := false
	f.confirmed = func(order orderstore.Order) bool {
		calls++
		return hasObservation && order == saved
	}
	head := map[string]string{"Origin": checkoutOrigin, "Content-Type": "application/json"}
	check := func(order orderstore.Order, wantStatus int, wantConfirmation string, wantCalls int) {
		t.Helper()
		f.rows[order.ProjectID] = order
		route := checkoutOrigin + checkoutPrefix + order.TradeID
		page := request(t, e, "GET", route, "", nil, 200)
		if page.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("buyer HTML may be cached")
		}
		res := request(t, e, "POST", checkoutOrigin+infoPath, `{"trade_id":"`+order.TradeID+`"}`, head, 200)
		var raw struct{ Data json.RawMessage }
		var got buyerInfo
		if json.Unmarshal(res.Body.Bytes(), &raw) != nil || json.Unmarshal(raw.Data, &got) != nil ||
			got.TradeID != order.TradeID || got.Status != wantStatus || got.Token != order.Recipient ||
			got.ActualAmount != order.PayableUSDT || got.ActualAmountRaw != order.PayableRaw || got.Money != order.PriceUSD ||
			got.AmountPolicy != order.AmountPolicy || got.Reselect || got.Network == nil || got.TradeType != "usdt.bep20" || got.Fiat != "USD" ||
			got.CreatedAt != order.CreatedAt.Unix() || got.ExpiredAt != order.ExpiresAt.Unix() ||
			got.CreatedAtUTC != order.CreatedAt.UTC().Format(time.RFC3339Nano) || got.ExpiredAtUTC != order.ExpiresAt.UTC().Format(time.RFC3339Nano) ||
			got.ConfirmationState != wantConfirmation || res.Header().Get("Cache-Control") != "no-store" || calls != wantCalls {
			t.Fatalf("buyer projection or observer scope: %s (calls %d want %d)", res.Body.String(), calls, wantCalls)
		}
		var public map[string]json.RawMessage
		if err := json.Unmarshal(raw.Data, &public); err != nil {
			t.Fatal(err)
		}
		for _, private := range []string{"project_id", "external_order_id", "callback_version", "signing_key", "tx_hash", "rate_usd_per_usdt"} {
			if _, ok := public[private]; ok {
				t.Fatal("buyer reply contains private data:", private)
			}
		}
		const legacyNetwork = `{"alias":"USDT・BEP20","name":"Bsc","crypto":"USDT","network":"bsc"}`
		if !bytes.Equal(public["network"], []byte(legacyNetwork)) {
			t.Fatal("buyer network metadata shape changed")
		}
		if _, ok := public["confirmation_state"]; ok != (wantConfirmation != "") {
			t.Fatal("negative observations must omit confirmation_state")
		}
	}
	check(saved, 1, "", 1)
	hasObservation = true
	check(saved, 1, "confirming", 2)
	check(other, 1, "", 3)
	ended := saved
	ended.ExpiresAt = now.Add(-time.Second)
	check(ended, 1, "", 3) // defense if a previously read waiting row expired during the response
	for _, terminal := range []struct {
		state string
		code  int
	}{{"expired", 3}, {"paid", 2}, {"cancelled", 4}} {
		ended.Status = terminal.state
		check(ended, terminal.code, "", 3)
	}
	request(t, e, "POST", checkoutOrigin+infoPath, `{"trade_id":"`+tradeA+`","confirmation_state":"confirming"}`, head, http.StatusBadRequest)
	if calls != 3 {
		t.Fatal("a request field invoked the observer")
	}
}
