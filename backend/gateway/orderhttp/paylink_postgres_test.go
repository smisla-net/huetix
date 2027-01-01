package orderhttp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"golang.org/x/crypto/bcrypt"
)

// Both surfaces use real origin and session admission, followed by the
// ordinary BSC issuer on a disposable database. The quote is synthetic.
func TestPayLinkMountedPostgres(t *testing.T) {
	testPayLinkMountedPostgres(t, false)
}

func TestPayLinkIssuanceOptionsMountedPostgres(t *testing.T) {
	testPayLinkMountedPostgres(t, true)
}

func testPayLinkMountedPostgres(t *testing.T, checkIssuanceOptions bool) {
	t.Helper()
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("HUETIX_SIMPLE_M0_TEST_DSN for a disposable PostgreSQL cluster is required")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid disposable Postgres DSN")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	admin := stdlib.OpenDB(*cfg)
	defer admin.Close()
	// Allocate our own database so this test can share a disposable cluster.
	name := pgx.Identifier{"m0_paylink_" + time.Now().UTC().Format("20060102150405.000000000")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal("create disposable paylink database:", err)
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if _, err := admin.ExecContext(cleanup, "DROP DATABASE "+name); err != nil {
			t.Error("remove disposable paylink database:", err)
		}
	}()
	cfg.Database = strings.Trim(name, "\"")
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	exec := func(query string, params ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, params...); err != nil {
			t.Fatal(err)
		}
	}
	exec(owner.SchemaSQL + orderstore.SchemaSQL + scanner.SchemaSQL)
	exec(`CREATE SCHEMA huetix_coss;CREATE SCHEMA huetix_utxo;
 ALTER TABLE huetix_m0.orders ADD COLUMN IF NOT EXISTS method text DEFAULT 'usdt.bep20';
 CREATE TABLE huetix_utxo.invoices(project_id text,trade_id text,external_order_id text,method text,price_usd numeric,created_at timestamptz,expires_at timestamptz,atoms numeric);
 CREATE TABLE huetix_utxo.callback_outbox(trade_id text);` +
		strings.ReplaceAll(owner.WorkspaceSchema+owner.FactorSchema, "TO huetix_runtime", "TO CURRENT_USER"))
	const account = "fixture-owner"
	address := "0x" + strings.Repeat("1", 40)
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,$2,'Fixture shop'),($3,'another-owner','Another shop')`, projectA, account, projectB)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, address, projectA)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,1,'https://sink.example.com/paid','synthetic-signing-fixture')`, projectA)
	exec(`UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, projectA, address)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,101,$2,true)`, address, "0x"+strings.Repeat("a", 64))
	password := "synthetic-paylink-owner"
	digest, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	sources := &owner.NetworkSources{Key: make([]byte, 32), Market: func(context.Context) map[string]owner.MarketRate {
		return map[string]owner.MarketRate{
			"usdt.bep20":     {Rate: "1.005", Source: "coinbase-fixture", Observed: time.Now().UTC()},
			"usdt.bep20/JPY": {Rate: "150", Source: "coinbase-fixture/fx", Observed: time.Now().UTC()},
		}
	}}
	auth, err := owner.New(db, owner.Config{Origin: ownerOrigin, CheckoutOrigin: checkoutOrigin,
		Username: account, PasswordHash: string(digest), EnablePayments: true, Sources: sources})
	if err != nil {
		t.Fatal(err)
	}
	var quotes atomic.Int32
	orders := &orderstore.Store{DB: db, CheckoutOrigin: checkoutOrigin, Ready: func(context.Context, string) (bool, error) { return true, nil },
		Quote: func(context.Context) (orderstore.Quote, error) {
			quotes.Add(1)
			return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "test", ObservedAt: time.Now()}, nil
		}}
	api, err := New(Config{VerifyLinkQuote: auth.VerifyLinkQuote, ManagedLinkIssuance: checkIssuanceOptions, Store: orders, BuyerUIAssets: testBuyerUIBundle(t), OwnerOrigin: ownerOrigin, CheckoutOrigin: checkoutOrigin,
		MerchantProject: auth.MerchantProject, MerchantReadProject: auth.MerchantReadProject, AuthorizeMerchantCreate: auth.AuthorizeMerchantCreate,
		OwnerProject: auth.AuthorizeOwner, AuthorizeOwnerCreate: auth.AuthorizeOwnerCreate})
	if err != nil {
		t.Fatal(err)
	}
	if checkIssuanceOptions {
		sources.OfferMethods = api.AvailablePayLinkMethods
		orders.SelectBSC = func() (orderstore.BSCReadiness, orderstore.IssueCheck) {
			return orders.Ready, func(ctx context.Context, tx *sql.Tx, project string) error {
				active, err := networksettings.MayIssue(ctx, tx, networksettings.BSC, "usdt.bep20")
				if err != nil {
					return orderstore.ErrUnavailable
				}
				if !active {
					return orderstore.ErrPaymentNotReady
				}
				return nil
			}
		}
	}
	r := gin.New()
	r.Use(auth.CheckoutAlias)
	auth.Mount(r)
	api.Mount(r)
	api.MountPayLinks(r)
	auth.SetWorkspaceMerchantProbe(r)
	var cookie *http.Cookie
	var csrf string
	call := func(method, origin, path, content string, ownerSession bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(content))
		if method == http.MethodPost {
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
		}
		if ownerSession {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		response := httptest.NewRecorder()
		r.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s status=%d want %d", method, response.Code, status)
		}
		return response
	}
	read := func(response *httptest.ResponseRecorder, key string) string {
		t.Helper()
		var wire struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil {
			t.Fatal("invalid response envelope:", err)
		}
		result, _ := wire.Data[key].(string)
		return result
	}
	login := call(http.MethodPost, ownerOrigin, "/api/auth/login", `{"username":"fixture-owner","password":"synthetic-paylink-owner"}`, false, http.StatusOK)
	if cookies := login.Result().Cookies(); len(cookies) == 1 {
		cookie = cookies[0]
	}
	csrf = read(login, "csrf_token")
	if cookie == nil || csrf == "" {
		t.Fatal("stock owner authentication did not establish a session")
	}
	ownerPath := "/api/admin/workspace/projects/" + projectA + "/links"
	other := "/api/admin/workspace/projects/" + projectB + "/links"
	open := `{"request_id":"0123456789abcdef0123456789abcdef","methods":"usdt.bep20"}`
	call(http.MethodPost, ownerOrigin, ownerPath, open, false, http.StatusForbidden)
	call(http.MethodPost, ownerOrigin, other, open, true, http.StatusNotFound)
	issued := read(call(http.MethodPost, ownerOrigin, ownerPath, open, true, http.StatusOK), "checkout_url")
	retry := read(call(http.MethodPost, ownerOrigin, ownerPath, open, true, http.StatusOK), "checkout_url")
	if issued != retry || !strings.HasPrefix(issued, checkoutOrigin+payLinkPage) {
		t.Fatal("owner retry did not return the original exact link")
	}
	id := strings.TrimPrefix(issued, checkoutOrigin+payLinkPage)
	if !payLinkID.MatchString(id) {
		t.Fatal("invalid offer ID")
	}
	call(http.MethodGet, checkoutOrigin, payLinkPage+id, "", false, http.StatusOK)
	call(http.MethodGet, checkoutOrigin, payLinkAPI+id, "", false, http.StatusOK)
	call(http.MethodPost, checkoutOrigin, payLinkAPI+id, `{"method":"usdc.bep20","amount":"12.30"}`, false, http.StatusBadRequest)
	first := read(call(http.MethodPost, checkoutOrigin, payLinkAPI+id, `{"method":"usdt.bep20","amount":"12.3"}`, false, http.StatusOK), "checkout_path")
	if !strings.HasPrefix(first, checkoutPrefix) {
		t.Fatal("buyer checkout was not issued")
	}
	if checkIssuanceOptions {
		// Pause a rail after one invoice exists while a different offer is open.
		otherOpen := strings.Replace(open, "0123456789abcdef0123456789abcdef", "a123456789abcdef0123456789abcdef", 1)
		otherLink := read(call(http.MethodPost, ownerOrigin, ownerPath, otherOpen, true, 200), "checkout_url")
		otherID := strings.TrimPrefix(otherLink, checkoutOrigin+payLinkPage)
		const issueSettings = "/api/admin/workspace/issuance"
		pause := `{"network":"bsc","action":"save","revision":0,"enabled":{"usdt.bep20":false,"usdc.bep20":true,"bsc.bnb":true}}`
		call(http.MethodPost, ownerOrigin, issueSettings, pause, true, 200)
		openDuringPause := call(http.MethodGet, checkoutOrigin, payLinkAPI+otherID, "", false, 200).Body.String()
		selectedDuringPause := call(http.MethodGet, checkoutOrigin, payLinkAPI+id, "", false, 200).Body.String()
		if !strings.Contains(openDuringPause, `"methods":["usdt.bep20"]`) || !strings.Contains(openDuringPause, `"available_methods":[]`) ||
			strings.Contains(selectedDuringPause, "available_methods") || !strings.Contains(selectedDuringPause, `"selected_method":"usdt.bep20"`) {
			t.Fatal("pause was not limited to unselected offer choices")
		}
		if original := read(call(http.MethodPost, ownerOrigin, ownerPath, otherOpen, true, 200), "checkout_url"); original != otherLink {
			t.Fatal("pause invalidated an existing owner offer replay")
		}
		for _, listPath := range []string{ownerPath, "/api/admin/workspace/standalone"} {
			if list := call(http.MethodGet, ownerOrigin, listPath, "", true, 200).Body.String(); !strings.Contains(list, `"methods":[]`) {
				t.Fatal("paused route still visible in owner choices")
			}
		}
		// Recreate the response-loss boundary after the offer and invoice committed.
		exec(`UPDATE huetix_m0.paylinks SET trade_id=NULL WHERE id=$1`, id)
		call(http.MethodPost, checkoutOrigin, payLinkAPI+id, `{"method":"usdt.bep20","amount":"12.31"}`, false, http.StatusConflict)
		replay := read(call(http.MethodPost, checkoutOrigin, payLinkAPI+id, `{"method":"usdt.bep20","amount":"12.30"}`, false, http.StatusOK), "checkout_path")
		lookup := read(call(http.MethodGet, checkoutOrigin, payLinkAPI+id, "", false, http.StatusOK), "checkout_path")
		if first != replay || first != lookup || quotes.Load() != 1 {
			t.Fatal("buyer retry did not recover the original invoice and quote")
		}
		// A browser may still POST a choice from a cached offer preview. Only
		// the current new-invoice guard can grant the allocation.
		call(http.MethodPost, checkoutOrigin, payLinkAPI+otherID, `{"method":"usdt.bep20","amount":"12.30"}`, false, http.StatusServiceUnavailable)
		var selected bool
		if db.QueryRowContext(ctx, `SELECT selected_method IS NOT NULL FROM huetix_m0.paylinks WHERE id=$1`, otherID).Scan(&selected) != nil || selected {
			t.Fatal("rejected purchase changed the saved offer")
		}
		restore := strings.Replace(strings.Replace(pause, `"revision":0`, `"revision":1`, 1), `"usdt.bep20":false`, `"usdt.bep20":true`, 1)
		call(http.MethodPost, ownerOrigin, issueSettings, restore, true, 200)
		if now := call(http.MethodGet, checkoutOrigin, payLinkAPI+otherID, "", false, 200).Body.String(); !strings.Contains(now, `"available_methods":["usdt.bep20"]`) {
			t.Fatal("existing offer did not resume after re-enabling")
		}
		return
	}
	// Recreate the response-loss boundary after the offer and invoice committed.
	exec(`UPDATE huetix_m0.paylinks SET trade_id=NULL WHERE id=$1`, id)
	call(http.MethodPost, checkoutOrigin, payLinkAPI+id, `{"method":"usdt.bep20","amount":"12.31"}`, false, http.StatusConflict)
	replay := read(call(http.MethodPost, checkoutOrigin, payLinkAPI+id, `{"method":"usdt.bep20","amount":"12.30"}`, false, http.StatusOK), "checkout_path")
	lookup := read(call(http.MethodGet, checkoutOrigin, payLinkAPI+id, "", false, http.StatusOK), "checkout_path")
	if first != replay || first != lookup || quotes.Load() != 1 {
		t.Fatal("buyer retry did not recover the original invoice and quote")
	}
	trade := strings.TrimPrefix(first, checkoutPrefix)
	profile := "/api/admin/workspace/projects/" + projectA + "/profile"
	call("POST", ownerOrigin, profile, `{"revision":0,"return_url":"http://store.example.org"}`, true, 400)
	call("POST", ownerOrigin, profile, `{"revision":0,"title":"Demo","support":true,"return_url":"https://store.example.org/back","help_url":"https://store.example.org/help"}`, true, 200)
	call("POST", ownerOrigin, profile, `{"revision":0,"title":"Race"}`, true, 400)
	contact := "/api/portal/checkout/" + trade
	brand := call("GET", checkoutOrigin, contact+"/brand", "", false, 200)
	if read(brand, "return_url") != "https://store.example.org/back" || read(brand, "help_url") != "https://store.example.org/help" || read(brand, "title") != "Demo" {
		t.Fatal("checkout profile missing")
	}
	const settingsPath = "/api/admin/workspace/backup"
	call("GET", ownerOrigin, settingsPath, "", false, http.StatusForbidden)
	export := call("GET", ownerOrigin, settingsPath, "", true, http.StatusOK)
	var saved struct {
		Data struct {
			Backup struct {
				Format string `json:"format"`
			} `json:"backup"`
		} `json:"data"`
	}
	if json.Unmarshal(export.Body.Bytes(), &saved) != nil || saved.Data.Backup.Format != "huetix-project-appearance-v1" {
		t.Fatal("unexpected project appearance export format")
	}
	inspect := `{"action":"inspect","backup":{"format":"huetix-coss-project-appearance-v1","projects":[{"id":"` + projectA + `","name":"Demo","support":true}]}}`
	call("POST", ownerOrigin, settingsPath, strings.Replace(inspect, "huetix-coss-", "huetix-", 1), true, 200)
	call("POST", ownerOrigin, settingsPath, strings.Replace(inspect, "appearance-v1", "appearance-v9", 1), true, 400)
	call("POST", ownerOrigin, settingsPath, strings.Replace(inspect, `"support":true`, `"support":true,"return_url":"http://store.example.org"`, 1), true, 400)
	receipt := read(call("POST", ownerOrigin, settingsPath, inspect, true, 200), "receipt")
	call("POST", ownerOrigin, settingsPath, strings.Replace(inspect, `"action":"inspect"`, `"action":"restore","receipt":"`+receipt+`"`, 1), true, 200)
	if restored := call("GET", checkoutOrigin, contact+"/brand", "", false, 200); strings.Contains(restored.Body.String(), "store.example.org") {
		t.Fatal("blank backup retained the previous checkout links")
	}
	device := strings.Repeat("f", 64)
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	messageID := strings.Repeat("b", 32)
	message := `{"device":"` + device + `","action":"send","request_id":"` + messageID + `","text":"hello","photo":"` + base64.StdEncoding.EncodeToString(photo.Bytes()) + `"}`
	for range 2 {
		if !strings.Contains(call("POST", checkoutOrigin, contact+"/contact", message, false, 200).Body.String(), messageID) {
			t.Fatal("missing immutable send receipt")
		}
	}
	call("POST", checkoutOrigin, contact+"/contact", strings.Replace(message, "hello", "different", 1), false, 409)
	otherView := call("POST", checkoutOrigin, contact+"/contact", `{"device":"`+strings.Repeat("a", 64)+`","action":"read"}`, false, 200)
	if strings.Contains(otherView.Body.String(), "hello") {
		t.Fatal("unrelated browser read a support message")
	}
	var conversation string
	if db.QueryRow("SELECT id FROM huetix_coss.conversations WHERE trade=$1", trade).Scan(&conversation) != nil {
		t.Fatal("missing conversation")
	}
	var messageCount int
	if err := db.QueryRow("SELECT count(*) FROM huetix_coss.messages WHERE conversation=$1 AND buyer AND photo<>''", conversation).Scan(&messageCount); err != nil || messageCount != 1 {
		t.Fatal("buyer response replay should keep exactly one message and attachment")
	}
	call("POST", ownerOrigin, "/api/admin/workspace/reply", `{"id":"`+conversation+`","action":"send","text":"reply"}`, true, 200)
	if !strings.Contains(call("POST", checkoutOrigin, contact+"/contact", `{"device":"`+device+`","action":"read"}`, false, 200).Body.String(), "reply") {
		t.Fatal("reply missing")
	}
	access := "/api/admin/workspace/staff"
	key := read(call("POST", ownerOrigin, access, `{"name":"Staff","project":"`+projectA+`"}`, true, 200), "key")
	if !strings.Contains(call("POST", ownerOrigin, "/api/portal/staff/orders", `{"key":"`+key+`"}`, false, 200).Body.String(), trade) {
		t.Fatal("staff cannot see project order")
	}
	var grant string
	if db.QueryRow("SELECT id FROM huetix_coss.staff_access WHERE project_id=$1", projectA).Scan(&grant) != nil {
		t.Fatal("no staff access")
	}
	call("POST", ownerOrigin, access, `{"revoke":"`+grant+`"}`, true, 200)
	call("POST", ownerOrigin, "/api/portal/staff/orders", `{"key":"`+key+`"}`, false, 403)
	key = read(call("POST", ownerOrigin, access, `{"name":"Viewer","role":"viewer","project":"`+projectA+`"}`, true, 200), "key")
	supportPath := "/api/portal/staff/support"
	staffOrders := "/api/portal/staff/orders"
	call("POST", ownerOrigin, supportPath, `{"key":"`+key+`","action":"inbox"}`, false, 403)
	supportKey := read(call("POST", ownerOrigin, access, `{"name":"Helper","role":"support","project":"`+projectA+`"}`, true, 200), "key")
	if strings.Contains(call("POST", ownerOrigin, staffOrders, `{"key":"`+supportKey+`"}`, false, 200).Body.String(), trade) {
		t.Fatal("support role read order data")
	}
	call("POST", ownerOrigin, staffOrders, `{"key":"`+supportKey+`","query":"`+trade+`"}`, false, 403)
	foreignThread := "msg_" + strings.Repeat("d", 32)
	exec(`INSERT INTO huetix_coss.conversations(id,project_id,trade,client) VALUES($1,$2,$3,decode($4,'hex'))`,
		foreignThread, projectB, "a"+trade[1:], strings.Repeat("4", 64))
	inbox := call("POST", ownerOrigin, supportPath, `{"key":"`+supportKey+`","action":"inbox"}`, false, 200)
	if !strings.Contains(inbox.Body.String(), conversation) || strings.Contains(inbox.Body.String(), foreignThread) {
		t.Fatal("support inbox project isolation")
	}
	call("POST", ownerOrigin, supportPath, `{"key":"`+supportKey+`","action":"send","id":"`+foreignThread+`","text":"denied"}`, false, 404)
	reply := `{"key":"` + supportKey + `","action":"send","id":"` + conversation + `","request_id":"` + messageID + `","text":"staff reply"}`
	for range 2 {
		call("POST", ownerOrigin, supportPath, reply, false, 200)
	}
	call("POST", ownerOrigin, supportPath, strings.Replace(reply, "staff reply", "changed", 1), false, 409)
	visible := call("POST", checkoutOrigin, contact+"/contact", `{"device":"`+device+`","action":"read"}`, false, 200)
	if strings.Count(visible.Body.String(), "staff reply") != 1 {
		t.Fatal("support-role response missing for buyer")
	}
	call(http.MethodGet, checkoutOrigin, first, "", false, http.StatusOK)

	about := "/api/admin/workspace/projects/" + projectA + "/about"
	update := `{"name":"Renamed shop","domain":"alias.example.com","previous_name":"Fixture shop","previous_domain":""}`
	for _, local := range []string{"pay.internal", "pay.local", "pay.localhost", "pay.home.arpa", "shop.INTERNAL"} {
		response := call(http.MethodPost, ownerOrigin, about, strings.Replace(update, "alias.example.com", local, 1), true, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), "project.domain_invalid") {
			t.Fatal("private alias was not rejected on save")
		}
	}
	call(http.MethodPost, ownerOrigin, about, update, true, http.StatusOK)
	call(http.MethodPost, ownerOrigin, about, update, true, http.StatusConflict)
	if read(call(http.MethodGet, ownerOrigin, about, "", true, http.StatusOK), "name") != "Renamed shop" {
		t.Fatal("project rename was not applied")
	}
	newLink := strings.Replace(open, "0123456789abcdef0123456789abcdef", strings.Repeat("9", 32), 1)
	call("POST", ownerOrigin, ownerPath, strings.Replace(newLink, "{", `{"host":"",`, 1), true, 409)
	newLink = strings.Replace(newLink, "{", `{"host":"alias.example.com",`, 1)
	aliasLink := read(call(http.MethodPost, ownerOrigin, ownerPath, newLink, true, http.StatusOK), "checkout_url")
	const aliasOrigin = "https://alias.example.com"
	aliasPath := strings.TrimPrefix(aliasLink, aliasOrigin)
	if !strings.HasPrefix(aliasLink, aliasOrigin+payLinkPage) {
		t.Fatal("new link did not save configured project domain")
	}
	expectAliasRedirect := func(origin, path string) {
		t.Helper()
		h := call(http.MethodGet, origin, path, "", false, http.StatusSeeOther).Header()
		if h.Get("Location") != checkoutOrigin+path || h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("project alias did not redirect privately to canonical checkout")
		}
	}
	expectAliasRedirect(aliasOrigin, aliasPath)
	call(http.MethodGet, checkoutOrigin, aliasPath, "", false, http.StatusOK)
	call(http.MethodGet, "https://unconfigured.example.com", aliasPath, "", false, http.StatusNotFound)
	call(http.MethodGet, aliasOrigin, payLinkPage+id, "", false, http.StatusNotFound)
	call(http.MethodGet, aliasOrigin, aliasPath+"?from=extra", "", false, http.StatusNotFound)
	call(http.MethodGet, aliasOrigin, first, "", false, http.StatusNotFound)
	aliasAPI := payLinkAPI + strings.TrimPrefix(aliasPath, payLinkPage)
	call(http.MethodGet, aliasOrigin, aliasAPI, "", false, http.StatusNotFound)
	call(http.MethodPost, aliasOrigin, aliasAPI, `{"method":"usdt.bep20","amount":"12.30"}`, false, http.StatusNotFound)

	// A second project in the same installation uses a different alias.
	secondProject := "prj_" + strings.Repeat("3", 32)
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'Second shop')`, secondProject, account)
	secondBase := "/api/admin/workspace/projects/" + secondProject
	const secondOrigin = "https://second.example.com"
	call(http.MethodPost, ownerOrigin, secondBase+"/about", `{"name":"Second shop","domain":"second.example.com","previous_name":"Second shop","previous_domain":""}`, true, http.StatusOK)
	secondRequest := strings.Replace(open, "{", `{"host":"second.example.com",`, 1)
	secondLink := read(call(http.MethodPost, ownerOrigin, secondBase+"/links", secondRequest, true, http.StatusOK), "checkout_url")
	if !strings.HasPrefix(secondLink, secondOrigin+payLinkPage) {
		t.Fatal("the second project's link did not save its own host")
	}
	secondPath := strings.TrimPrefix(secondLink, secondOrigin)
	expectAliasRedirect(secondOrigin, secondPath)
	call(http.MethodGet, secondOrigin, aliasPath, "", false, http.StatusNotFound)
	call(http.MethodGet, aliasOrigin, secondPath, "", false, http.StatusNotFound)
	claimFirstHost := `{"name":"Second shop","domain":"alias.example.com","previous_name":"Second shop","previous_domain":"second.example.com"}`
	if got := call(http.MethodPost, ownerOrigin, secondBase+"/about", claimFirstHost, true, http.StatusConflict); !strings.Contains(got.Body.String(), "project.domain_used") {
		t.Fatal("the first project's active host was not protected")
	}

	clearDomain := `{"name":"Renamed shop","domain":"","previous_name":"Renamed shop","previous_domain":"alias.example.com"}`
	call(http.MethodPost, ownerOrigin, about, clearDomain, true, http.StatusOK)
	if got := call(http.MethodPost, ownerOrigin, secondBase+"/about", claimFirstHost, true, http.StatusConflict); !strings.Contains(got.Body.String(), "project.domain_used") {
		t.Fatal("the first project's retired host was not reserved")
	}
	expectAliasRedirect(aliasOrigin, aliasPath)
	expectAliasRedirect(secondOrigin, secondPath)
	call(http.MethodGet, secondOrigin, aliasPath, "", false, http.StatusNotFound)
	if read(call(http.MethodPost, ownerOrigin, ownerPath, newLink, true, http.StatusOK), "checkout_url") != aliasLink {
		t.Fatal("domain change affected the original payment link replay")
	}
	defaultRequest := strings.Replace(open, "0123456789abcdef0123456789abcdef", strings.Repeat("8", 32), 1)
	defaultLink := read(call(http.MethodPost, ownerOrigin, ownerPath, defaultRequest, true, http.StatusOK), "checkout_url")
	if !strings.HasPrefix(defaultLink, checkoutOrigin+payLinkPage) {
		t.Fatal("a new link did not use the canonical domain after clearing the alias")
	}
	call(http.MethodGet, aliasOrigin, strings.TrimPrefix(defaultLink, checkoutOrigin), "", false, http.StatusNotFound)
	o, err := orders.GetByTradeID(ctx, trade)
	if err != nil || o.ProjectID != projectA || o.PriceUSD != "12.30" || o.Recipient != address || o.CallbackVersion != 1 || o.Status != "waiting" {
		t.Fatal("ordinary invoice terms missing or changed:", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.orders").Scan(&count); err != nil || count != 1 {
		t.Fatal("buyer retry created extra orders:", err)
	}
	direct := "/api/admin/workspace/standalone"
	req := `{"request_id":"11111111111111111111111111111111","merchant":"One-off","reference":"ORD123","minutes":20,"amount":"15.99","addresses":{"usdt.bep20":"0x2222222222222222222222222222222222222222"}}`
	call("POST", ownerOrigin, direct, req, false, 403)
	call("POST", ownerOrigin, direct, strings.Replace(req, "0x"+strings.Repeat("2", 40), address, 1), true, 409)
	directURL := read(call("POST", ownerOrigin, direct, req, true, 200), "checkout_url")
	if directURL == "" || directURL != read(call("POST", ownerOrigin, direct, req, true, 200), "checkout_url") {
		t.Fatal("direct replay")
	}
	call("POST", ownerOrigin, direct, strings.Replace(req, "15.99", "16.99", 1), true, 409)
	directAPI := strings.Replace(strings.TrimPrefix(directURL, checkoutOrigin), "/pay/link/", payLinkAPI, 1)
	if read(call("GET", checkoutOrigin, directAPI, "", false, 200), "merchant") != "One-off" {
		t.Fatal("missing direct merchant")
	}
	exec(`UPDATE huetix_m0.recipients SET start_height=100 WHERE address=$1`, "0x"+strings.Repeat("2", 40))
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,101,$2,true)`, "0x"+strings.Repeat("2", 40), "0x"+strings.Repeat("a", 64))
	issueDirect := func() string {
		return read(call("POST", checkoutOrigin, directAPI, `{"method":"usdt.bep20"}`, false, 200), "checkout_path")
	}
	path := issueDirect()
	if path == "" || issueDirect() != path {
		t.Fatal("direct invoice replay")
	}
	directOrder, e := orders.GetByTradeID(ctx, strings.TrimPrefix(path, checkoutPrefix))
	if e != nil || directOrder.ProjectID == projectA || directOrder.PriceUSD != "15.99" || directOrder.Recipient != "0x"+strings.Repeat("2", 40) {
		t.Fatal("direct routing", e)
	}
	if strings.Contains(call("GET", ownerOrigin, "/api/admin/projects", "", true, 200).Body.String(), directOrder.ProjectID) {
		t.Fatal("direct recipient in directory")
	}
	if !strings.Contains(call("GET", ownerOrigin, direct, "", true, 200).Body.String(), "ORD123") {
		t.Fatal("direct link history")
	}
	credentialPath := "/api/admin/projects/" + projectA + "/credentials"
	keyRes := call("POST", ownerOrigin, credentialPath, `{"label":"SDK huetix fixture","scopes":["orders:create","orders:read"]}`, true, http.StatusCreated)
	keyID, token := read(keyRes, "id"), read(keyRes, "secret")
	if keyID == "" || token == "" {
		t.Fatal("missing issued SDK fixture key")
	}
	sdk := func(action string, content any, status int) *httptest.ResponseRecorder {
		t.Helper()
		wire, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		return call("POST", ownerOrigin, "/api/admin/workspace/projects/"+projectA+"/sdk-"+action, string(wire), true, status)
	}
	sdk("check", map[string]any{"id": keyID, "token": token}, http.StatusOK)
	draft := map[string]any{"id": keyID, "token": token, "external_order_id": "ops-sdk-fixture", "amount": "1.20", "confirm": false}
	sdk("create", draft, http.StatusBadRequest)
	draft["confirm"] = true
	issuedSDK := read(sdk("create", draft, http.StatusOK), "trade_id")
	if !validTradeID(issuedSDK) || issuedSDK != read(sdk("create", draft, http.StatusOK), "trade_id") {
		t.Fatal("SDK issuance did not reconcile the same durable trade")
	}
	savedSDK := sdk("read", map[string]any{"id": keyID, "token": token, "external_order_id": "ops-sdk-fixture"}, http.StatusOK)
	if issuedSDK != read(savedSDK, "trade_id") || read(savedSDK, "money") != "1.20" || read(savedSDK, "fiat") != "USD" || read(savedSDK, "trade_type") != "usdt.bep20" {
		t.Fatal("SDK lookup did not read the real merchant invoice")
	}
	draft["amount"] = "1.21"
	sdk("create", draft, http.StatusConflict)
	exec(`UPDATE huetix_m0.merchant_credentials SET revoked_at=clock_timestamp() WHERE id=$1`, keyID)
	sdk("check", map[string]any{"id": keyID, "token": token}, http.StatusNotFound)

	exec(`CREATE TABLE huetix_utxo.identities(project_id text,trade_id text,external_order_id text,method text)`)
	const archiveOrigin = "11111111111111111111111111111111"
	const archiveProjection = `{
  "format":"huetix-bepusdt-history-json-v1","source_profile":"bepusdt-main-8a91be6a-projection-v1",
  "origin":"11111111111111111111111111111111","time_basis":"UTC",
  "orders":[{"group":"fixture-shop","trade_id":"legacy-fixture-id","external_id":"legacy-fixture-ref",
    "method":"usdt.bep20","fiat":"JPY","original":"2459.00","asset_amount":"0.11","status":2,
    "created_utc":"2026-11-13T10:05:00Z","expires_utc":"2026-11-13T10:25:00Z"}],
  "wallets":[],"settings":{"payment_timeout_seconds":"1200","rate_hints":[]}
 }`
	archive := func(action string, request map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		request["action"] = action
		wire, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return call("POST", ownerOrigin, "/api/admin/workspace/archive-preview", string(wire), true, status)
	}
	projection := map[string]any{"origin": archiveOrigin, "projection": archiveProjection}
	type archiveView struct {
		Data struct {
			Preview struct {
				Review string `json:"review_sha256"`
				Closed struct {
					History []struct {
						ID        string
						ProjectID string
					}
				} `json:"closed_history_review"`
			}
		}
	}
	view := func(active *httptest.ResponseRecorder) archiveView {
		t.Helper()
		var result archiveView
		if json.Unmarshal(active.Body.Bytes(), &result) != nil || len(result.Data.Preview.Closed.History) != 1 || result.Data.Preview.Closed.History[0].ID == "" {
			t.Fatal("archive preview did not expose exactly one opaque row")
		}
		return result
	}
	inspected := view(archive("inspect", projection, http.StatusOK))
	opaqueID := inspected.Data.Preview.Closed.History[0].ID
	projection["exceptions"] = []map[string]string{{"id": opaqueID, "project": projectB}}
	archive("review", projection, http.StatusBadRequest)
	projection["exceptions"] = []map[string]string{{"id": opaqueID, "project": projectA}}
	review := view(archive("review", projection, http.StatusOK))
	if review.Data.Preview.Closed.History[0].ProjectID != projectA {
		t.Fatal("per-invoice archive mapping was not applied")
	}
	projection["selected"] = []string{opaqueID}
	projection["review"] = review.Data.Preview.Review
	batch := read(archive("prepare", projection, http.StatusOK), "id")
	if batch == "" || read(archive("commit", projection, http.StatusOK), "id") != batch || read(archive("commit", projection, http.StatusOK), "id") != batch {
		t.Fatal("archive commit changed the prepared batch identifier")
	}
	history := archive("history", map[string]any{}, http.StatusOK).Body.String()
	if !strings.Contains(history, batch) || strings.Contains(history, "legacy-fixture-id") || strings.Contains(history, "legacy-fixture-ref") {
		t.Fatal("archive readback lost batch evidence or exposed source references")
	}

	archive("history", map[string]any{"before": "invalid"}, http.StatusBadRequest)
	exec(`INSERT INTO huetix_coss.legacy_history(owner_username,id,origin,project_id,fingerprint,facts,archived_at)
 SELECT owner_username,lpad(to_hex(n),64,'0'),origin,project_id,fingerprint,facts,archived_at-interval '1 second'
 FROM huetix_coss.legacy_history CROSS JOIN generate_series(1,500) n WHERE id=$1`, opaqueID)
	firstPage := archive("history", map[string]any{}, http.StatusOK)
	cursor := read(firstPage, "next")
	if len(cursor) != 64 || strings.Count(firstPage.Body.String(), `"facts":`) != 500 {
		t.Fatal("first archive page missing cursor or records")
	}
	lastPage := archive("history", map[string]any{"before": cursor}, http.StatusOK)
	if strings.Count(lastPage.Body.String(), `"facts":`) != 1 || read(lastPage, "next") != "" {
		t.Fatal("archive continuation skipped or repeated a record")
	}
	archive("batches", map[string]any{}, http.StatusOK)

	// New Workspace links select their own immutable callback and price. Exercise
	// the ordinary HTTP issuer and the same transactional projection as settlement.
	quoteInput := `{"method":"usdt.bep20","currency":"JPY","amount":"150","for_link":true}`
	ticket := read(call("POST", ownerOrigin, "/api/admin/workspace/projects/"+projectA+"/invoice-price", quoteInput, true, 200), "ticket")
	if ticket == "" {
		t.Fatal("missing signed JPY quote")
	}
	const customKey = "synthetic-fixture-signing-key-0123456789"
	custom := `{"format":"huetix-paylink-v2","hook":"custom","hook_url":"https://v2.example.org/paid","hook_key":"` + customKey + `","request_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","reference":"v2-jpy","amount":"1.01","methods":"usdt.bep20","ticket":"` + ticket + `"}`
	call("POST", ownerOrigin, ownerPath, strings.Replace(custom, "1.01", "1.02", 1), true, 409)
	call("POST", ownerOrigin, ownerPath, strings.Replace(custom, "https://v2.example.org", "http://v2.example.org", 1), true, 409)
	create := func(request string) string {
		return strings.TrimPrefix(read(call("POST", ownerOrigin, ownerPath, request, true, 200), "checkout_url"), checkoutOrigin+payLinkPage)
	}
	customID := create(custom)
	// Two orders fit under a one-cent adjustment cap. A third may not
	// silently consume the next available slot, even after a rule change.
	pairPath := strings.TrimSuffix(ownerPath, "/links")
	now := time.Now().UTC()
	capRule := func(revision, maximum int) string {
		return fmt.Sprintf(`{"revision":%d,"global_revision":0,"keys":["usdt.bep20/JPY"],"rule":{"mode":"manual","value":"150","start":%q,"end":%q,"bounds":{"minimum":"150","maximum":"15000","low":"149","high":"151","max_adjustment_cents":%d}}}`,
			revision, now.Add(-time.Minute).Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano), maximum)
	}
	call("POST", ownerOrigin, pairPath+"/rate-rules", capRule(0, 5), true, 400)
	subCent := strings.NewReplacer(`"value":"150"`, `"value":"100000"`, `"high":"151"`, `"high":"100000"`).Replace(capRule(0, 1))
	call("POST", ownerOrigin, pairPath+"/rate-rules", subCent, true, 400)
	call("POST", ownerOrigin, pairPath+"/rate-rules", capRule(0, 1), true, 200)
	capQuote := call("POST", ownerOrigin, pairPath+"/invoice-price",
		`{"method":"usdt.bep20","currency":"JPY","amount":"1500","for_link":true}`, true, 200)
	capTicket := read(capQuote, "ticket")
	usd := read(capQuote, "usd")
	if capTicket == "" || usd != "10.05" || !strings.Contains(capQuote.Body.String(), `"max_adjustment_cents":1`) {
		t.Fatal("price calculation lost the saved cap")
	}
	var capped [3]string
	for i := range capped {
		capped[i] = create(fmt.Sprintf(`{"format":"huetix-paylink-v2","hook":"custom","hook_url":"https://v2.example.org/paid","hook_key":"%s","request_id":"%032x","amount":"%s","methods":"usdt.bep20","ticket":"%s"}`,
			customKey, 900+i, usd, capTicket))
	}
	call("POST", ownerOrigin, pairPath+"/rate-rules", capRule(1, 4), true, 200)
	var raw string
	var capTrade string
	priorQuotes := quotes.Load()
	for i, id := range capped[:2] {
		const redeem = `{"method":"usdt.bep20"}`
		path := read(call("POST", checkoutOrigin, payLinkAPI+id, redeem, false, 200), "checkout_path")
		capTrade = strings.TrimPrefix(path, checkoutPrefix)
		var adjustment, base, payable int
		var usdAtIssue, usdRate, source, policy string
		err := db.QueryRowContext(ctx, `SELECT (adjustment_usdt*100)::int,(base_usdt*100)::int,(payable_usdt*100)::int,
			price_usd::text,rate_usd_per_usdt::text,quote_source_version,amount_policy,payable_raw::text FROM huetix_m0.orders WHERE trade_id=$1`, capTrade).
			Scan(&adjustment, &base, &payable, &usdAtIssue, &usdRate, &source, &policy, &raw)
		if err != nil || adjustment != i || base != 1000 || payable != base+i || usdAtIssue != "10.05" ||
			usdRate != "1.005" || source != "manual-rule+coinbase-fixture" || policy != orderstore.AmountPolicy {
			t.Fatal("incorrect frozen fiat order or adjustment", i, base, payable, adjustment, usdAtIssue, usdRate, source, policy, err)
		}
		// A lost response after the order commit restores the exact same trade.
		exec(`UPDATE huetix_m0.paylinks SET trade_id=NULL WHERE id=$1`, id)
		if resumed := read(call("POST", checkoutOrigin, payLinkAPI+id, redeem, false, 200), "checkout_path"); resumed != path {
			t.Fatal("capped link resume changed invoice identity")
		}
	}
	if quotes.Load() != priorQuotes {
		t.Fatal("capped link recalculated its saved manual price")
	}
	var storedMethod string
	if err := db.QueryRowContext(ctx, `SELECT quote->>'method' FROM huetix_coss.link_contracts WHERE link_id=$1`, capped[1]).Scan(&storedMethod); err != nil || storedMethod != linkv2.ManualBSCMethod {
		t.Fatal("capped link lost its internal allocation version", err)
	}
	external, err := linkv2.ExternalID(ctx, db, capped[1])
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	capMessage, overlayErr := delivery.OverlayLinkV2(ctx, tx, delivery.Message{ProjectID: projectA, TradeID: capTrade}, delivery.LinkV2Payment{
		EventID: "bsc:capped:0", ExternalID: external, Method: "usdt.bep20", USD: usd, RawAmount: raw, TxID: "0x" + strings.Repeat("1", 64)})
	tx.Rollback()
	body := string(capMessage.Body)
	if overlayErr != nil || !strings.Contains(body, `"actual_amount":"10.01"`) ||
		!strings.Contains(body, `"method":"usdt.bep20"`) || strings.Contains(body, "max_adjustment_cents") ||
		strings.Contains(body, linkv2.ManualBSCMethod) {
		t.Fatal("callback did not project the immutable payable amount and public method", overlayErr)
	}
	exhausted := call("POST", checkoutOrigin, payLinkAPI+capped[2], `{"method":"usdt.bep20"}`, false, 409)
	if !strings.Contains(exhausted.Body.String(), "amount_capacity_exhausted") {
		t.Fatal("capped invoice did not return the capacity error")
	}
	var untouched bool
	if err := db.QueryRowContext(ctx, `SELECT l.selected_method IS NULL AND l.selected_amount IS NULL AND l.trade_id IS NULL AND NOT EXISTS (
SELECT FROM huetix_m0.orders o WHERE o.project_id=l.project_id AND o.external_order_id=c.external_id
)
FROM huetix_m0.paylinks l JOIN huetix_coss.link_contracts c ON c.link_id=l.id WHERE l.id=$1`, capped[2]).Scan(&untouched); err != nil || !untouched {
		t.Fatal("failed allocation changed the offer", err)
	}
	legacy := create(`{"request_id":"dddddddddddddddddddddddddddddddd","amount":"10.05","methods":"usdt.bep20"}`)
	if path := read(call("POST", checkoutOrigin, payLinkAPI+legacy, `{"method":"usdt.bep20"}`, false, 200), "checkout_path"); !strings.HasPrefix(path, checkoutPrefix) {
		t.Fatal("old link did not retain the existing allocation window")
	}
	capPublic := call("GET", checkoutOrigin, payLinkAPI+capped[0], "", false, 200).Body.String()
	if !strings.Contains(capPublic, `"currency":"JPY"`) || !strings.Contains(capPublic, `"method":"usdt.bep20"`) ||
		strings.Contains(capPublic, "max_adjustment_cents") || strings.Contains(capPublic, linkv2.ManualBSCMethod) {
		t.Fatal("private allocation limit leaked to buyer")
	}
	call("POST", ownerOrigin, ownerPath, strings.Replace(custom, "v2.example.org", "other.example.org", 1), true, 409)
	if create(custom) != customID {
		t.Fatal("link retry rotated the frozen terms")
	}
	public := call("GET", checkoutOrigin, payLinkAPI+customID, "", false, 200).Body.String()
	if !strings.Contains(public, `"currency":"JPY"`) || strings.Contains(public, "v2.example.org") || strings.Contains(public, customKey) || strings.Contains(public, ticket) {
		t.Fatal("buyer price or route disclosure")
	}
	inherited := `{"format":"huetix-paylink-v2","hook":"inherit","request_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","amount":"2.34","methods":"usdt.bep20"}`
	inheritedID := create(inherited)
	internalID := create(`{"format":"huetix-paylink-v2","hook":"none","request_id":"cccccccccccccccccccccccccccccccc","methods":"usdt.bep20"}`)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,2,'https://rotated.example.org/paid','synthetic-new-signing-fixture')`, projectA)
	exec(`UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1`, projectA)
	if create(inherited) != inheritedID {
		t.Fatal("callback rotation changed retry")
	}
	for _, tc := range []struct{ link, body, usd, dest, key, fiat string }{
		{customID, `{"method":"usdt.bep20"}`, "1.01", "https://v2.example.org/paid", customKey, "JPY"},
		{inheritedID, `{"method":"usdt.bep20"}`, "2.34", "https://sink.example.com/paid", "synthetic-signing-fixture", "USD"},
		{internalID, `{"method":"usdt.bep20","amount":"3.21"}`, "3.21", checkoutOrigin + "/api/portal/direct/" + projectA, "", "USD"},
	} {
		trade := strings.TrimPrefix(read(call("POST", checkoutOrigin, payLinkAPI+tc.link, tc.body, false, 200), "checkout_path"), checkoutPrefix)
		if !validTradeID(trade) {
			t.Fatal("missing V2 trade")
		}
		if tc.fiat == "JPY" && !strings.Contains(call("GET", checkoutOrigin, "/api/portal/checkout/"+trade+"/brand", "", false, 200).Body.String(), `"currency":"JPY"`) {
			t.Fatal("missing original fiat on checkout")
		}
		var raw string
		if err := db.QueryRowContext(ctx, `SELECT payable_raw FROM huetix_m0.orders WHERE trade_id=$1`, trade).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		external, err := linkv2.ExternalID(ctx, db, tc.link)
		guess := sha256.Sum256([]byte("huetix/paylink/v2/" + tc.link))
		if err != nil || external == "paylink2:"+hex.EncodeToString(guess[:16]) || strings.Contains(public, external) {
			t.Fatal("predictable or disclosed order identity")
		}
		var prior string
		for attempt := 0; attempt < 2; attempt++ {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			msg, err := delivery.OverlayLinkV2(ctx, tx, delivery.Message{ProjectID: projectA, TradeID: trade}, delivery.LinkV2Payment{
				EventID: "bsc:fixture:0", ExternalID: external, Method: "usdt.bep20", USD: tc.usd, RawAmount: raw, TxID: "0x" + strings.Repeat("1", 64)})
			tx.Rollback()
			if err != nil || msg.Destination != tc.dest || msg.KeyRef != "huetix-paylink-v2" || prior != "" && prior != string(msg.Body) {
				t.Fatal("V2 projection/rotation/replay", err)
			}
			prior = string(msg.Body)
			var event struct {
				Payload   json.RawMessage `json:"payload"`
				Signature string          `json:"signature"`
			}
			if json.Unmarshal(msg.Body, &event) != nil || !strings.Contains(string(event.Payload), `"currency":"`+tc.fiat+`"`) {
				t.Fatal("missing immutable V2 price")
			}
			if tc.key != "" {
				mac := hmac.New(sha256.New, []byte(tc.key))
				mac.Write([]byte("huetix-paylink-v2\x00"))
				mac.Write(event.Payload)
				if event.Signature != hex.EncodeToString(mac.Sum(nil)) {
					t.Fatal("wrong V2 signing key or payload")
				}
			}
		}
	}
	directV2 := strings.Replace(strings.Replace(req, "11111111111111111111111111111111", "dddddddddddddddddddddddddddddddd", 1), "{", `{"format":"huetix-paylink-v2","hook":"none",`, 1)
	call("POST", ownerOrigin, direct, strings.Replace(directV2, `"none"`, `"inherit"`, 1), true, 409)
	call("POST", ownerOrigin, direct, directV2, true, 200)

}
