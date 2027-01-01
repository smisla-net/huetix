package orderhttp

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestOwnerOrderHistoryContract(t *testing.T) {
	e, store := buildEngine(t)
	path := ownerOrigin + "/api/admin/projects/" + projectA + "/orders"
	headers := map[string]string{"X-Huetix-CSRF": "csrf-fixture"}
	if w := request(t, e, http.MethodGet, path, "", headers, 200); w.Body.String() != `{"code":200,"data":{"next_cursor":null,"orders":[]}}` {
		t.Fatal(w.Body.String())
	}
	store.ready = false
	trustedURL := checkoutOrigin + checkoutPrefix + tradeA
	store.rows[projectA] = orderstore.Order{
		ProjectID: projectA, ExternalOrderID: "demo-42", TradeID: tradeA,
		PayableUSDT: "12.309999999999999999", PriceUSD: "12.30", Status: "waiting",
		Recipient: "0x1111111111111111111111111111111111111111", CreatedAt: time.Unix(1796300000, 123000).UTC(),
		ExpiresAt: time.Unix(1796301200, 123000).UTC(), PaymentURL: trustedURL,
	}
	w := request(t, e, http.MethodGet, path+"?limit=1", "", headers, 200)
	var wire struct {
		Code int `json:"code"`
		Data struct {
			Orders     []ownerHistoryOrder `json:"orders"`
			NextCursor *string             `json:"next_cursor"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Code != 200 || len(wire.Data.Orders) != 1 || wire.Data.NextCursor != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Body.String())
	}
	row := wire.Data.Orders[0]
	if row.ProjectID != projectA || row.ExternalOrderID != "demo-42" || row.TradeID != tradeA || row.Amount != "12.309999999999999999" ||
		row.Money != "12.30" || row.Address != store.rows[projectA].Recipient || row.PaymentState != "waiting" || row.DeliveryState != "not_started" ||
		row.CheckoutURL == nil || *row.CheckoutURL != trustedURL || !row.CreatedAt.Equal(store.rows[projectA].CreatedAt) {
		t.Fatalf("unexpected history row: %+v", row)
	}
	if denied := request(t, e, http.MethodGet, path, "", nil, 403); !strings.Contains(denied.Body.String(), `"auth.session_expired"`) {
		t.Fatal(denied.Body.String())
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=1&limit=2", "cursor=garbage", "project_id=" + projectB,
		"cursor=" + historyCursor(projectB, row.CreatedAt, tradeB)} {
		request(t, e, http.MethodGet, path+"?"+query, "", headers, 400)
	}
	request(t, e, http.MethodGet, ownerOrigin+"/api/admin/projects/"+projectB+"/orders", "", headers, 404)
	request(t, e, http.MethodGet, checkoutOrigin+"/api/admin/projects/"+projectA+"/orders", "", headers, 404)
	detail := request(t, e, http.MethodGet, path+"/"+tradeA, "", headers, 200)
	var detailWire struct {
		Data struct {
			ownerHistoryOrder
			ExpiresAt time.Time `json:"expires_at"`
			TxHash    *string   `json:"tx_hash"`
		} `json:"data"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &detailWire); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(detailWire.Data.ownerHistoryOrder, row) || !detailWire.Data.ExpiresAt.Equal(store.rows[projectA].ExpiresAt) ||
		detailWire.Data.TxHash != nil || !strings.Contains(detail.Body.String(), `"tx_hash":null`) {
		t.Fatal(detail.Body.String())
	}
	request(t, e, http.MethodGet, path+"/"+tradeA+"?limit=1", "", headers, 400)
	request(t, e, http.MethodGet, path+"/"+tradeB, "", headers, 404)
	for _, tc := range []struct{ name, savedURL string }{
		{"previous checkout origin", "https://previous.example.com" + checkoutPrefix + tradeA},
		{"invalid URL", "javascript:alert(1)"},
		{"different trade", checkoutOrigin + checkoutPrefix + tradeB},
		{"noncanonical path", trustedURL + "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := store.rows[projectA]
			order.PaymentURL = tc.savedURL
			store.rows[projectA] = order
			for _, target := range []string{path, path + "/" + tradeA} {
				got := request(t, e, http.MethodGet, target, "", headers, 200).Body.String()
				if !strings.Contains(got, `"checkout_url":null`) || !strings.Contains(got, `"amount":"12.309999999999999999"`) ||
					!strings.Contains(got, `"trade_id":"`+tradeA+`"`) || strings.Contains(got, tc.savedURL) {
					t.Fatal(got)
				}
			}
		})
	}
}
