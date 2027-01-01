package orderhttp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil/base58"
	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func TestTRONMountedRoutesAndMutableAuthority(t *testing.T) {
	f := &fixture{rows: map[string]orderstore.Order{}, tags: map[string]string{token('a'): projectA, token('b'): projectB}}
	addr := base58.CheckEncode([]byte(strings.Repeat("1", 20)), 0x41)
	now := time.Now().UTC().Truncate(time.Millisecond)
	sample := TRONInvoice{ProjectID: projectA, ExternalOrderID: "demo", TradeID: tradeA, Method: "usdt.trc20", Network: "tron-mainnet", TokenContract: tronUSDT, Recipient: addr, RecipientHex: "41" + strings.Repeat("31", 20), PriceUSD: "0.10", Rate: "1.001", Base: "0.10", Adjustment: "0.01", Amount: "0.11", Raw: "110000", Policy: tronPolicy, QuoteSource: "qualified-fixture-v1", Status: "waiting", PaymentURL: checkoutOrigin + checkoutPrefix + tradeA, CreatedAt: now, ExpiresAt: now.Add(20 * time.Minute), QuoteAt: now.Add(-time.Second)}
	auth := func(_ context.Context, _ *sql.Tx, t, p string) error {
		if f.tags[t] != p {
			return owner.ErrUnauthorized
		}
		return nil
	}
	mustOwner := func(r *http.Request, p string) error {
		if p != projectA || r.Header.Get("X-Fx") != "ok" || f.ownerRevoked {
			return owner.ErrUnauthorized
		}
		return nil
	}
	d := TRONDispatch{}
	rows := map[string]TRONInvoice{}
	calls := 0
	d.CreateAuthorized = func(ctx context.Context, project, method string, i orderstore.Intent, a func(context.Context, *sql.Tx, string) error) (TRONInvoice, bool, error) {
		calls++
		if err := a(ctx, nil, project); err != nil {
			return TRONInvoice{}, false, err
		}
		if prior, ok := rows[project]; ok {
			if prior.Method != method {
				return TRONInvoice{}, false, orderstore.ErrIntentConflict
			}
			return prior, false, nil
		}
		o := sample
		o.ExternalOrderID = i.ExternalOrderID
		o.Method = method
		o.ProjectID = project
		if method == "tron.trx" {
			o.TokenContract = ""
		}
		rows[project] = o
		return o, true, nil
	}
	d.Get = func(_ context.Context, p, ref string) (TRONInvoice, error) {
		o, ok := rows[p]
		if !ok || ref != o.ExternalOrderID {
			return TRONInvoice{}, orderstore.ErrMissing
		}
		return o, nil
	}
	d.GetByTrade = func(ctx context.Context, k string) (TRONInvoice, error) {
		if o, ok := rows[projectA]; ok && k == o.TradeID {
			return o, nil
		}
		return TRONInvoice{}, orderstore.ErrMissing
	}
	d.GetByProjectTrade = func(ctx context.Context, p, k string) (TRONInvoice, error) {
		o, err := d.GetByTrade(ctx, k)
		if p != o.ProjectID {
			return TRONInvoice{}, orderstore.ErrMissing
		}
		return o, err
	}
	d.ListProject = func(ctx context.Context, p string, _ int, _ *orderstore.HistoryCursor) ([]TRONInvoice, bool, error) {
		if o, ok := rows[p]; ok {
			return []TRONInvoice{o}, false, nil
		}
		return nil, false, nil
	}

	cfg := Config{CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin, Store: f, TRON: &d, MerchantProject: f.merchantProject, MerchantReadProject: f.merchantProject, AuthorizeMerchantCreate: auth, OwnerProject: mustOwner,
		AuthorizeOwnerCreate: func(_ context.Context, _ *sql.Tx, r *http.Request, p string) error { return mustOwner(r, p) }}
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	h.Mount(router)
	req := func(method, url, body string, headers map[string]string, want int) map[string]any {
		t.Helper()
		w := request(t, router, method, url, body, headers, want)
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	m := checkoutOrigin + MerchantPath
	headers := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token('a')}
	oh := map[string]string{"Content-Type": "application/json", "X-Fx": "ok"}
	body := `{"external_order_id":"demo","trade_type":"usdt.trc20","money":"0.10","fiat":"USD","payment_contract":"tron-amount-v1"}`
	check := func(v map[string]any, code string) {
		t.Helper()
		if v["error"].(map[string]any)["code"] != code {
			t.Fatalf("wrong error: %v", v)
		}
	}
	invalid := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token('z')}
	dep := strings.Replace(body, "usdt.trc20", "usdc.trc20", 1)
	check(req("POST", m, dep, invalid, 401), "credential_authentication_failed")
	check(req("POST", m, dep, headers, 400), "payment_method_deprecated")
	check(req("POST", m, strings.Replace(body, tronContract, "bad", 1), headers, 400), "payment_contract_required")
	if calls != 0 {
		t.Fatal("invalid request reached issuance")
	}
	for i, code := range []int{201, 200} {
		v := req("POST", m, body, headers, code)["data"].(map[string]any)
		if v["address"] != addr || v["amount"] != "0.11" || v["amount_raw"] != "110000" || v["chain_id"] != nil || v["memo"] != nil || v["token_contract"] != tronUSDT || v["payment_url"] != sample.PaymentURL {
			t.Fatalf("create %d %v", i, v)
		}
	}
	check(req("POST", m, strings.Replace(body, "usdt.trc20", "tron.trx", 1), headers, 409), "intent_conflict")
	req("GET", m+"?external_order_id=demo", "", headers, 200)
	req("GET", m+"?external_order_id=demo", "", map[string]string{"Authorization": "Bearer " + token('b')}, 404)
	payment := ownerOrigin + "/api/admin/projects/" + projectA + "/payments"
	ob := `{"external_order_id":"demo","trade_type":"usdt.trc20","amount":"0.10","payment_contract":"tron-amount-v1"}`
	check(req("POST", payment, strings.Replace(ob, "usdt.trc20", "usdc.trc20", 1), oh, 400), "payment_method_deprecated")
	req("POST", payment, ob, oh, 200)
	req("GET", ownerOrigin+"/api/admin/projects/"+projectA+"/orders", "", oh, 200)
	req("GET", ownerOrigin+"/api/admin/projects/"+projectA+"/orders/"+tradeA, "", oh, 200)
	req("GET", ownerOrigin+"/api/admin/projects/"+projectA+"/order-evidence?external_order_id=demo", "", oh, 200)
	w := request(t, router, "GET", sample.PaymentURL, "", nil, 200)
	if html := w.Body.String(); !strings.Contains(html, `&#34;trade_type&#34;:&#34;usdt.trc20&#34;`) ||
		!strings.Contains(html, `&#34;actual_amount_raw&#34;:&#34;110000&#34;`) ||
		!strings.Contains(html, `&#34;token&#34;:&#34;`+addr+`&#34;`) ||
		!strings.Contains(html, compatibleAssets+compatibleCheckout["checkout.mjs"].path) {
		t.Fatal("mounted checkout did not bind the exact TRON terms and buyer client")
	}
	for _, state := range []string{"waiting", "expired", "paid"} {
		o := sample
		o.Status = state
		if state == "paid" {
			o.TxID = strings.Repeat("a", 64)
		}
		rows[projectA] = o
		v := req("POST", checkoutOrigin+infoPath, `{"trade_id":"`+tradeA+`"}`, oh, 200)["data"].(map[string]any)
		if v["status"] != float64(orderStatus(state)) || v["token"] != addr || v["actual_amount_raw"] != "110000" || v["network"] != "tron-mainnet" || v["payment_uri"] != nil || v["external_order_id"] != nil {
			t.Fatalf("bad buyer %v", v)
		}
	}
	d.GetByProjectTrade = func(context.Context, string, string) (TRONInvoice, error) { f.ownerRevoked = true; return sample, nil }
	req("GET", ownerOrigin+"/api/admin/projects/"+projectA+"/orders/"+tradeA, "", oh, 403)
	f.ownerRevoked = false
	d.Get = func(context.Context, string, string) (TRONInvoice, error) {
		o := sample
		o.ProjectID = projectB
		return o, nil
	}
	req("GET", m+"?external_order_id=demo", "", headers, 503)
	d.GetByTrade = func(context.Context, string) (TRONInvoice, error) { return sample, errors.New("pg timeout") }
	req("POST", checkoutOrigin+infoPath, `{"trade_id":"`+tradeA+`"}`, oh, 503)
}
