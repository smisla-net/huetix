package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"golang.org/x/crypto/bcrypt"
)

// Uses a fresh database owned by huetix_migrate and a separate application
// login, both on a disposable PostgreSQL in a loopback-only container.
func TestWorkspaceSDKV2MountedPostgres(t *testing.T) {
	dsn := os.Getenv("HUETIX_SDK_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated Workspace SDK PostgreSQL fixture unavailable")
	}
	nets, err := net.Interfaces()
	u, uriErr := url.Parse(dsn)
	if err != nil || len(nets) != 1 || nets[0].Flags&net.FlagLoopback == 0 ||
		uriErr != nil || u.Host != "127.0.0.1" || u.Path != "/huetix_coss_sdk_fixture" ||
		u.User == nil || u.User.Username() != "huetix_migrate" || u.Query().Get("sslmode") != "disable" {
		t.Fatal("requires the local isolated fixture")
	}
	ctx := t.Context()
	open := func(name string) *sql.DB {
		t.Helper()
		config := *u
		config.User = url.User(name)
		db, err := sql.Open("pgx", config.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(0)
		return db
	}
	migrate, runtime := open("huetix_migrate"), open("huetix_runtime")
	steps := append(EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true),
		USDCPreviewDebtMigration(), FixedFiatOffMigration(), FixedFiatReadDrainMigration(),
		FixedFiatManualIssueMigration(), FixedFiatManualCommonMigration())
	conn, err := migrate.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := database.FreshInstalledTail{Steps: steps[:21], Checks: FixedFiatOffAppendChecks()}
	last := database.FreshInstalledTail{Steps: steps, Checks: FixedFiatManualCommonAppendChecks()}
	err = database.MigrateFreshWithUTXO(ctx, conn, "huetix_runtime", steps[:16], first, last, func(ctx context.Context, conn *sql.Conn) error {
		if err := utxo.InstallAutomatic(ctx, conn); err != nil {
			return err
		}
		if err := bscsettings.Install(ctx, conn); err != nil {
			return err
		}
		if err := networksettings.Install(ctx, conn); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, owner.WorkspaceSchema+owner.FactorSchema+owner.WorkspaceManualFiatSchema)
		return err
	})
	conn.Close()
	if err != nil {
		t.Fatal("fresh setup", err)
	}
	if err := owner.VerifyWorkspaceManualFiat(ctx, runtime); err != nil {
		t.Fatal(err)
	}
	pin := FixedFiatRuntimePin{Profile: FixedFiatRuntimeManualCommon, RequireUTXOHook: true}
	if _, err := hex.Decode(pin.CatalogSHA256[:], []byte(FixedFiatManualCommonCatalogSHA256)); err != nil {
		t.Fatal(err)
	}
	admission, err := AdmitFixedFiatRuntimeHTTP(ctx, runtime, steps, pin)
	if err != nil || !admission.State().WriterCapability {
		t.Fatal("installed runtime writer not qualified", err)
	}
	const (
		project        = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		foreign        = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		key            = "key_11111111111111111111111111111111"
		foreignKey     = "key_22222222222222222222222222222222"
		operator       = "workspace-sdk-owner"
		pass           = "fixture-workspace-sdk-login"
		ownerOrigin    = "https://admin.example.org"
		checkoutOrigin = "https://pay.example.org"
	)
	addr := "0x" + strings.Repeat("1", 40)
	token := "hxp1_" + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	foreignToken := "hxp1_" + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	h1, h2 := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(foreignToken))
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := migrate.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,$3,'Test shop'),($2,'different-owner','Test foreign')`, project, foreign, operator)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, addr, project)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,1,'https://sink.example.org/paid','synthetic-workspace-sdk-owner-signing-key')`, project)
	exec(`UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, project, addr)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,101,$2,true)`, addr, "0x"+strings.Repeat("a", 64))
	exec(`INSERT INTO huetix_m0.merchant_credentials(id,project_id,label,can_create,can_read,token_hash)
 VALUES($1,$2,'fixture key',true,true,$3),($4,$5,'other key',true,true,$6)`, key, project, h1[:], foreignKey, foreign, h2[:])
	pw, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	var backupProbes int
	const backupKey = "isolated-backup-provider"
	auth, err := owner.New(runtime, owner.Config{Origin: ownerOrigin, CheckoutOrigin: checkoutOrigin, Username: operator, PasswordHash: string(pw),
		EnablePayments: true, Sources: &owner.NetworkSources{Key: make([]byte, 32), CheckReserve: func(_ context.Context, n, v string) error {
			if n != "ton" || v != backupKey {
				t.Fatal("wrong decrypted backup")
			}
			backupProbes++
			return nil
		}}})
	if err != nil {
		t.Fatal(err)
	}
	store := &orderstore.Store{DB: runtime, CheckoutOrigin: checkoutOrigin, Ready: func(context.Context, string) (bool, error) { return true, nil }}
	api, err := orderhttp.New(orderhttp.Config{Store: store, FixedFiatRead: store, CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin,
		MerchantProject: auth.MerchantProject, MerchantReadProject: auth.MerchantReadProject, AuthorizeMerchantCreate: auth.AuthorizeMerchantCreate,
		OwnerProject: auth.AuthorizeOwner, AuthorizeOwnerCreate: auth.AuthorizeOwnerCreate})
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := orderstore.NewManualFiatIssuerV2(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	route := gin.New()
	route.Use(auth.CheckoutAlias)
	auth.Mount(route)
	api.Mount(route)
	auth.SetWorkspaceMerchantProbe(route)
	if err := api.MountCommonManualFiatMerchantCreate(route, issuer); err != nil {
		t.Fatal(err)
	}
	if err := api.MountCommonManualFiatOwnerHistory(route, admission.checkCommonReadSnapshot); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	var csrf string
	call := func(origin, path, method string, body any, status int, wantToken string) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if method == http.MethodPost {
			raw, _ = json.Marshal(body)
		}
		request := httptest.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(raw))
		request.TLS = &tls.ConnectionState{}
		if method == http.MethodPost {
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Origin", origin)
		}
		if origin == ownerOrigin && cookie != nil {
			request.AddCookie(cookie)
			request.Header.Set("X-Huetix-CSRF", csrf)
		}
		if wantToken != "" {
			request.Header.Set("Authorization", "Bearer "+wantToken)
		}
		w := httptest.NewRecorder()
		route.ServeHTTP(w, request)
		if w.Code != status {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	data := func(w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var envelope struct{ Data map[string]any }
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	login := call(ownerOrigin, "/api/auth/login", http.MethodPost, gin.H{"username": operator, "password": pass}, 200, "")
	cookie = login.Result().Cookies()[0]
	csrf = data(login)["csrf_token"].(string)
	base := "/api/admin/workspace/projects/" + project
	// The staff editor must not reconfigure notifications or change the primary chat.
	staffPath := "/api/admin/workspace/staff"
	staffUser := gin.H{"name": "Support Desk", "role": "support", "project": project}
	accessKey := data(call(ownerOrigin, staffPath, http.MethodPost, staffUser, 200, ""))["key"].(string)
	var accessID string
	if err := runtime.QueryRowContext(ctx, "SELECT id FROM huetix_coss.staff_access WHERE project_id=$1 AND label='Support Desk'", project).Scan(&accessID); err != nil {
		t.Fatal(err)
	}
	ownerCookie := cookie
	asStaff := func(path string, body gin.H, status int) *httptest.ResponseRecorder {
		t.Helper()
		cookie = nil
		defer func() { cookie = ownerCookie }()
		return call(ownerOrigin, "/api/portal/staff/"+path, http.MethodPost, body, status, "")
	}
	inspect := gin.H{"key": accessKey, "revision": 1}
	asStaff("integration", inspect, 403)
	if data(asStaff("orders", gin.H{"key": accessKey}, 200))["integration_revision"] != float64(0) {
		t.Fatal("inherited access")
	}
	setAccess := func(pid string, on bool, rev, status int) {
		t.Helper()
		call(ownerOrigin, staffPath, http.MethodPost, gin.H{"project": pid, "access": accessID, "access_revision": rev, "integration_read": on}, status, "")
	}
	setAccess(foreign, true, 0, 404)
	setAccess(project, true, 0, 200)
	if data(asStaff("orders", gin.H{"key": accessKey}, 200))["integration_revision"] != float64(1) {
		t.Fatal("grant not visible")
	}
	view := data(asStaff("integration", inspect, 200))
	keys := view["keys"].([]any)
	if len(view) != 4 || view["webhook"] != true || len(keys) != 1 || len(keys[0].(map[string]any)) != 3 {
		t.Fatal("unexpected integration fields")
	}
	for _, field := range []string{"active", "read", "create"} {
		if keys[0].(map[string]any)[field] != true {
			t.Fatal("unexpected scope")
		}
	}
	for _, field := range []string{"project", "token", "destination", "revoke", "action"} {
		asStaff("integration", gin.H{"key": accessKey, "revision": 1, field: foreign}, 400)
	}
	cookie = nil
	call(ownerOrigin, base+"/sdk-check", http.MethodPost, gin.H{"key": accessKey}, 403, "")
	cookie = ownerCookie
	setAccess(project, false, 1, 200)
	asStaff("integration", inspect, 403)
	setAccess(project, true, 1, 409)
	setAccess(project, true, 2, 200)
	asStaff("integration", inspect, 403)
	inspect["revision"] = 3
	asStaff("integration", inspect, 200)
	call(ownerOrigin, staffPath, http.MethodPost, gin.H{"revoke": accessID}, 200, "")
	asStaff("integration", inspect, 403)
	replacement := data(call(ownerOrigin, staffPath, http.MethodPost, staffUser, 200, ""))["key"].(string)
	asStaff("integration", gin.H{"key": replacement, "revision": 3}, 403)
	if data(asStaff("orders", gin.H{"key": replacement}, 200))["integration_revision"] != float64(0) {
		t.Fatal("permission inherited by reused label")
	}
	call(ownerOrigin, staffPath, http.MethodGet, nil, 200, "")
	access := base + "/command-access"
	call(ownerOrigin, access, http.MethodGet, nil, 409, "")
	exec(`INSERT INTO huetix_coss.preferences(scope,section,revision,settings,sealed)
 VALUES($1,'telegram',1,'{"revision":1,"chat":"111","enabled":true,"commands":true,"paid":false,"created":false}',decode('deadbeef','hex'))`, project)
	grant := gin.H{"channel": 1, "revision": 0, "member": gin.H{"id": "222", "stats": true}}
	call(ownerOrigin, "/api/admin/workspace/projects/"+foreign+"/command-access", http.MethodPost, grant, 404, "")
	call(ownerOrigin, access, http.MethodPost, gin.H{"channel": 1, "revision": 0, "member": gin.H{"id": "111", "stats": true}}, 400, "")
	call(ownerOrigin, access, http.MethodPost, gin.H{"channel": 1, "revision": 0, "member": gin.H{"id": "222", "links": true}}, 400, "")
	call(ownerOrigin, access, http.MethodPost, grant, 200, "")
	call(ownerOrigin, access, http.MethodPost, grant, 409, "")
	staff := data(call(ownerOrigin, access, http.MethodGet, nil, 200, ""))
	if staff["revision"] != float64(1) || staff["members"].([]any)[0].(map[string]any)["stats"] != true {
		t.Fatal("missing staff rights")
	}
	call(ownerOrigin, access, http.MethodPost, gin.H{"channel": 1, "revision": 1, "revoke": true, "member": gin.H{"id": "222"}}, 200, "")
	call(ownerOrigin, access, http.MethodPost, grant, 409, "")
	if data(call(ownerOrigin, access, http.MethodGet, nil, 200, ""))["members"].([]any)[0].(map[string]any)["stats"] != false {
		t.Fatal("stale grant survived revocation")
	}
	exec(`UPDATE huetix_coss.preferences SET revision=2,settings=jsonb_set(settings,'{revision}','2') WHERE scope=$1 AND section='telegram'`, project)
	if len(data(call(ownerOrigin, access, http.MethodGet, nil, 200, ""))["members"].([]any)) != 0 {
		t.Fatal("bot replacement inherited access")
	}
	external := base + "/sdk-manual/JPY"
	probe := gin.H{"id": key, "token": token, "version": "v2"}
	call(ownerOrigin, base+"/sdk-check", http.MethodPost, probe, 200, "")
	call(ownerOrigin, base+"/sdk-check", http.MethodPost, gin.H{"id": foreignKey, "token": foreignToken, "version": "v2"}, 404, "")
	call(ownerOrigin, external, http.MethodPost, gin.H{"fiat": "JPY", "rate": "150", "hours": 1, "confirm": false, "signing_version": 1}, 400, "")
	current := data(call(ownerOrigin, external, http.MethodGet, nil, 200, ""))
	if current["current_signing_version"] != float64(1) {
		t.Fatal("initial signing capability unavailable")
	}
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
 VALUES($1,2,'https://sink.example.org/v3','synthetic-workspace-sdk-second-signing-key')`, project)
	exec(`UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1`, project)
	publish := gin.H{"fiat": "JPY", "rate": "150", "hours": 1, "confirm": true, "signing_version": 1}
	call(ownerOrigin, external, http.MethodPost, publish, 409, "")
	publish["signing_version"] = 2
	policy := data(call(ownerOrigin, external, http.MethodPost, publish, 200, ""))
	if policy["active"] != true || policy["rate"] != "150" || policy["signing_version"] != float64(2) {
		t.Fatalf("missing active policy: %#v", policy)
	}
	probe["external_order_id"] = "sdk-jpy-demo"
	probe["amount"] = "1500"
	probe["fiat"] = "JPY"
	probe["confirm"] = true
	issued := data(call(ownerOrigin, base+"/sdk-create", http.MethodPost, probe, 200, ""))
	if issued["created"] != true || issued["fiat"] != "JPY" || issued["money"] != "1500" || issued["callback_profile"] != "huetix-paid-v3" {
		t.Fatalf("manual order terms missing: %#v", issued)
	}
	call(ownerOrigin, external, http.MethodPost, gin.H{"fiat": "JPY", "rate": "", "hours": 0, "confirm": true}, 200, "")
	repeated := data(call(ownerOrigin, base+"/sdk-create", http.MethodPost, probe, 200, ""))
	if repeated["created"] != false || repeated["trade_id"] != issued["trade_id"] || repeated["rate"] != "150" {
		t.Fatal("replay changed the invoice")
	}
	read := data(call(ownerOrigin, base+"/sdk-read", http.MethodPost, gin.H{"version": "v2", "id": key, "token": token, "external_order_id": probe["external_order_id"]}, 200, ""))
	if read["trade_id"] != issued["trade_id"] || read["money"] != "1500" || read["callback_profile"] != "huetix-paid-v3" {
		t.Fatal("manual readback changed the invoice")
	}
	originals := "/api/admin/projects/" + project + "/original-currency-orders"
	typed := data(call(ownerOrigin, originals, http.MethodGet, nil, 200, ""))
	if orders, ok := typed["orders"].([]any); !ok || len(orders) != 1 {
		t.Fatal("typed order history missing")
	}
	order := data(call(ownerOrigin, originals+"/"+issued["trade_id"].(string), http.MethodGet, nil, 200, ""))
	if order["fiat"] != "JPY" || order["money"] != "1500" || order["status"] != "waiting" || order["delivery_state"] != "not_started" {
		t.Fatalf("typed history changed the saved terms: %#v", order)
	}
	const lookup = "/payments/v2?external_order_id=sdk-jpy-demo"
	call(ownerOrigin, "/api/admin/projects/"+foreign+lookup, http.MethodGet, nil, 404, "")
	checkoutResponse := call(ownerOrigin, "/api/admin/projects/"+project+lookup, http.MethodGet, nil, 200, "")
	savedCheckout := data(checkoutResponse)
	checkoutPath := "/pay/checkout/" + issued["trade_id"].(string)
	if checkoutResponse.Header().Get("Cache-Control") != "no-store" || len(savedCheckout) != 22 ||
		savedCheckout["payment_url"] != checkoutOrigin+checkoutPath || savedCheckout["recipient"] != addr ||
		savedCheckout["schema"] != "huetix-bsc-usdt-checkout-v3" || savedCheckout["callback_profile"] != "huetix-paid-v3" ||
		savedCheckout["chain_id"] != float64(56) || savedCheckout["asset"] != "USDT" || savedCheckout["asset_decimals"] != float64(18) ||
		savedCheckout["token_contract"] != "0x55d398326f99059ff775485246999027b3197955" || savedCheckout["rate"] != "150" || savedCheckout["rate_unit"] != "JPY/USDT" {
		t.Fatal("original-currency checkout identity changed after policy deactivation")
	}
	for _, key := range []string{"trade_id", "external_order_id", "trade_type", "status", "fiat", "money", "actual_amount", "actual_amount_raw"} {
		if savedCheckout[key] == nil || savedCheckout[key] != order[key] {
			t.Fatalf("checkout differs from history at %s", key)
		}
	}
	if savedCheckout["created_at_utc"] != order["created_at"] || savedCheckout["expired_at_utc"] != order["expires_at"] ||
		savedCheckout["minor"] != order["fiat_minor"] || savedCheckout["scale"] != order["fiat_scale"] {
		t.Fatal("checkout changed the saved payment window or fiat precision")
	}
	call(checkoutOrigin, checkoutPath, http.MethodGet, nil, 200, "")
	buyer := data(call(checkoutOrigin, "/api/v1/pay/info", http.MethodPost, gin.H{"trade_id": issued["trade_id"]}, 200, ""))
	if buyer["fiat_schema"] != savedCheckout["schema"] || buyer["token"] != addr || buyer["actual_amount_raw"] != savedCheckout["actual_amount_raw"] ||
		buyer["trade_id"] != savedCheckout["trade_id"] || buyer["fiat"] != savedCheckout["fiat"] || buyer["money"] != savedCheckout["money"] {
		t.Fatal("checkout page and owner disagree on the saved invoice")
	}
	// The two read-only indexes must agree with the legacy order decoder:
	// a typed invoice has no USD price and never appears as a zero-USD order.
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	logo := base64.StdEncoding.EncodeToString(photo.Bytes())
	exec(`INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
		VALUES ($1,'profile',1,jsonb_build_object('accent','green','logo',$2::text,'support',true)),
		       ($3,'profile',1,jsonb_build_object('accent','purple','logo',$2::text))`, project, logo, foreign)
	summaries := data(call(ownerOrigin, "/api/admin/workspace/project-index", http.MethodPost, gin.H{"projects": []string{project, foreign}}, 200, ""))
	items, ok := summaries["projects"].([]any)
	if !ok || len(items) != 1 || items[0].(map[string]any)["project"] != project {
		t.Fatal("project index scope")
	}
	brand, ok := items[0].(map[string]any)["brand"].(map[string]any)
	if !ok || len(brand) != 2 || brand["accent"] != "green" || brand["logo"] != logo {
		t.Fatal("project index branding differs or contains unrelated preferences")
	}
	exec(`UPDATE huetix_coss.preferences SET settings=jsonb_build_object('accent','invalid','logo',repeat('A',131076),'support',true)
		WHERE scope=$1 AND section='profile'`, project)
	summaries = data(call(ownerOrigin, "/api/admin/workspace/project-index", http.MethodPost, gin.H{"projects": []string{project}}, 200, ""))
	brand = summaries["projects"].([]any)[0].(map[string]any)["brand"].(map[string]any)
	if brand["accent"] != "" || brand["logo"] != "" {
		t.Fatal("project index exposed invalid or oversized branding")
	}
	index := "/api/admin/workspace/order-index"
	call(ownerOrigin, index, http.MethodPost, gin.H{"from": "2026-01-02", "to": "2026-01-01"}, 400, "")
	for _, filter := range []gin.H{{}, {"project": foreign}, {"methods": []string{"usdt.bep20"}, "query": issued["trade_id"], "oldest": true}} {
		items := data(call(ownerOrigin, index, http.MethodPost, filter, 200, ""))
		if items["total"] != float64(0) || len(items["orders"].([]any)) != 0 {
			t.Fatal("unexpected indexed order")
		}
	}
	trade := issued["trade_id"].(string)
	exec(`UPDATE huetix_coss.preferences SET settings='{"support":true}' WHERE scope=$1 AND section='profile'`, project)
	contact := "/api/portal/checkout/" + trade + "/contact"
	device := strings.Repeat("a", 64)
	call(checkoutOrigin, contact, http.MethodPost, gin.H{"action": "send", "device": device, "text": "Hello"}, 200, "")
	exec(`INSERT INTO huetix_coss.messages(conversation,buyer,body,photo) SELECT id,false,'Reply','' FROM huetix_coss.conversations WHERE trade=$1`, trade)
	count := func(id string, want int) {
		result := data(call(checkoutOrigin, contact, http.MethodPost, gin.H{"action": "count", "device": id}, 200, ""))
		if result["unread"] != float64(want) {
			t.Fatal("wrong unread count")
		}
	}
	count(device, 1)
	count(strings.Repeat("b", 64), 0)
	count(device, 1)
	call(checkoutOrigin, contact, http.MethodPost, gin.H{"action": "read", "device": device}, 200, "")
	count(device, 0)
	direct := *store
	direct.Quote = func(context.Context) (orderstore.Quote, error) {
		return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "workspace-fixture", ObservedAt: time.Now().UTC()}, nil
	}
	invoice, _, err := direct.Create(ctx, project, orderstore.Intent{ExternalOrderID: "Visual-123", PriceUSD: "10.01"})
	if err != nil {
		t.Fatal("issue ordinary", err)
	}
	page := data(call(ownerOrigin, index, http.MethodPost, gin.H{"include_counts": true, "query": "visual-", "state": "waiting", "methods": []string{"usdt.bep20"}}, 200, ""))
	counts := page["counts"].(map[string]any)
	if counts["total"] != page["total"] || counts["waiting"] != float64(1) || counts["paid"] != float64(0) || counts["cancelled"] != float64(0) || counts["expired"] != float64(0) {
		t.Fatal("unexpected filtered registry counts")
	}
	if page["total"] != float64(1) || page["orders"].([]any)[0].(map[string]any)["trade"] != invoice.TradeID {
		t.Fatal("order filter mismatch")
	}
	detail := data(call(ownerOrigin, base+"/order-facts", http.MethodPost, gin.H{"trade": invoice.TradeID, "day": invoice.CreatedAt.UTC().Format(time.DateOnly)}, 200, ""))
	if detail["currency"] != "USD" || detail["trade"] != invoice.TradeID || len(detail["totals"].([]any)) < 1 {
		t.Fatal("missing original price")
	}

	for _, network := range []string{"bsc", "ton", "tron", "ethereum"} {
		saved := data(call(ownerOrigin, base+"/recipient-history", http.MethodPost, gin.H{"network": network, "offset": 0}, 200, ""))
		if network == "bsc" {
			if saved["total"] != float64(1) || saved["items"].([]any)[0].(map[string]any)["address"] != addr || saved["items"].([]any)[0].(map[string]any)["active"] != true {
				t.Fatal("missing active address")
			}
		} else if saved["total"] != float64(0) {
			t.Fatal("unexpected recipient")
		}
	}
	foreignBase := "/api/admin/workspace/projects/" + foreign
	call(ownerOrigin, foreignBase+"/recipient-history", http.MethodPost, gin.H{"network": "bsc", "offset": 0}, 404, "")
	day := invoice.CreatedAt.UTC().Format(time.DateOnly)
	review := gin.H{"action": "note", "value": "private note", "revision": 0, "trade": invoice.TradeID, "day": day}
	call(ownerOrigin, foreignBase+"/order-review", http.MethodPost, review, 404, "")
	review["day"] = invoice.CreatedAt.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	call(ownerOrigin, base+"/order-review", http.MethodPost, review, 404, "")
	review["day"] = day
	call(ownerOrigin, base+"/order-review", http.MethodPost, review, 200, "")
	call(ownerOrigin, base+"/order-review", http.MethodPost, review, 409, "")
	review["revision"], review["action"], review["value"] = 1, "manual", "checked manually"
	call(ownerOrigin, base+"/order-review", http.MethodPost, review, 400, "")
	review["verified"] = true
	call(ownerOrigin, base+"/order-review", http.MethodPost, review, 200, "")
	review["revision"] = 2
	call(ownerOrigin, base+"/order-review", http.MethodPost, review, 409, "")
	marked := data(call(ownerOrigin, base+"/order-facts", http.MethodPost, gin.H{"trade": invoice.TradeID, "day": day}, 200, ""))
	if history := marked["review"].([]any); len(history) != 2 || history[0].(map[string]any)["value"] != "private note" || history[1].(map[string]any)["kind"] != "manual" || marked["state"] != "waiting" || marked["delivery"] != "not_started" || marked["credited"] != nil {
		t.Fatal("admin notes must not change payment or webhook state")
	}
	requestDemo := gin.H{"version": "v2", "id": key, "token": token, "external_order_id": probe["external_order_id"], "demo_trade_id": issued["trade_id"]}
	firstDemo := data(call(ownerOrigin, base+"/sdk-read", http.MethodPost, requestDemo, 200, ""))
	replayDemo := data(call(ownerOrigin, base+"/sdk-read", http.MethodPost, requestDemo, 200, ""))
	if fingerprint, ok := firstDemo["demo_fingerprint"].(string); !ok || len(fingerprint) != 64 || fingerprint != read["order_fingerprint"] || fingerprint != replayDemo["demo_fingerprint"] {
		t.Fatal("order replay did not preserve the exact digest")
	}
	ordinaryRead := gin.H{"version": "v1", "id": key, "token": token, "external_order_id": invoice.ExternalOrderID}
	original := data(call(ownerOrigin, base+"/sdk-read", http.MethodPost, ordinaryRead, 200, ""))
	ordinaryRead["demo_trade_id"] = invoice.TradeID
	checked := data(call(ownerOrigin, base+"/sdk-read", http.MethodPost, ordinaryRead, 200, ""))
	if sum, ok := original["order_fingerprint"].(string); !ok || len(sum) != 64 || checked["demo_fingerprint"] != sum || sum == read["order_fingerprint"] {
		t.Fatal("incorrect ordinary order fingerprint")
	}
	for i, checked := range []map[string]any{firstDemo, replayDemo, checked} {
		testEvent, ok := checked["test_event"].(map[string]any)
		if !ok || testEvent["signature_verified"] != true || testEvent["exact_replay"] != true || testEvent["simulated_fulfillments"] != float64(1) {
			t.Fatal("isolated SDK event evidence missing", i)
		}
		profile := "huetix-paid-v3"
		if i == 2 {
			profile = "v1"
		}
		if digest, ok := testEvent["fingerprint"].(string); !ok || len(digest) != 64 || testEvent["profile"] != profile {
			t.Fatal("unexpected SDK event profile or digest", i)
		}
	}
	requestDemo["demo_trade_id"] = "ZZZZZZZZZZZZZZZZZZ"
	call(ownerOrigin, base+"/sdk-read", http.MethodPost, requestDemo, 404, "")
	var effects int
	if err := runtime.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects)+(SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&effects); err != nil || effects != 0 {
		t.Fatal("SDK order replay wrote payment effects", err)
	}
	call(checkoutOrigin, "/api/merchant/v2/order?external_order_id=sdk-jpy-demo", http.MethodGet, nil, 404, foreignToken)
	call(checkoutOrigin, "/api/merchant/v1/order?external_order_id=sdk-jpy-demo", http.MethodGet, nil, 404, token)
	probe["amount"] = "1600"
	call(ownerOrigin, base+"/sdk-create", http.MethodPost, probe, 409, "")
	if _, err := runtime.ExecContext(ctx, "DELETE FROM huetix_m0.manual_fiat_rule_head_v2"); err == nil {
		t.Fatal("runtime has protected direct rule writes")
	}
	checkStaffInvoice(t, route, ownerOrigin, project, invoice, call)
	// An order issued through a V2 link keeps the store's JPY amount even
	// though matching and callbacks use the associated USD price.
	linkExternal := "paylink2:" + strings.Repeat("8", 32)
	linkOrder, _, err := direct.Create(ctx, project, orderstore.Intent{ExternalOrderID: linkExternal, PriceUSD: "10.00"})
	if err != nil {
		t.Fatal("issue link", err)
	}
	// The anchor can leave a live filter between pages. The next page must
	// still begin after its stable creation time and trade ID, in both directions.
	for _, oldest := range []bool{false, true} {
		anchor, next := linkOrder.TradeID, invoice.TradeID
		// Creation can share a timestamp. The database then orders by trade ID.
		var linkFirst bool
		if err := runtime.QueryRowContext(ctx, `SELECT (a.created_at,a.trade_id)>(b.created_at,b.trade_id) FROM huetix_m0.orders a,huetix_m0.orders b WHERE a.trade_id=$1 AND b.trade_id=$2`, linkOrder.TradeID, invoice.TradeID).Scan(&linkFirst); err != nil {
			t.Fatal(err)
		}
		if oldest == linkFirst {
			anchor, next = next, anchor
		}
		cursor := gin.H{"project": project, "oldest": oldest, "after_trade": anchor, "query": next}
		rows := data(call(ownerOrigin, index, http.MethodPost, cursor, 200, ""))
		if rows["total"] != float64(1) || rows["orders"].([]any)[0].(map[string]any)["trade"] != next {
			t.Fatal("cursor skipped the remaining match")
		}
		cursor["after_trade"] = next
		if data(call(ownerOrigin, index, http.MethodPost, cursor, 200, ""))["total"] != float64(0) {
			t.Fatal("cursor included its own order")
		}
		cursor["offset"] = 6
		call(ownerOrigin, index, http.MethodPost, cursor, 400, "")
	}
	link := strings.Repeat("7", 64)
	exec(`INSERT INTO huetix_m0.paylinks(id,project_id,owner_username,request_id,methods,fixed_amount,selected_amount,selected_method,trade_id,details)
	 VALUES($1,$2,$3,$4,'usdt.bep20','10.00','10.00','usdt.bep20',NULL,'{"format":"huetix-paylink-v2"}')`, link, project, operator, strings.Repeat("8", 32))
	exec(`INSERT INTO huetix_coss.link_contracts(link_id,external_id,request_hash,quote,mode,destination,signing_key,key_version)
	 VALUES($1,$2,$3,'{"currency":"JPY","amount":"1500","usd":"10.00","rate":"150","scale":0,"minor":"1500","method":"usdt.bep20","usd_price":"1","source":"fixture","observed":"2026-12-03T11:30:00Z"}','none','https://sink.example.org','synthetic','1')`, link, linkExternal, make([]byte, 32))
	// The paid-link consumer saves selection and trade binding in separate steps.
	for _, bound := range []bool{false, true} {
		if bound {
			exec(`UPDATE huetix_m0.paylinks SET trade_id=$2 WHERE id=$1`, link, linkOrder.TradeID)
		}
		linked := data(call(ownerOrigin, index, http.MethodPost, gin.H{"query": linkOrder.TradeID}, 200, ""))["orders"].([]any)[0].(map[string]any)
		facts := data(call(ownerOrigin, base+"/order-facts", http.MethodPost, gin.H{"trade": linkOrder.TradeID, "day": linkOrder.CreatedAt.UTC().Format(time.DateOnly)}, 200, ""))
		for _, row := range []map[string]any{linked, facts} {
			if row["historical_destination"] != nil || row["currency"] != "JPY" || row["original"] != "1500" || row["merchant_hook"] != false {
				t.Fatal("wrong v2 original terms")
			}
		}
		if appear := data(call(ownerOrigin, index, http.MethodPost, gin.H{"query": linkOrder.TradeID, "delivery": "unconfirmed"}, 200, "")); appear["total"] != float64(0) {
			t.Fatal("internal sink listed as merchant webhook")
		}
	}
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
  VALUES($1,3,'https://sink.example.org/next','synthetic-workspace-sdk-new-signing-key')`, project)
	exec(`UPDATE huetix_m0.projects SET callback_version=3 WHERE id=$1`, project)
	historyResponse := call(ownerOrigin, base+"/order-facts", http.MethodPost, gin.H{"trade": invoice.TradeID, "day": day}, 200, "")
	if data(historyResponse)["historical_destination"] != "https://sink.example.org/v3" || strings.Contains(historyResponse.Body.String(), "signing-key") {
		t.Fatal("wrong historical callback projection")
	}
	// Exercise encrypted reserve diagnostics without activating a network.
	const reserves = "/api/admin/workspace/reserve"
	call(ownerOrigin, reserves, http.MethodPost, gin.H{"network": "ton", "action": "save", "value": backupKey, "revision": 0}, 200, "")
	probeBackup := gin.H{"network": "ton", "action": "check", "revision": 1}
	response := call(ownerOrigin, reserves, http.MethodPost, probeBackup, 200, "")
	if strings.Contains(response.Body.String(), backupKey) || data(response)["reachable"] != true || backupProbes != 1 {
		t.Fatal("backup probe returned secret or wrong status")
	}
	call(ownerOrigin, reserves, http.MethodPost, gin.H{"network": "ton", "action": "clear", "revision": 1}, 200, "")
	call(ownerOrigin, reserves, http.MethodPost, probeBackup, 400, "")
	if backupProbes != 1 {
		t.Fatal("checked stale reserve")
	}

	// A cancelled invoice and a single linked, uncredited BSC receipt.
	const caseID = "JournalExample0001"
	hash := "0x" + strings.Repeat("b", 64)
	exec(`INSERT INTO huetix_m0.orders
 (trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,price_usd,
 rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,
 quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status)
 SELECT $1,project_id,$1,chain_id,token_contract,recipient,8500000000000000000,8.50,1,8.50,0,8.50,
 amount_policy,quote_source_version,quote_observed_at,payment_url,100,callback_version,created_at,expires_at,'cancelled'
 FROM huetix_m0.orders WHERE trade_id=$2`, caseID, invoice.TradeID)
	exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
 block_hash,block_height,block_time,tx_index,global_index,state)
 SELECT chain_id,$1,7,token_contract,'[]','fixture',$2,recipient,payable_raw,$3,101,
 ceil(extract(epoch FROM created_at)),0,7,'review' FROM huetix_m0.orders WHERE trade_id=$4`, hash, "0x"+strings.Repeat("2", 40), "0x"+strings.Repeat("a", 64), caseID)
	exec(`INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id)
 VALUES(56,$1,7,'cancelled_order',$2,$3)`, hash, project, caseID)
	journal := base + "/case-journal"
	decision := gin.H{"rail": "bsc_linked", "hash": hash, "ordinal": 6, "trade": caseID, "action": "read", "revision": 0}
	call(ownerOrigin, journal, http.MethodPost, decision, 404, "")
	decision["ordinal"] = 7
	call(ownerOrigin, foreignBase+"/case-journal", http.MethodPost, decision, 404, "")
	if data(call(ownerOrigin, journal, http.MethodPost, decision, 200, ""))["unallocated"] != "8.5" {
		t.Fatal("receipt precision lost")
	}
	decision["note"] = "verified receipt"
	decision["action"] = "comment"
	call(ownerOrigin, journal, http.MethodPost, decision, 200, "")
	decision["action"] = "close"
	call(ownerOrigin, journal, http.MethodPost, decision, 409, "")
	decision["revision"] = 1
	call(ownerOrigin, journal, http.MethodPost, decision, 200, "")
	decision["action"], decision["revision"] = "comment", 2
	call(ownerOrigin, journal, http.MethodPost, decision, 400, "")
	decision["action"] = "open"
	reopened := data(call(ownerOrigin, journal, http.MethodPost, decision, 200, ""))
	if reopened["revision"] != float64(3) || reopened["unallocated"] != "8.5" || reopened["entries"].([]any)[2].(map[string]any)["closed"] != false {
		t.Fatal("invalid case reopening")
	}
	if err := runtime.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects)+(SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&effects); err != nil || effects != 0 {
		t.Fatal("operator note affected payment")
	}
	// Book a synthetic receipt with no Telegram binding. The timestamp must
	// come from its own block. A sample stored after inclusion is never eligible.
	paidHash := "0x" + strings.Repeat("d", 64)
	included := invoice.CreatedAt.UTC().Truncate(time.Second).Add(time.Second)
	exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
 block_hash,block_height,block_time,tx_index,global_index,state)
 SELECT chain_id,$1,8,token_contract,'[]','fixture',$2,recipient,payable_raw,$3,101,$4,0,8,'pending'
 FROM huetix_m0.orders WHERE trade_id=$5`, paidHash, "0x"+strings.Repeat("2", 40), "0x"+strings.Repeat("a", 64), included.Unix(), invoice.TradeID)
	worker, err := settlement.NewWorker(runtime, freezeCallback)
	if err != nil {
		t.Fatal(err)
	}
	booked, err := worker.Process(ctx, settlement.Key{ChainID: 56, TxHash: paidHash, Ordinal: 8})
	if err != nil || booked.Disposition != settlement.Booked {
		t.Fatalf("book fixture: %v %v", err, booked.Disposition)
	}
	marketFacts := func() map[string]any {
		return data(call(ownerOrigin, base+"/order-facts", http.MethodPost, gin.H{"trade": invoice.TradeID, "day": day}, 200, ""))
	}
	fact := marketFacts()
	valuationAt, parseErr := time.Parse(time.RFC3339, fact["valuation_at"].(string))
	if parseErr != nil || !valuationAt.Equal(included) || fact["historical_market"] != nil {
		t.Fatalf("wrong historical valuation basis: %v", fact["valuation_at"])
	}
	addSample := func(offset time.Duration, price string) {
		at := included.Add(offset)
		exec(`INSERT INTO huetix_coss.preferences(scope,section,revision,settings,changed_at)
 VALUES('market-history-v1',floor(extract(epoch FROM $1::timestamptz)/90)::bigint::text,1,
 jsonb_build_object('usdt.bep20',jsonb_build_object('rate',$2::text,'observed',$1::timestamptz,'source','fixture')),$1)
 ON CONFLICT DO NOTHING`, at, price)
	}
	addSample(-6*time.Minute, "0.98")
	addSample(2*time.Minute, "1.02")
	if marketFacts()["historical_market"] != nil {
		t.Fatal("stale or future rate returned")
	}
	addSample(-2*time.Minute, "0.99")
	addSample(-2*time.Minute, "9.99")
	exec(`INSERT INTO huetix_coss.preferences(scope,section,revision,settings,changed_at)
 VALUES('market-history-v1',floor(extract(epoch FROM $1::timestamptz)/90)::bigint::text,1,
 '{"usdt.bep20":{"rate":"1","source":"fixture","observed":"not-a-timestamp"}}',$1)`, included.Add(-time.Second))
	if marketFacts()["historical_market"].(map[string]any)["usdt"].(map[string]any)["rate"] != "0.99" {
		t.Fatal("historical quote overwritten")
	}
	// Reopen with the same pre-upgrade catalog pin. No new schema or DDL.
	if err := owner.VerifyWorkspaceManualFiat(ctx, runtime); err != nil {
		t.Fatal(err)
	}
	if _, err := AdmitFixedFiatRuntimeHTTP(ctx, runtime, steps, pin); err != nil {
		t.Fatal("runtime re-admission", err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	report := data(call(ownerOrigin, "/api/admin/workspace/overview", http.MethodPost, gin.H{"from": today.AddDate(0, 0, -6).Format(time.DateOnly), "to": today.AddDate(0, 0, 1).Format(time.DateOnly), "live": true}, 200, ""))
	if len(report["projects"].([]any)) != 1 || report["projects"].([]any)[0].(map[string]any)["project_id"] != project {
		t.Fatal("wrong workspace scope")
	}
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name)
	 SELECT 'prj_'||md5('catalog-scope-'||i::text),$1,'Catalog '||i::text FROM generate_series(1,999) i`, operator)
	full := data(call(ownerOrigin, "/api/admin/workspace/overview", http.MethodPost, gin.H{"from": today.AddDate(0, 0, -6).Format(time.DateOnly), "to": today.AddDate(0, 0, 1).Format(time.DateOnly), "live": true}, 200, ""))
	if len(full["projects"].([]any)) != 1000 {
		t.Fatal("large directory incomplete")
	}
	// Cursor uses both fields because multiple threads can share touched.
	exec(`INSERT INTO huetix_coss.conversations(id,project_id,trade,client,touched)
 SELECT 'msg_'||md5(i::text),CASE WHEN i=102 THEN $2 ELSE $1 END,'Ticket'||lpad(i::text,12,'0'),decode(md5(i::text),'hex'),'2026-01-01T00:00:01.123456Z'
 FROM generate_series(1,102) i`, project, foreign)
	exec(`INSERT INTO huetix_coss.messages(conversation,buyer,body,photo) SELECT id,true,'example','' FROM huetix_coss.conversations WHERE trade LIKE 'Ticket%'`)
	readPage := func(path, method string, body any) []map[string]any {
		t.Helper()
		res := call(ownerOrigin, path, method, body, 200, "")
		var page struct{ Data []map[string]any }
		if json.Unmarshal(res.Body.Bytes(), &page) != nil {
			t.Fatal("invalid inbox page")
		}
		return page.Data
	}
	for _, path := range []string{base + "/inbox", "/api/admin/workspace/inbox"} {
		first := readPage(path, http.MethodGet, nil)
		if len(first) != 100 {
			t.Fatalf("inbox first page %d", len(first))
		}
		last := first[len(first)-1]
		next := readPage(path, http.MethodPost, gin.H{"before_id": last["id"], "before_touched": last["touched"]})
		// The earlier checkout contact plus 101 owned threads, excluding the foreign thread.
		if len(next) != 2 || next[0]["project"] != project || next[1]["project"] != project || next[0]["id"] == next[1]["id"] {
			t.Fatalf("inbox next page %d", len(next))
		}
		for _, row := range first {
			if row["project"] != project || row["id"] == next[0]["id"] || row["id"] == next[1]["id"] {
				t.Fatal("scope leak or duplicate")
			}
		}
		call(ownerOrigin, path, http.MethodPost, gin.H{"before_id": "bad", "before_touched": last["touched"]}, 400, "")
	}

	const localProject = "prj_ccdddddddddddddddddddddddddddddd"
	exec(`CREATE TABLE IF NOT EXISTS huetix_coss.demo_local_projects(project_id text PRIMARY KEY,initial_version bigint DEFAULT 1); GRANT SELECT ON huetix_coss.demo_local_projects TO huetix_runtime`)
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,$2,'Local shop')`, localProject, operator)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,1,$2,'synthetic-workspace-sdk-owner-signing-key')`, localProject, checkoutOrigin+"/api/portal/demo-local/"+localProject)
	exec(`UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1`, localProject)
	exec(`INSERT INTO huetix_coss.demo_local_projects(project_id) VALUES ($1)`, localProject)
	viewer := data(call(ownerOrigin, staffPath, http.MethodPost, gin.H{"name": "Local staff", "role": "support", "project": localProject, "integration_read": true}, 200, ""))["key"]
	readLocal := func() gin.H { return data(asStaff("integration", gin.H{"key": viewer, "revision": 1}, 200)) }
	if v := readLocal(); v["webhook"] != false || v["version"] != float64(0) || v["ton_memo"] != false {
		t.Fatal("local receipt exposed as webhook")
	}
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,2,'https://sink.example.org/new','synthetic-workspace-sdk-owner-signing-key')`, localProject)
	exec(`UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1`, localProject)
	if v := readLocal(); v["webhook"] != true || v["version"] != float64(2) {
		t.Fatal("later webhook missing")
	}

	// Publish through the owner endpoint, then exercise the mounted merchant
	// consumer, which validates both rule endpoints before allocating.
	for _, tc := range []struct {
		ref, fiat, rate, minimum, below, accepted string
	}{
		{"uah-half-tie", "UAH", "42", "21", "0.20", "0.21"},
		{"uah-above-tie", "UAH", "42.000000000000000001", "22", "0.21", "0.22"},
		{"jpy", "JPY", "150", "1", "", "30"},
		{"kwd", "KWD", "0.320", "2", "0.001", "0.032"},
		{"bhd", "BHD", "1", "5", "0.004", "0.005"},
		{"min-rate", "UAH", "0.000000000000000001", "1", "", "0.01"},
		{"max-rate", "BHD", strings.Repeat("9", 29) + "." + strings.Repeat("9", 18),
			"5" + strings.Repeat("0", 29), "4" + strings.Repeat("9", 26) + ".999", "5" + strings.Repeat("0", 26) + ".000"},
	} {
		policy := data(call(ownerOrigin, base+"/sdk-manual/"+tc.fiat, http.MethodPost,
			gin.H{"fiat": tc.fiat, "rate": tc.rate, "hours": 1, "confirm": true, "signing_version": 3}, 200, ""))
		if policy["active"] != true || policy["rate"] != tc.rate || policy["signing_version"] != float64(3) {
			t.Fatalf("%s: wrong published policy: %#v", tc.ref, policy)
		}
		var minimum string
		err := runtime.QueryRowContext(ctx, `SELECT rule#>>'{bounds,min_fiat_minor}'
 FROM huetix_m0.read_manual_fiat_rule_v2($1,'usdt.bep20',$2)`, project, tc.fiat).Scan(&minimum)
		if err != nil || minimum != tc.minimum {
			t.Fatalf("%s: got minimum %q, want %q: %v", tc.ref, minimum, tc.minimum, err)
		}
		order := gin.H{"external_order_id": "sdk-floor-" + tc.ref, "trade_type": "usdt.bep20", "fiat": tc.fiat, "money": tc.below}
		if tc.below != "" {
			call(checkoutOrigin, "/api/merchant/v2/order", http.MethodPost, order, 400, token)
		}
		order["money"] = tc.accepted
		saved := data(call(checkoutOrigin, "/api/merchant/v2/order", http.MethodPost, order, 201, token))
		if saved["money"] != tc.accepted || saved["fiat"] != tc.fiat || saved["rate"] != tc.rate ||
			saved["callback_profile"] != "huetix-paid-v3" {
			t.Fatalf("%s: wrong saved merchant terms: %#v", tc.ref, saved)
		}
		if tc.ref == "uah-half-tie" {
			order["external_order_id"], order["money"] = "sdk-floor-uah-42", "42.00"
			saved := data(call(checkoutOrigin, "/api/merchant/v2/order", http.MethodPost, order, 201, token))
			if saved["actual_amount_raw"] != "1000000000000000000" {
				t.Fatalf("42 UAH did not reserve 1 USDT: %#v", saved)
			}
		}
	}
}
