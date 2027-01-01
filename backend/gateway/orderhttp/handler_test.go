package orderhttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

const (
	checkoutOrigin = "https://buyer.example.com"
	ownerOrigin    = "https://owner.example.com"
	projectA       = "prj_0123456789abcdef0123456789abcdef"
	projectB       = "prj_fedcba9876543210fedcba9876543210"
	tradeA         = "OrderTradeTest0001"
	tradeB         = "OrderTradeTest0002"
)

type fixture struct {
	rows         map[string]orderstore.Order
	tags         map[string]string
	ready        bool
	issueErr     error
	buyerReadErr error
	createCalls  int
	ownerRevoked bool
	revoke       bool
	confirmed    func(orderstore.Order) bool
}

func (f *fixture) Create(ctx context.Context, project string, i orderstore.Intent) (orderstore.Order, bool, error) {
	f.createCalls++
	if found, ok := f.rows[project]; ok {
		if found.PriceUSD != i.PriceUSD {
			return orderstore.Order{}, false, orderstore.ErrIntentConflict
		}
		return found, false, nil
	}
	if f.issueErr != nil {
		return orderstore.Order{}, false, f.issueErr
	}
	if !f.ready {
		return orderstore.Order{}, false, orderstore.ErrPaymentNotReady
	}
	order := orderstore.Order{
		ChainID: 56, TokenContract: "0x55d398326f99059ff775485246999027b3197955", Status: "waiting",
		ProjectID: project, ExternalOrderID: i.ExternalOrderID, PriceUSD: i.PriceUSD,
		RateUSDPerUSDT: "0.999233", PayableUSDT: "12.31", PayableRaw: "12310000000000000000",
		AmountPolicy: "m0-usdt-cent-allocation-v1", TradeID: tradeA,
		Recipient: "0x1111111111111111111111111111111111111111",
		CreatedAt: time.Unix(1796300000, 0), ExpiresAt: time.Unix(1796301200, 0),
	}
	if project == projectB {
		order.TradeID = tradeB
		order.Recipient = "0x2222222222222222222222222222222222222222"
	}
	order.PaymentURL = checkoutOrigin + checkoutPrefix + order.TradeID
	f.rows[project] = order
	return order, true, nil
}

func (f *fixture) CreateAuthorized(ctx context.Context, project string, intent orderstore.Intent, auth func(context.Context, *sql.Tx, string) error) (orderstore.Order, bool, error) {
	f.createCalls++
	if err := auth(ctx, nil, project); err != nil {
		return orderstore.Order{}, false, err
	}
	return f.Create(ctx, project, intent)
}

func (f *fixture) Get(_ context.Context, project, ref string) (orderstore.Order, error) {
	o, ok := f.rows[project]
	if !ok || o.ExternalOrderID != ref {
		return orderstore.Order{}, orderstore.ErrMissing
	}
	return o, nil
}

func (f *fixture) GetByTradeID(_ context.Context, id string) (orderstore.Order, error) {
	if f.buyerReadErr != nil {
		return orderstore.Order{}, f.buyerReadErr
	}
	for _, order := range f.rows {
		if order.TradeID == id {
			return order, nil
		}
	}
	return orderstore.Order{}, orderstore.ErrMissing
}

func (f *fixture) ListProjectOrders(_ context.Context, project string, _ int, _ *orderstore.HistoryCursor) ([]orderstore.HistoryOrder, bool, error) {
	order, ok := f.rows[project]
	if !ok {
		return nil, false, nil
	}
	return []orderstore.HistoryOrder{{ProjectID: project, ExternalOrderID: order.ExternalOrderID, TradeID: order.TradeID,
		Recipient: order.Recipient, PriceUSD: order.PriceUSD, PayableUSDT: order.PayableUSDT, Status: order.Status,
		DeliveryState: "not_started", CreatedAt: order.CreatedAt, ExpiresAt: order.ExpiresAt, PaymentURL: order.PaymentURL}}, false, nil
}

func (f *fixture) ReadProjectOrder(ctx context.Context, project, trade string) (orderstore.HistoryOrder, error) {
	rows, _, _ := f.ListProjectOrders(ctx, project, 1, nil)
	if len(rows) == 0 || rows[0].TradeID != trade {
		return orderstore.HistoryOrder{}, orderstore.ErrMissing
	}
	return rows[0], nil
}

