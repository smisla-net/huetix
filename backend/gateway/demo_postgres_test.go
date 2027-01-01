package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/static"
	"golang.org/x/crypto/bcrypt"
)

type forbidDemoSend struct{ t *testing.T }

func (s forbidDemoSend) Send(context.Context, delivery.Message) delivery.Result {
	s.t.Fatal("local receipt attempted HTTP delivery")
	return delivery.TransportFailure
}

// Run in the same disposable loopback-only PostgreSQL fixture as issuance,
// with the sealed buyer assets embedded. No external source or funds.
func TestDemoMountedPostgres(t *testing.T) {
	migrate, runtime := prepareWorkspaceIssuanceDB(t)
	ctx := t.Context()
	const (
		operator   = "demo-owner"
		credential = "synthetic-demo-test-login"
		admin      = "https://admin.example.org"
		demo       = "https://demo.example.org"
		payment    = "https://pay.example.org"
		path       = "/api/admin/workspace/demo"
		session    = "/api/demo/session"
		invoices   = "/api/demo/invoices"
		pricePath  = "/api/demo/invoice-price"
	)
	address := "0x" + strings.Repeat("1", 40)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := migrate.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte(credential), bcrypt.DefaultCost)
	key := bytes.Repeat([]byte{7}, 32)
	var staleMarket bool
	var duringPrice func()
	sources := &owner.NetworkSources{Key: key, Market: func(context.Context) map[string]owner.MarketRate {
		if duringPrice != nil {
			duringPrice()
		}
		now := time.Now().UTC()
		if staleMarket {
			now = now.Add(-6 * time.Minute)
		}
		return map[string]owner.MarketRate{
			"usdt.bep20":     {Rate: "1.25", Source: "synthetic-market", Observed: now},
			"usdt.bep20/EUR": {Rate: "1.60", Source: "synthetic-fx", Observed: now},
		}
	}}
	profile := HTTPConfig{DemoOrigin: demo, CheckoutOrigin: payment, OwnerOrigin: admin}
	auth, err := owner.New(runtime, owner.Config{Origin: admin, CheckoutOrigin: payment, DemoOrigin: demo, InvoiceOnlyCheckout: profile.InvoiceOnlyCheckout(), Username: operator, PasswordHash: string(hash), EnablePayments: true, Sources: sources})
	if err != nil {
		t.Fatal(err)
	}
	ready := true
	var duringReadiness func()
	store := &orderstore.Store{DB: runtime, CheckoutOrigin: payment, Ready: func(context.Context, string) (bool, error) {
		if duringReadiness != nil {
			duringReadiness()
		}
		return ready, nil
	}, Quote: func(context.Context) (orderstore.Quote, error) {
		return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "demo-fixture", ObservedAt: time.Now().UTC()}, nil
	}}
	assets, err := static.BuyerAssets()
	if err != nil {
		t.Fatal(err)
	}
	api, err := orderhttp.New(orderhttp.Config{Store: store, BuyerUIAssets: assets, DemoCheckout: profile.InvoiceOnlyCheckout(), ManagedLinkIssuance: true, CheckoutOrigin: payment, OwnerOrigin: admin,
		MerchantProject: auth.MerchantProject, AuthorizeMerchantCreate: auth.AuthorizeMerchantCreate, OwnerProject: auth.AuthorizeOwner, AuthorizeOwnerCreate: auth.AuthorizeOwnerCreate})
	if err != nil {
		t.Fatal(err)
	}
	ownerRouter := gin.New()
	auth.Mount(ownerRouter)
	api.MountBuyer(ownerRouter)
	displayRate := owner.MarketRate{Rate: "0.98", Source: "synthetic-display", Observed: time.Now()}
	restart := func() *gin.Engine {
		r := gin.New()
		if err := api.MountDemo(r, demo, operator, key, auth.DemoInvoicePrice, func() owner.MarketRate { return displayRate }); err != nil {
			t.Fatal(err)
		}
		return r
	}
	guests := restart()
	ordinary := false
	requestContext := ctx
	type client struct {
		csrf   string
		cookie *http.Cookie
	}
	call := func(who *client, host, endpoint string, body any, status int) map[string]any {
		t.Helper()
		route := demoHosts(profile, api, ownerRouter, guests)
		if ordinary {
			route = ownerRouter
		}
		header := "X-Huetix-CSRF"
		if host == demo {

			header = "X-Demo-CSRF"
		}
		method := http.MethodGet
		var raw []byte
		if body != nil {
			method = http.MethodPost
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequestWithContext(requestContext, method, host+endpoint, bytes.NewReader(raw))
		req.TLS = &tls.ConnectionState{}
		req.RequestURI = endpoint
		req.URL.Scheme, req.URL.Host = "", ""
		req.RemoteAddr = "127.0.0.1:55431"
		if body != nil {
			req.Header.Set("Origin", host)
			req.Header.Set("Content-Type", "application/json")
		}
		if who.cookie != nil {
			req.AddCookie(who.cookie)
			req.Header.Set(header, who.csrf)
		}
		w := httptest.NewRecorder()
		route.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s HTTP %d want %d: %.120s", method, endpoint, w.Code, status, w.Body.String())
		}
		if !ordinary && host == payment && status == 200 {
			if !strings.Contains(w.Body.String(), `<meta name="huetix-demo" content="payment">`) || !strings.Contains(w.Body.String(), `content="Demo store"`) {
				t.Fatal("checkout warning missing")
			}
			return nil
		}
		var result map[string]any
		if status >= 400 {
			if endpoint == pricePath || status == http.StatusServiceUnavailable {
				_ = json.Unmarshal(w.Body.Bytes(), &result)
			}
			return result
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid response")
		}
		if cookies := w.Result().Cookies(); len(cookies) > 0 {
			who.cookie = cookies[0]
		}
		if host == admin || ordinary {
			return result["data"].(map[string]any)
		}
		if v, ok := result["csrf"].(string); ok {
			who.csrf = v
		}
		if strings.Contains(w.Body.String(), "shop.example.org") || strings.Contains(w.Body.String(), "synthetic-demo-signing") {
			t.Fatal("guest disclosed private settings")
		}
		return result
	}
	operatorSession := &client{}
	operatorSession.csrf = call(operatorSession, admin, "/api/auth/login", gin.H{"username": operator, "password": credential}, 200)["csrf_token"].(string)
	project := call(operatorSession, admin, "/api/admin/projects", gin.H{"name": "Demo store"}, 201)["project_id"].(string)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, address, project)
	exec(`UPDATE huetix_m0.projects SET current_address=$2 WHERE id=$1`, project, address)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,101,$2,true)`, address, "0x"+strings.Repeat("a", 64))
	enter := func() *client {
		guest := &client{}
		call(guest, demo, session, nil, 200)
		call(guest, demo, session, gin.H{}, 200)
		return guest
	}
	first, second := enter(), enter()
	priceRequest := gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": "8.00"}
	notEntered := &client{}
	call(notEntered, demo, session, nil, 200)
	call(notEntered, demo, pricePath, priceRequest, 401)
	call(first, demo, pricePath, priceRequest, 403)
	call(first, admin, pricePath, priceRequest, 404)
	call(first, payment, pricePath, priceRequest, 404)
	call(first, demo, path, nil, 404)
	call(first, admin, path, nil, 403)
	if len(call(first, demo, invoices, nil, 200)["methods"].([]any)) != 0 {
		t.Fatal("demo started live")
	}
	policy := call(operatorSession, admin, path, nil, 200)
	option := policy["projects"].([]any)[0].(map[string]any)["options"].([]any)[0].(map[string]any)
	if option["callback"] != payment+"/api/portal/demo-local/"+project || option["method"] != "usdt.bep20" || option["address"] != address {
		t.Fatal("wrong pin")
	}
	option["min_usd"] = "1.00"
	option["max_usd"] = "10.00"
	save := gin.H{"revision": 0, "project": project, "enabled": true, "methods": []any{option}}
	option["address"] = "unapproved"
	call(operatorSession, admin, path, save, 400)
	option["address"] = address
	call(operatorSession, admin, path, save, 200)
	call(operatorSession, admin, path, save, 409)
	initial := call(first, demo, invoices, nil, 200)
	if len(initial["invoices"].([]any)) != 0 || initial["usdt_rate"] != "0.98" {
		t.Fatal("guest cannot value the first invoice before a list refresh")
	}
	displayRate.Observed = time.Now().Add(-6 * time.Minute)
	if call(first, demo, invoices, nil, 200)["usdt_rate"] != "" {
		t.Fatal("guest received a stale estimate")
	}
	displayRate.Observed = time.Now()
	evidence := initial["example_receivers"]
	if !reflect.DeepEqual(evidence, []any{map[string]any{"method": "usdt.bep20", "address": address}}) {
		t.Fatal("unexpected guest example address projection")
	}
	quoteError := func(who *client, input any, status int, want string) {
		t.Helper()
		if got := call(who, demo, pricePath, input, status); !reflect.DeepEqual(got, map[string]any{"error": want}) {
			t.Fatalf("unexpected guest price error: %v", got)
		}
	}
	wrongQuote := *first
	wrongQuote.csrf = second.csrf
	quoteError(&wrongQuote, priceRequest, 403, "forbidden")
	for _, input := range []any{
		gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": 8},
		gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": nil},
		gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": "8", "for_link": true},
		gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": "8", "project": project},
		gin.H{"method": "usdt.bep20", "currency": "EUR"},
		json.RawMessage(`{"method":"usdt.bep20","currency":"EUR","amount":"8","amount":"9"}`),
		gin.H{"method": "usdt.bep20", "currency": "eur", "amount": "8.00"},
		gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": "8.001"},
	} {
		quoteError(first, input, 400, "invalid_request")
	}
	quoteError(first, gin.H{"method": "ethereum.eth", "currency": "EUR", "amount": "8.00"}, 403, "not_allowed")
	quoteError(first, gin.H{"method": "usdt.bep20", "currency": "KWD", "amount": "8.00"}, 409, "price_unavailable")
	quoteError(first, gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": "12.81"}, 409, "price_out_of_range")
	quoteError(first, gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": "1.27"}, 409, "price_out_of_range")
	staleMarket = true
	quoteError(first, priceRequest, 409, "price_unavailable")
	staleMarket = false
	wantQuote := map[string]any{"method": "usdt.bep20", "currency": "EUR", "amount": "8.00", "usd": "6.25", "rate": "1.60"}
	for original, usd := range map[string]string{"1.28": "1.00", "12.80": "10.00"} {
		if got := call(first, demo, pricePath, gin.H{"method": "usdt.bep20", "currency": "EUR", "amount": original}, 200); got["usd"] != usd {
			t.Fatalf("wrong inclusive USD policy limit: %v", got)
		}
	}
	if got := call(first, demo, pricePath, priceRequest, 200); !reflect.DeepEqual(got, wantQuote) {
		t.Fatalf("wrong public estimate: %v", got)
	}
	duringPrice = func() {
		exec(`UPDATE huetix_coss.demo_policy SET enabled=false WHERE singleton`)
	}
	quoteError(first, priceRequest, 403, "not_allowed")
	duringPrice = nil
	exec(`UPDATE huetix_coss.demo_policy SET enabled=true WHERE singleton`)
	ownerPrice := "/api/admin/workspace/projects/" + project + "/invoice-price"
	if got := call(operatorSession, admin, ownerPrice, priceRequest, 200); got["usd"] != wantQuote["usd"] || got["market"] == nil || got["pair_market"] == nil {
		t.Fatalf("owner estimate contract changed: %v", got)
	}
	now := time.Now().UTC()
	call(operatorSession, admin, "/api/admin/workspace/projects/"+project+"/rate-rules", gin.H{
		"revision": 0, "global_revision": 0, "keys": []string{"usdt.bep20/JPY"},
		"rule": gin.H{"mode": "manual", "value": "150", "start": now.Add(-time.Minute), "end": now.Add(time.Hour)},
	}, 200)
	jp := gin.H{"method": "usdt.bep20", "currency": "JPY", "amount": "750"}
	if got := call(first, demo, pricePath, jp, 200); got["usd"] != "6.25" || got["rate"] != "150" || got["amount"] != "750" || len(got) != 5 {
		t.Fatalf("guest estimate did not use the active project's quote rule: %v", got)
	}
	quoteError(first, gin.H{"method": "usdt.bep20", "currency": "JPY", "amount": "750.00"}, 400, "invalid_request")
	// A quote only reads the current policy and the saved pricing rules.
	// Quote requests cannot consume issuance quota or create an order.
	var quoteOrders, quoteGrants int
	if err = migrate.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.orders),
		(SELECT count(*) FROM huetix_coss.demo_orders)`).Scan(&quoteOrders, &quoteGrants); err != nil || quoteOrders != 0 || quoteGrants != 0 {
		t.Fatalf("price read created an order or grant: %d %d %v", quoteOrders, quoteGrants, err)
	}
	draft := gin.H{"method": "usdt.bep20", "amount_usd": "5.00", "idempotency_key": "11111111-2222-4333-8444-555555555555"}
	firstRef := call(first, demo, invoices, nil, 200)["recipient_ref"]
	secondRef := call(second, demo, invoices, nil, 200)["recipient_ref"]
	if firstRef == nil || firstRef == "" || firstRef == project || firstRef == secondRef {
		t.Fatal("recipient reference must be private to each guest")
	}
	call(first, demo, invoices, draft, 409)
	draft["recipient_ref"] = secondRef
	call(first, demo, invoices, draft, 409)
	draft["recipient_ref"] = firstRef
	for _, field := range []string{"address", "callback", "project", "hook_url", "memo", "message", "name", "description", "redirect_url", "customer_email", "order_id"} {
		draft[field] = "guest"
		call(first, demo, invoices, draft, 400)
		delete(draft, field)
	}
	draft["amount_usd"] = "10.01"
	call(first, demo, invoices, draft, 403)
	draft["amount_usd"] = "5"
	ready = false
	wrong := *first
	wrong.csrf = second.csrf
	call(&wrong, demo, invoices, draft, 403)
	call(&wrong, demo, invoices, nil, 403)
	if got := call(first, demo, invoices, draft, 503); !reflect.DeepEqual(got, map[string]any{"error": "payment_not_ready"}) {
		t.Fatalf("unexpected guest method readiness response: %v", got)
	}
	// Cancel at the typed issuer failure so the subsequent replay read cannot
	// confirm whether the guest has an invoice.
	cancelled, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	requestContext, duringReadiness = cancelled, cancelRead
	if got := call(first, demo, invoices, draft, 503); !reflect.DeepEqual(got, map[string]any{"error": "temporarily_unavailable"}) {
		t.Fatalf("uncertain guest replay disclosed a readiness reason: %v", got)
	}
	requestContext, duringReadiness = ctx, nil
	if got := call(first, demo, invoices, nil, 200)["invoices"].([]any); len(got) != 0 {
		t.Fatalf("failed issuance left a guest invoice: %v", got)
	}
	ready = true
	order := call(first, demo, invoices, draft, 201)
	if order["recipient_ref"] != firstRef || order["address"] != address || order["amount_usd"] != "5.00" || order["status"] != "pending" || order["tx_hash"] != nil || order["included_at"] != nil || order["last_eligible_height"] != nil || order["checkout_url"] != payment+"/pay/checkout/"+order["id"].(string) {
		t.Fatal("incorrect order")
	}
	call(first, payment, "/pay/checkout/"+order["id"].(string), nil, 200)
	call(first, payment, "/api/portal/checkout/"+order["id"].(string)+"/contact", gin.H{"body": "blocked"}, 404)
	call(first, payment, "/api/merchant/v1/order", gin.H{}, 404)
	guests = restart()
	ready = false
	if again := call(first, demo, invoices, draft, 200); again["id"] != order["id"] {
		t.Fatal("replay changed order")
	}
	ready = true
	delete(draft, "recipient_ref")
	if again := call(first, demo, invoices, draft, 200); again["id"] != order["id"] {
		t.Fatal("legacy replay changed invoice")
	}
	draft["recipient_ref"] = secondRef
	call(first, demo, invoices, draft, 409)
	draft["recipient_ref"] = firstRef
	draft["amount_usd"] = "6"
	call(first, demo, invoices, draft, 409)
	if len(call(second, demo, invoices, nil, 200)["invoices"].([]any)) != 0 {
		t.Fatal("cross-session read")
	}
	draft["recipient_ref"] = secondRef
	if other := call(second, demo, invoices, draft, 201); other["id"] == order["id"] {
		t.Fatal("key crossed session")
	}
	draft["recipient_ref"] = firstRef
	draft["idempotency_key"] = "11111111-2222-4333-8444-666666666666"
	call(first, demo, invoices, draft, 429)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,2,'https://shop.example.org/changed','synthetic-new-signing-key')`, project)
	exec(`UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1`, project)
	call(enter(), demo, invoices, draft, 403)
	call(operatorSession, admin, path, gin.H{"revision": 1, "enabled": false}, 200)
	if len(call(first, demo, invoices, nil, 200)["invoices"].([]any)) != 1 {
		t.Fatal("lost history on pause")
	}
	// Late settlement after the owner changes the destination and stops issuance.
	txHash := "0x" + strings.Repeat("b", 64)
	exec(`INSERT INTO huetix_m0.inbox
 (chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
 SELECT chain_id,$2,0,token_contract,'[]','0x',recipient,recipient,payable_raw,$2,start_height+1,
 extract(epoch FROM created_at)::bigint+1,0,0 FROM huetix_m0.orders WHERE trade_id=$1`, order["id"], txHash)
	settler, err := settlement.NewWorker(runtime, freezeCallback)
	if err != nil {
		t.Fatal(err)
	}
	booked, err := settler.Process(ctx, settlement.Key{ChainID: orderstore.ChainID, TxHash: txHash})
	if err != nil || booked.Disposition != settlement.Booked || booked.ProjectID != project {
		t.Fatal("settlement", booked.Disposition, err)
	}
	worker := delivery.Worker{Queue: delivery.PGQueue{DB: runtime}, Sender: forbidDemoSend{t}}
	for _, want := range []bool{true, false} {
		worked, err := worker.Step(ctx)
		if err != nil || worked != want {
			t.Fatal("consume", worked, err)
		}
	}
	wallet := call(first, demo, invoices, nil, 200)
	receipt := wallet["invoices"].([]any)[0].(map[string]any)
	if wallet["recipient_ref"] != firstRef || receipt["recipient_ref"] != firstRef || wallet["checkout_origin"] != payment || receipt["status"] != "paid" || receipt["tx_hash"] != txHash || receipt["included_at"] == nil || receipt["checkout_url"] != order["checkout_url"] || receipt["project_id"] != nil {
		t.Fatal("missing guest receipt or wrong receipt scope")
	}
	index := call(operatorSession, admin, "/api/admin/workspace/order-index", gin.H{"project": project, "state": "paid"}, 200)
	row := index["orders"].([]any)[0].(map[string]any)
	if row["merchant_hook"] != false || row["delivery"] != "acknowledged" || row["attempts"] != float64(0) || row["acknowledged"] != nil {
		t.Fatal("local receipt reported as merchant webhook")
	}
	if call(operatorSession, admin, "/api/admin/workspace/order-index", gin.H{"project": project, "delivery": "acknowledged"}, 200)["total"] != float64(0) {
		t.Fatal("local order in external webhook filter")
	}
	facts := call(operatorSession, admin, "/api/admin/workspace/projects/"+project+"/order-facts", gin.H{"trade": order["id"], "day": row["at"].(string)[:10]}, 200)
	if facts["delivery"] != row["delivery"] || facts["merchant_hook"] != false || facts["acknowledged"] != nil || facts["historical_destination"] != nil || facts["state"] != "paid" {
		t.Fatal("local order detail mismatch")
	}
	var orders, grants, reserved int
	if err = migrate.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.orders),(SELECT count(*) FROM huetix_coss.demo_orders),(SELECT count(*) FROM huetix_m0.amount_reservations)`).Scan(&orders, &grants, &reserved); err != nil || orders != 2 || grants != 2 || reserved != 2 {
		t.Fatal("incorrect ledger or grant count", orders, grants, reserved, err)
	}

	// Verify the ordinary Workspace routes on the same disposable installation.
	ordinary = true
	auth, err = owner.New(runtime, owner.Config{Origin: admin, CheckoutOrigin: payment, Username: operator, PasswordHash: string(hash), EnablePayments: true, Sources: &owner.NetworkSources{Key: key, OfferMethods: func(ctx context.Context, methods []string) ([]string, error) {
		return api.AvailablePayLinkMethods(ctx, methods)
	}}})
	if err != nil {
		t.Fatal(err)
	}
	api, err = orderhttp.New(orderhttp.Config{Store: store, BuyerUIAssets: assets, ManagedLinkIssuance: true, CheckoutOrigin: payment, OwnerOrigin: admin, MerchantProject: auth.MerchantProject, AuthorizeMerchantCreate: auth.AuthorizeMerchantCreate, OwnerProject: auth.AuthorizeOwner, AuthorizeOwnerCreate: auth.AuthorizeOwnerCreate})
	if err != nil {
		t.Fatal(err)
	}
	ownerRouter = gin.New()
	auth.Mount(ownerRouter)
	api.MountPayLinks(ownerRouter)
	operatorSession = &client{}
	operatorSession.csrf = call(operatorSession, admin, "/api/auth/login", gin.H{"username": operator, "password": credential}, 200)["csrf_token"].(string)
	ordinaryProject := call(operatorSession, admin, "/api/admin/projects", gin.H{"name": "Wallet only"}, 201)["project_id"].(string)
	// Projects created under an older Workspace build had no confirmation configured.
	const emptyProject = "prj_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,$2,'Old empty project')`, emptyProject, operator)
	emptyPath := "/api/admin/projects/" + emptyProject + "/callback"
	if got := call(operatorSession, admin, emptyPath, gin.H{"local_confirmation": true}, 200); got["destination"] != payment+"/api/portal/demo-local/"+emptyProject {
		t.Fatal("existing empty project could not enable local confirmation")
	}
	call(operatorSession, admin, emptyPath, gin.H{"local_confirmation": true}, 409)
	ordinaryPath := "/api/admin/projects/" + ordinaryProject
	destination := payment + "/api/portal/demo-local/" + ordinaryProject
	if got := call(operatorSession, admin, ordinaryPath+"/callback", nil, 200); got["destination"] != destination || got["version"] != float64(1) {
		t.Fatal("ordinary project has no local confirmation")
	}
	// Wallet enrollment and scanner starting position are synthetic.
	otherAddress := "0x" + strings.Repeat("3", 40)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, otherAddress, ordinaryProject)
	exec(`UPDATE huetix_m0.projects SET current_address=$2 WHERE id=$1`, ordinaryProject, otherAddress)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,101,$2,true)`, otherAddress, "0x"+strings.Repeat("a", 64))
	links := "/api/admin/workspace/projects/" + ordinaryProject + "/links"
	if got := call(operatorSession, admin, links, nil, 200); got["local_confirmation"] != true {
		t.Fatal("payment link did not offer local confirmation")
	}
	href := call(operatorSession, admin, links, gin.H{"request_id": strings.Repeat("9", 32), "methods": "usdt.bep20", "amount": "7.00", "format": "huetix-paylink-v2", "hook": "local"}, 200)["checkout_url"].(string)
	const history = "/api/admin/workspace/unselected-links"
	const standalone = "/api/admin/workspace/standalone"
	linkRequestID := strings.Repeat("9", 32)
	historyQuery := gin.H{"project": ordinaryProject}
	confirmRequest := gin.H{"project": ordinaryProject, "request_id": linkRequestID}
	assertHistory := func(who *client, canConfirm bool) {
		t.Helper()
		rows := call(who, admin, history, historyQuery, 200)["items"].([]any)
		if len(rows) != 1 {
			t.Fatal("saved link missing from history")
		}
		row := rows[0].(map[string]any)
		if row["request_id"] != linkRequestID || row["can_confirm"] != canConfirm {
			t.Fatalf("unexpected history action for invoice-only=%t", !canConfirm)
		}
	}
	assertHistory(operatorSession, true)
	if got := call(operatorSession, admin, history+"/confirm", confirmRequest, 200)["checkout_url"]; got != href {
		t.Fatal("ordinary confirmation lost its checkout link")
	}
	stockRouter, stockAPI, stockProfile, stockGuests := ownerRouter, api, profile, guests
	for _, option := range []HTTPConfig{
		{DemoOrigin: demo, OwnerOrigin: admin, CheckoutOrigin: payment},
		{PreviousDemo: true, OwnerOrigin: admin, CheckoutOrigin: payment},
	} {
		profile = option
		ordinary = false
		restrictedOwner, err := owner.New(runtime, owner.Config{Origin: admin, CheckoutOrigin: payment, DemoOrigin: option.DemoOrigin,
			InvoiceOnlyCheckout: profile.InvoiceOnlyCheckout(), Username: operator, PasswordHash: string(hash), EnablePayments: true, Sources: sources})
		if err != nil {
			t.Fatal(err)
		}
		api, err = orderhttp.New(orderhttp.Config{Store: store, BuyerUIAssets: assets, DemoCheckout: profile.InvoiceOnlyCheckout(),
			ManagedLinkIssuance: true, CheckoutOrigin: payment, OwnerOrigin: admin, MerchantProject: restrictedOwner.MerchantProject,
			AuthorizeMerchantCreate: restrictedOwner.AuthorizeMerchantCreate, OwnerProject: restrictedOwner.AuthorizeOwner, AuthorizeOwnerCreate: restrictedOwner.AuthorizeOwnerCreate})
		if err != nil {
			t.Fatal(err)
		}
		ownerRouter = gin.New()
		restrictedOwner.Mount(ownerRouter)
		api.Mount(ownerRouter)
		api.MountPayLinks(ownerRouter)
		guests = nil
		if option.DemoOrigin != "" {
			guests = stockGuests
		}
		restricted := &client{}
		restricted.csrf = call(restricted, admin, "/api/auth/login", gin.H{"username": operator, "password": credential}, 200)["csrf_token"].(string)
		assertHistory(restricted, false)
		for _, command := range []struct {
			path string
			body gin.H
			code string
		}{
			{history + "/confirm", confirmRequest, "owner_unavailable"},
			{standalone, gin.H{"request_id": strings.Repeat("7", 32), "amount": "7.00", "merchant": "Standalone", "reference": "fixture", "minutes": 20,
				"addresses": gin.H{"usdt.bep20": "0x" + strings.Repeat("6", 40)}}, "owner_unavailable"},
			{links, gin.H{"request_id": strings.Repeat("7", 32), "methods": "usdt.bep20", "amount": "7.00", "format": "huetix-paylink-v2", "hook": "local"}, "payment_not_available"},
		} {
			result := call(restricted, admin, command.path, command.body, 503)
			if failure, ok := result["error"].(map[string]any); !ok || failure["code"] != command.code || result["data"] != nil {
				t.Fatalf("unexpected failure contract for %s", command.path)
			}
		}
		call(restricted, admin, standalone, nil, 200)
		call(restricted, admin, links, nil, 200)
		call(&client{}, payment, strings.TrimPrefix(href, payment), nil, 404)
		reference := "current-demo-fixture"
		if option.PreviousDemo {
			reference = "previous-demo-fixture"
		}
		issued := call(restricted, admin, ordinaryPath+"/payments", gin.H{"external_order_id": reference, "amount": "8.00"}, 201)
		if !strings.HasPrefix(issued["checkout_url"].(string), payment+"/pay/checkout/") {
			t.Fatal("direct invoice lost its checkout URL")
		}
		t.Logf("%s: history read-only, all link writes refused, direct invoice issued", reference)
	}
	var blockedLinks int
	if err := migrate.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.paylinks WHERE request_id=$1`, strings.Repeat("7", 32)).Scan(&blockedLinks); err != nil || blockedLinks != 0 {
		t.Fatal("denied profile wrote a payment link", blockedLinks, err)
	}
	ownerRouter, api, profile, guests = stockRouter, stockAPI, stockProfile, stockGuests
	ordinary = true
	link := strings.TrimPrefix(href, payment+"/pay/link/")
	// Connecting a webhook later does not retarget this already created link.
	call(operatorSession, admin, ordinaryPath+"/callback", gin.H{"destination": "https://shop.example.org/new-hook", "signing_key": "new-fixture-signing-key-123"}, 200)
	if got := call(operatorSession, admin, links, nil, 200); got["local_confirmation"] != false {
		t.Fatal("external webhook still labelled local")
	}
	localRequest := gin.H{"request_id": strings.Repeat("9", 32), "methods": "usdt.bep20", "amount": "7.00", "format": "huetix-paylink-v2", "hook": "local"}
	if call(operatorSession, admin, links, localRequest, 200)["checkout_url"] != href {
		t.Fatal("retry changed saved local receipt")
	}
	localRequest["request_id"] = strings.Repeat("8", 32)
	call(operatorSession, admin, links, localRequest, 409)
	buyer := &client{}
	checkout := call(buyer, payment, "/api/portal/paylinks/"+link, gin.H{"method": "usdt.bep20"}, 200)["checkout_path"].(string)
	trade := strings.TrimPrefix(checkout, "/pay/checkout/")
	txHash = "0x" + strings.Repeat("c", 64)
	exec(`INSERT INTO huetix_m0.inbox
 (chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
 SELECT chain_id,$2,0,token_contract,'[]','0x',recipient,recipient,payable_raw,$2,start_height+1,
 extract(epoch FROM created_at)::bigint+1,0,0 FROM huetix_m0.orders WHERE trade_id=$1`, trade, txHash)
	booked, err = settler.Process(ctx, settlement.Key{ChainID: orderstore.ChainID, TxHash: txHash})
	if err != nil || booked.Disposition != settlement.Booked || booked.ProjectID != ordinaryProject {
		t.Fatal("ordinary settlement", booked.Disposition, err)
	}
	worked, err := worker.Step(ctx)
	if err != nil || !worked {
		t.Fatal("ordinary local completion", worked, err)
	}
	details := call(operatorSession, admin, "/api/admin/workspace/order-index", gin.H{"project": ordinaryProject, "state": "paid"}, 200)["orders"].([]any)
	if len(details) != 1 || details[0].(map[string]any)["merchant_hook"] != false {
		t.Fatal("saved local payment link displayed as external webhook")
	}

	ordinary = false
	checkDemoTypedReceipts(t, ctx, migrate, order["id"].(string), operator, payment,
		func() map[string]any { return call(first, demo, invoices, nil, 200) },
		func() map[string]any { return call(second, demo, invoices, nil, 200) },
	)
	call(first, demo, "/api/demo/logout", gin.H{}, 200)
	call(first, demo, invoices, nil, 401)
}