func (f *fixture) merchantProject(_ context.Context, t string) (string, error) {
	p, ok := f.tags[t]
	if !ok {
		return "", owner.ErrUnauthorized
	}
	return p, nil
}

func token(seed byte) string {
	return "hxp1_" + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat(string(seed), 32)))
}

func buildEngine(t *testing.T) (*gin.Engine, *fixture) {
	t.Helper()
	f := &fixture{rows: make(map[string]orderstore.Order), tags: map[string]string{token('a'): projectA, token('b'): projectB}, ready: true}
	h, err := New(Config{CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin, Store: f,
		MerchantProject: f.merchantProject, MerchantReadProject: f.merchantProject,
		AuthorizeMerchantCreate: func(_ context.Context, _ *sql.Tx, token, project string) error {
			if f.revoke || f.tags[token] != project {
				return owner.ErrUnauthorized
			}
			return nil
		},
		AuthorizeOwnerCreate: func(_ context.Context, _ *sql.Tx, _ *http.Request, project string) error {
			if f.ownerRevoked || project != projectA {
				return owner.ErrUnauthorized
			}
			return nil
		},
		OwnerProject: func(r *http.Request, project string) error {
			if r.Header.Get("X-Huetix-CSRF") != "csrf-fixture" {
				return owner.ErrUnauthorized
			}
			if project != projectA {
				return owner.ErrNotFound
			}
			return nil
		},
		BuyerConfirming: func(o orderstore.Order) bool { return f.confirmed != nil && f.confirmed(o) },
		DeliveryState: func(_ context.Context, project, trade string) (string, error) {
			if project != projectA || trade != tradeA {
				t.Errorf("foreign callback lookup %s %s", project, trade)
			}
			return "acknowledged", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := gin.New()
	e.RedirectTrailingSlash = false
	// Mount the real sibling API first to catch conflicting Gin path parameters.
	(&owner.Service{}).Mount(e)
	h.Mount(e)
	return e, f
}

func request(t *testing.T, e *gin.Engine, method, target, body string, headers map[string]string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d want %d body %s", method, target, w.Code, want, w.Body.String())
	}
	return w
}

func TestCheckoutPageTemporaryFailureIsNotAMissingInvoice(t *testing.T) {
	e, f := buildEngine(t)
	if _, _, err := f.Create(context.Background(), projectA, orderstore.Intent{
		ExternalOrderID: "fixture-checkout-recovery", PriceUSD: "1",
	}); err != nil {
		t.Fatal(err)
	}
	target := checkoutOrigin + checkoutPrefix + tradeA
	f.buyerReadErr = context.DeadlineExceeded
	failed := request(t, e, http.MethodGet, target, "", nil, http.StatusServiceUnavailable)
	headers, body := failed.Header(), failed.Body.String()
	if headers.Get("Content-Type") != "text/html; charset=utf-8" ||
		headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "no-referrer" ||
		headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("Location") != "" ||
		!strings.Contains(body, "Checkout temporarily unavailable") ||
		!strings.Contains(body, "не отправляйте его повторно") ||
		!strings.Contains(body, `<a href="">Retry checkout`) ||
		strings.Contains(body, tradeA) || strings.Contains(body, "context deadline exceeded") ||
		strings.Contains(body, "<script") || strings.Contains(body, "/api/") {
		t.Fatal("admitted failure must show a safe no-data retry page, not payment details")
	}
	info := request(t, e, http.MethodPost, checkoutOrigin+infoPath, `{"trade_id":"`+tradeA+`"}`,
		map[string]string{"Content-Type": "application/json", "Origin": checkoutOrigin}, http.StatusServiceUnavailable)
	var wire map[string]json.RawMessage
	if !strings.HasPrefix(info.Header().Get("Content-Type"), "application/json") ||
		json.Unmarshal(info.Body.Bytes(), &wire) != nil || len(wire) != 2 ||
		string(wire["message"]) != `"order not available"` || string(wire["status_code"]) != "503" {
		t.Fatal("buyer Info wire contract changed")
	}
	refused := request(t, e, http.MethodGet, target, "", map[string]string{"Origin": ownerOrigin}, http.StatusNotFound)
	if refused.Body.Len() != 0 {
		t.Fatal("wrong origin must still be refused before the checkout read")
	}
	f.buyerReadErr = nil
	missing := request(t, e, http.MethodGet, checkoutOrigin+checkoutPrefix+tradeB, "", nil, http.StatusNotFound)
	if missing.Body.String() != "order not available" {
		t.Fatal("missing invoice contract changed")
	}
	retry := request(t, e, http.MethodGet, target, "", nil, http.StatusOK)
	if strings.Contains(retry.Body.String(), "Checkout temporarily unavailable") ||
		!strings.Contains(retry.Body.String(), `data-checkout-trade-binding="exact-v2"`) || len(f.rows) != 1 {
		t.Fatal("reopening the same link must resume the normal saved checkout")
	}
	// The buyer shell resolves the ID from the exact path. Verify the linked
	// JSON, rather than requiring the private handle in the template HTML.
	fresh := request(t, e, http.MethodPost, checkoutOrigin+infoPath, `{"trade_id":"`+tradeA+`"}`, map[string]string{"Content-Type": "application/json", "Origin": checkoutOrigin}, http.StatusOK)
	var saved struct {
		Data struct {
			Trade string `json:"trade_id"`
			Raw   string `json:"actual_amount_raw"`
		} `json:"data"`
	}
	if json.Unmarshal(fresh.Body.Bytes(), &saved) != nil || saved.Data.Trade != tradeA || saved.Data.Raw != f.rows[projectA].PayableRaw || len(f.rows) != 1 {
		t.Fatal("retry changed the saved order or its exact amount")
	}
}

func TestMerchantOrderAndMountedBuyerContract(t *testing.T) {
	e, f := buildEngine(t)
	merchant := func(key string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	}
	intent := `{"external_order_id":"demo-42","trade_type":"usdt.bep20","money":"12.30","fiat":"USD"}`
	post := func(body, key string, status int) *httptest.ResponseRecorder {
		return request(t, e, "POST", checkoutOrigin+MerchantPath, body, merchant(key), status)
	}
	btc := post(`{"external_order_id":"demo-btc-off","trade_type":"bitcoin.btc","money":"12.30","fiat":"USD","payment_contract":"bitcoin-regtest-p2wpkh-v1"}`, token('a'), http.StatusBadRequest)
	var refusal struct {
		Code  int             `json:"code"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(btc.Body.Bytes(), &refusal); err != nil || refusal.Code != http.StatusBadRequest ||
		refusal.Error.Code != "invalid_request" || len(refusal.Data) != 0 {
		t.Fatal("stock Bitcoin create must return a typed refusal without payment data")
	}
	if f.createCalls != 0 || len(f.rows) != 0 {
		t.Fatal("stock Bitcoin create reached an issuer")
	}

	issuedA := post(intent, token('a'), 201)
	checkMerchantEnvelope(t, issuedA)
	if !strings.Contains(issuedA.Body.String(), `"amount":"12.31"`) || !strings.Contains(issuedA.Body.String(), `"address":"0x1111111111111111111111111111111111111111"`) {
		t.Fatal(issuedA.Body.String())
	}
	request(t, e, "GET", checkoutOrigin+MerchantPath+"?external_order_id=demo-42", "", merchant(token('b')), 404)
	issuedB := post(intent, token('b'), 201)
	if !strings.Contains(issuedB.Body.String(), tradeB) || strings.Contains(issuedB.Body.String(), tradeA) {
		t.Fatal(issuedB.Body.String())
	}
	f.ready = false
	replay := post(intent, token('a'), 200)
	checkMerchantEnvelope(t, replay)
	if !strings.Contains(replay.Body.String(), tradeA) {
		t.Fatal(replay.Body.String())
	}
	conflict := post(strings.Replace(intent, "12.30", "9.99", 1), token('a'), 409)
	if !strings.Contains(conflict.Body.String(), `"code":"intent_conflict"`) {
		t.Fatal(conflict.Body.String())
	}
	f.revoke = true
	post(intent, token('a'), 401)
	post(strings.Replace(intent, `"fiat":"USD"`, `"fiat":"USD","fiat":"USD"`, 1), token('b'), 400)
	post(strings.Replace(intent, `"fiat":"USD"`, `"fiat":"USD","project_id":"other"`, 1), token('b'), 400)

	page := request(t, e, "GET", checkoutOrigin+checkoutPrefix+tradeA, "", nil, 200)
	if !strings.Contains(page.Body.String(), "exact-v2") || page.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("stock checkout shell lacks exact trade binding or cache protection")
	}
	if !strings.Contains(page.Body.String(), compatibleAssets+compatibleCheckout["checkout.mjs"].path) {
		t.Fatal("buyer shell did not load its exact client")
	}
	infoBody := `{"trade_id":"` + tradeA + `"}`
	headers := map[string]string{"Origin": checkoutOrigin, "Content-Type": "application/json"}
	checkout := request(t, e, "POST", checkoutOrigin+infoPath, infoBody, headers, 200)
	type infoReply struct {
		Data struct {
			Amount    string `json:"actual_amount"`
			Raw       string `json:"actual_amount_raw"`
			Recipient string `json:"token"`
			Expiry    int64  `json:"expired_at"`
			Status    int    `json:"status"`
		} `json:"data"`
	}
	var info infoReply
	if err := json.Unmarshal(checkout.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	saved := f.rows[projectA]
	if info.Data.Amount != saved.PayableUSDT || info.Data.Raw != saved.PayableRaw || info.Data.Recipient != saved.Recipient || info.Data.Expiry != saved.ExpiresAt.Unix() || info.Data.Status != 1 {
		t.Fatal(checkout.Body.String())
	}
	headers["Origin"] = ownerOrigin
	request(t, e, "POST", checkoutOrigin+infoPath, infoBody, headers, 404)
	headers["Origin"] = checkoutOrigin
	for state, number := range map[string]int{"expired": 3, "cancelled": 4, "paid": 2} {
		saved.Status = state
		f.rows[projectA] = saved
		terminal := request(t, e, "POST", checkoutOrigin+infoPath, infoBody, headers, 200)
		info = infoReply{}
		if json.Unmarshal(terminal.Body.Bytes(), &info) != nil || info.Data.Status != number || info.Data.Recipient != saved.Recipient || info.Data.Amount != saved.PayableUSDT || info.Data.Raw != saved.PayableRaw {
			t.Fatal(terminal.Body.String())
		}
	}
}

func TestMountedCompatibleBuyerOnlyServesPinnedAssets(t *testing.T) {
	e, f := buildEngine(t)
	f.ready = true
	if _, _, err := f.Create(context.Background(), projectA, orderstore.Intent{ExternalOrderID: "fixture", PriceUSD: "12.30"}); err != nil {
		t.Fatal(err)
	}
	page := request(t, e, "GET", checkoutOrigin+checkoutPrefix+tradeA, "", nil, 200)
	for name, asset := range compatibleCheckout {
		versioned := compatibleAssets + asset.path
		if asset.path != fmt.Sprintf("%x/%s", sha256.Sum256(asset.wire), name) {
			t.Fatal("served asset URL does not match its bytes")
		}
		if name == "checkout.css" || name == "checkout.mjs" {
			if !strings.Contains(page.Body.String(), versioned) {
				t.Fatalf("checkout did not contain %s", versioned)
			}
		} else if !bytes.Contains(compatibleCheckout["checkout.mjs"].wire, []byte(versioned)) {
			t.Fatalf("checkout imports an unpinned dependency %s", name)
		}
		res := request(t, e, "GET", checkoutOrigin+versioned, "", nil, 200)
		if !bytes.Equal(res.Body.Bytes(), asset.wire) ||
			res.Header().Get("Content-Type") != asset.mime ||
			res.Header().Get("X-Content-Type-Options") != "nosniff" ||
			res.Header().Get("Referrer-Policy") != "no-referrer" ||
			res.Header().Get("Vary") != "Origin" || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected pinned asset response: %v", res.Header())
		}
		head := request(t, e, "HEAD", checkoutOrigin+versioned, "", nil, 200)
		if head.Body.Len() != 0 || head.Header().Get("Content-Type") != asset.mime ||
			head.Header().Get("Content-Length") != fmt.Sprint(len(asset.wire)) {
			t.Fatalf("unexpected asset HEAD response: %v", head.Header())
		}
	}
	versioned := compatibleAssets + compatibleCheckout["checkout.css"].path
	for _, tc := range []struct {
		name, target string
		headers      map[string]string
	}{
		{"wrong Origin", checkoutOrigin + versioned, map[string]string{"Origin": ownerOrigin}},
		{"wrong Host", ownerOrigin + versioned, nil},
		{"noncanonical query", checkoutOrigin + versioned + "?fixture=1", nil},
		{"escaped path", checkoutOrigin + strings.Replace(versioned, ".css", "%2ecss", 1), nil},
		{"noncanonical path", checkoutOrigin + strings.Replace(versioned, "/checkout.css", "//checkout.css", 1), nil},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				denied := request(t, e, method, tc.target, "", tc.headers, 404)
				if denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("Vary") != "Origin" {
					t.Fatalf("cacheable denial: %v", denied.Header())
				}
			})
		}
	}
	for _, target := range []string{
		"/checkout/official/assets/css/checkout.css",
		"/checkout/official/assets/js/jquery.min.js",
		"/checkout/official/assets/locales/en.json",
		"/checkout/official/assets/img/bepusdt.svg",
		"/checkout/official/views/checkout.html",
		compatibleAssets + "checkout.css",
	} {
		for _, method := range []string{"GET", "HEAD"} {
			request(t, e, method, checkoutOrigin+target, "", nil, 404)
		}
	}
}

func checkMerchantEnvelope(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	var outer, fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &outer); err != nil || len(outer) != 3 ||
		json.Unmarshal(outer["data"], &fields) != nil || len(fields) != 18 ||
		string(fields["received_amount"]) != "null" || string(fields["reselect"]) != "false" {
		t.Fatalf("merchant response did not preserve its strict replay envelope: %s", response.Body.String())
	}
}

func TestOwnerCheckoutIssueAndEffectEvidence(t *testing.T) {
	e, f := buildEngine(t)
	target := ownerOrigin + "/api/admin/projects/" + projectA
	body := `{"external_order_id":"demo-42","amount":"12.30"}`
	headers := map[string]string{"Origin": ownerOrigin, "Content-Type": "application/json"}
	request(t, e, "POST", target+"/payments", body, headers, 403)
	headers["X-Huetix-CSRF"] = "csrf-fixture"
	f.ownerRevoked = true
	request(t, e, "POST", target+"/payments", body, headers, http.StatusForbidden)
	if len(f.rows) != 0 {
		t.Fatal("owner revoked between route auth and transaction created an order")
	}
	f.ownerRevoked = false

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{orderstore.ErrAmountCapacity, http.StatusConflict, "amount_capacity_exhausted"},
		{orderstore.ErrPaymentNotReady, http.StatusServiceUnavailable, "payment_not_ready"},
		{orderstore.ErrCommitUnknown, http.StatusServiceUnavailable, "payment_unconfirmed"},
	} {
		f.issueErr = tc.err
		failed := request(t, e, "POST", target+"/payments", body, headers, tc.status)
		if !strings.Contains(failed.Body.String(), `"error":{"code":"`+tc.code+`"}`) {
			t.Fatalf("owner prewrite or unknown outcome mapping: %s", failed.Body.String())
		}
	}
	f.issueErr = nil
	response := request(t, e, "POST", target+"/payments", body, headers, 201)
	if got, want := response.Body.String(), `{"code":201,"data":{"checkout_url":"`+checkoutOrigin+checkoutPrefix+tradeA+`","trade_id":"`+tradeA+`"}}`; got != want {
		t.Fatalf("owner wire %s", got)
	}
	request(t, e, "POST", target+"/payments", body, headers, 200)
	saved := f.rows[projectA]
	saved.Status = "paid"
	f.rows[projectA] = saved
	result := request(t, e, "GET", target+"/order-evidence?external_order_id=demo-42", "", headers, 200)
	if !strings.Contains(result.Body.String(), `"delivery_state":"acknowledged"`) || !strings.Contains(result.Body.String(), `"payment_state":"paid"`) {
		t.Fatal(result.Body.String())
	}
	request(t, e, "GET", ownerOrigin+"/api/admin/projects/"+projectB+"/order-evidence?external_order_id=demo-42", "", headers, 404)
	request(t, e, "POST", checkoutOrigin+"/api/admin/projects/"+projectA+"/payments", body, headers, 404)
}
