package gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"golang.org/x/crypto/bcrypt"
)

const (
	ownerOrigin  = "https://owner.example.org"
	buyerOrigin  = "https://pay.example.org"
	merchantPath = "/api/merchant/v1/order"
)

type wire struct {
	Data  map[string]any `json:"data"`
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

type runtimeClient struct {
	t           *testing.T
	server      *httptest.Server
	ownerCookie *http.Cookie
	csrf        string
}

func (c *runtimeClient) request(method, origin, path string, body map[string]string, token string, status int) ([]byte, []*http.Cookie) {
	c.t.Helper()
	if body == nil {
		return c.requestJSON(method, origin, path, nil, token, status)
	}
	return c.requestJSON(method, origin, path, body, token, status)
}

func (c *runtimeClient) requestJSON(method, origin, path string, body any, token string, status int) ([]byte, []*http.Cookie) {
	c.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, c.server.URL+path, &buf)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(origin, "https://")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Owner mutations require the canonical Origin even without a JSON body.
	if body != nil || (origin == ownerOrigin && method != http.MethodGet) {
		req.Header.Set("Origin", origin)
	}
	if origin == ownerOrigin && c.ownerCookie != nil {
		req.AddCookie(c.ownerCookie)
		req.Header.Set("X-Huetix-CSRF", c.csrf)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.server.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if res.StatusCode != status {
		// Login and one-time credential responses can contain credentials.
		var response wire
		_ = json.Unmarshal(out, &response)
		c.t.Fatalf("%s %s: HTTP %d, error %s, want %d", method, path, res.StatusCode, response.Error.Code, status)
	}
	if strings.HasPrefix(path, merchantPath) && res.Header.Get("Cache-Control") != "no-store" {
		c.t.Fatalf("%s %s: merchant response must not be cached", method, path)
	}
	return out, res.Cookies()
}

func (c *runtimeClient) expectMerchantConnection(ctx context.Context, token, projectID string, wantStatus int) {
	c.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.server.URL+"/api/merchant/v1/connection", nil)
	if err != nil {
		c.t.Fatal("construct merchant connection request")
	}
	req.Host = strings.TrimPrefix(buyerOrigin, "https://")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Huetix-Expected-Project", projectID)
	client := &http.Client{
		Transport: c.server.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Do(req)
	if err != nil {
		c.t.Fatal("send merchant connection request")
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 64))
	if err != nil || res.TLS == nil || res.Header.Get("Cache-Control") != "no-store" || res.StatusCode != wantStatus {
		c.t.Fatalf("merchant connection did not return the expected TLS/no-store HTTP %d", wantStatus)
	}
	if wantStatus == http.StatusOK {
		if string(out) != `{"same_project":true}` {
			c.t.Fatal("merchant connection did not return exactly the same-project confirmation")
		}
	} else if len(out) != 0 || res.Header.Get("Content-Type") != "" {
		c.t.Fatal("merchant connection refusal was not empty")
	}
}

func decode(t *testing.T, raw []byte) wire {
	t.Helper()
	var value wire
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func field(t *testing.T, value wire, name string) string {
	t.Helper()
	got, ok := value.Data[name].(string)
	if !ok || got == "" {
		t.Fatalf("missing nonempty data.%s", name)
	}
	return got
}

func TestGatewayRuntimeOwnerIssueAndCheckoutPostgres(t *testing.T) {
	migrationDSN := os.Getenv("HUETIX_SIMPLE_M0_INTEGRATION_MIGRATION_DSN")
	runtimeDSN := os.Getenv("HUETIX_SIMPLE_M0_INTEGRATION_RUNTIME_DSN")
	if migrationDSN == "" || runtimeDSN == "" {
		t.Skip("requires a disposable PostgreSQL database and two separate DSNs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	open := func(dsn string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	migrator, db := open(migrationDSN), open(runtimeDSN)
	var role string
	if err := db.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx, migrator, role, gateway.Migrations()); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var seeds [40]byte
	if _, err := rand.Read(seeds[:]); err != nil {
		t.Fatal(err)
	}
	username := "m0-test-" + hex.EncodeToString(seeds[:8])
	password := "synthetic-local-owner"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	config := gateway.HTTPConfig{OwnerOrigin: ownerOrigin, CheckoutOrigin: buyerOrigin, Username: username, PasswordHash: string(hash),
		OwnerAssets: fstest.MapFS{
			"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
			"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture for runtime route */")},
		},
	}
	var chainReady atomic.Bool
	payments := gateway.PaymentServices{
		Quote: func(context.Context) (orderstore.Quote, error) {
			return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "synthetic-test", ObservedAt: time.Now().UTC()}, nil
		},
		Ready: func(context.Context, string) (bool, error) { return chainReady.Load(), nil },
	}
	start := func(db *sql.DB) runtimeClient {
		t.Helper()
		if err := database.CheckRuntime(ctx, db, gateway.Migrations()); err != nil {
			t.Fatal(err)
		}
		handler, err := gateway.NewHTTP(db, config, payments)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewTLSServer(handler)
		t.Cleanup(server.Close)
		return runtimeClient{t: t, server: server}
	}
	c := start(db)
	c.request("GET", ownerOrigin, "/readyz", nil, "", 200)
	runtimeReply, _ := c.request("GET", ownerOrigin, "/runtime", nil, "", 200)
	var status struct {
		Mode         string `json:"runtime_mode"`
		PaymentReady bool   `json:"payment_ready"`
	}
	if err := json.Unmarshal(runtimeReply, &status); err != nil || status.Mode != "gateway" || status.PaymentReady {
		t.Fatalf("runtime should start with payments held: %s", runtimeReply)
	}
	c.request("GET", buyerOrigin, "/", nil, "", 404)
	c.request("GET", buyerOrigin, "/login", nil, "", 404)
	page, _ := c.request("GET", ownerOrigin, "/login", nil, "", 200)
	if !bytes.Contains(page, []byte("owner-cookie-testHash01.js")) {
		t.Fatal("owner shell is not mounted")
	}
	c.request("GET", ownerOrigin, "/owner-cookie-assets/assets/owner-cookie-testHash01.js", nil, "", 200)
	c.request("GET", buyerOrigin, "/owner-cookie-assets/assets/owner-cookie-testHash01.js", nil, "", 404)
	login, cookies := c.request("POST", ownerOrigin, "/api/auth/login", map[string]string{"username": username, "password": password}, "", 200)
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatal("missing protected owner cookie")
	}
	c.ownerCookie = cookies[0]
	c.csrf = field(t, decode(t, login), "csrf_token")

	addresses := [2]string{"0x" + hex.EncodeToString(seeds[:20]), "0x" + hex.EncodeToString(seeds[20:])}
	var tokens, projectPaths, projectIDs [2]string
	for i, name := range []string{"A", "B"} {
		out, _ := c.request("POST", ownerOrigin, "/api/admin/projects", map[string]string{"name": name}, "", 201)
		projectIDs[i] = field(t, decode(t, out), "project_id")
		base := "/api/admin/projects/" + projectIDs[i]
		projectPaths[i] = base
		c.request("PUT", ownerOrigin, base+"/address", map[string]string{"address": addresses[i]}, "", 200)
		callback := map[string]string{"destination": "https://receiver-" + strings.ToLower(name) + ".example.org/callback", "signing_key": "synthetic-callback-key-" + name}
		c.request("POST", ownerOrigin, base+"/callback", callback, "", 200)
		out, _ = c.request("POST", ownerOrigin, base+"/credentials", map[string]string{"label": "Orders " + name}, "", 201)
		tokens[i] = field(t, decode(t, out), "secret")
	}
	intent := map[string]string{"external_order_id": "demo-42", "trade_type": "usdt.bep20", "money": "12.30", "fiat": "USD"}
	out, _ := c.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 503)
	if got := decode(t, out).Error.Code; got != "payment_not_ready" {
		t.Fatalf("readiness: %s", got)
	}
	// Model the scanner's checked durable cursor as well as the saved start.
	if rows, err := db.ExecContext(ctx, "UPDATE huetix_m0.recipients SET start_height=100 WHERE address IN ($1,$2)", addresses[0], addresses[1]); err != nil {
		t.Fatal(err)
	} else if n, err := rows.RowsAffected(); err != nil || n != 2 {
		t.Fatalf("source fixture updated %d addresses: %v", n, err)
	}
	if rows, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
		SELECT address,100,$3,true FROM huetix_m0.recipients WHERE address IN ($1,$2)`, addresses[0], addresses[1], "0x"+strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	} else if n, err := rows.RowsAffected(); err != nil || n != 2 {
		t.Fatalf("fixture checked %d cursors: %v", n, err)
	}
	chainReady.Store(true)

	out, _ = c.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 201)
	a := decode(t, out)
	c.request("GET", buyerOrigin, merchantPath+"?external_order_id=demo-42", nil, tokens[1], 404)
	out, _ = c.request("POST", buyerOrigin, merchantPath, intent, tokens[1], 201)
	b := decode(t, out)
	aID, bID := field(t, a, "trade_id"), field(t, b, "trade_id")
	if aID == bID || field(t, a, "address") != addresses[0] || field(t, b, "address") != addresses[1] ||
		field(t, a, "amount") != "12.30" || field(t, b, "amount") != "12.30" {
		t.Fatal("project isolation or base price differs")
	}

	ownerIntent := map[string]string{"external_order_id": "demo-43", "amount": "12.30"}
	out, _ = c.request("POST", ownerOrigin, projectPaths[0]+"/payments", ownerIntent, "", 201)
	ownerInvoice := decode(t, out)
	nextID := field(t, ownerInvoice, "trade_id")
	out, _ = c.request("GET", buyerOrigin, merchantPath+"?external_order_id=demo-43", nil, tokens[0], 200)
	next := decode(t, out)
	if nextID == aID || nextID != field(t, next, "trade_id") || field(t, next, "address") != addresses[0] ||
		field(t, next, "amount") != "12.31" || field(t, next, "payment_url") != field(t, ownerInvoice, "checkout_url") {
		t.Fatal("second active invoice did not reserve a distinct amount at the same address")
	}
	shell, _ := c.request("GET", buyerOrigin, strings.TrimPrefix(field(t, next, "payment_url"), buyerOrigin), nil, "", 200)
	assertCompatibleCheckout(t, c, shell, "usdt.bep20")
	out, _ = c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": nextID}, "", 200)
	info := decode(t, out)
	if field(t, info, "actual_amount") != "12.31" || field(t, info, "token") != addresses[0] ||
		field(t, info, "actual_amount_raw") != "12310000000000000000" || field(t, info, "amount_policy") != "m0-usdt-cent-allocation-v1" {
		t.Fatal("checkout and merchant order details differ")
	}

	// A merchant integration can read its own order without any create grant.
	// The fixtures give B and A the same external ID, then give only A demo-43.
	readWire, _ := c.requestJSON("POST", ownerOrigin, projectPaths[1]+"/credentials",
		map[string]any{"label": "Read-only integration", "scopes": []string{"orders:read"}}, "", 201)
	readCredential := decode(t, readWire)
	readOnly, readCredentialID := field(t, readCredential, "secret"), field(t, readCredential, "id")
	ownReadPath := merchantPath + "?external_order_id=demo-42"
	foreignReadPath := merchantPath + "?external_order_id=demo-43"
	ownRead, _ := c.request("GET", buyerOrigin, ownReadPath, nil, readOnly, 200)
	ownOrder := decode(t, ownRead)
	if field(t, ownOrder, "trade_id") != bID || field(t, ownOrder, "address") != addresses[1] {
		t.Fatal("read-only credential did not resolve to its own project")
	}
	assertDenial := func(raw []byte, code string) {
		t.Helper()
		got := decode(t, raw)
		if got.Error.Code != code || got.Data != nil {
			t.Fatalf("expected generic %s without order data", code)
		}
	}
	foreignRead, _ := c.request("GET", buyerOrigin, foreignReadPath, nil, readOnly, 404)
	assertDenial(foreignRead, "order_not_found")
	unknownRead, _ := c.request("GET", buyerOrigin, merchantPath+"?external_order_id=does-not-exist", nil, readOnly, 404)
	assertDenial(unknownRead, "order_not_found")

	orderAndReservationCounts := func() [4]int {
		t.Helper()
		var n [4]int
		err := db.QueryRowContext(ctx, `
			SELECT (SELECT count(*) FROM huetix_m0.orders
			            WHERE recipient IN ($1, $2)),
			       (SELECT count(*) FROM huetix_m0.amount_reservations
			            WHERE recipient IN ($1, $2)),
			       (SELECT count(*) FROM huetix_m0.orders),
			       (SELECT count(*) FROM huetix_m0.amount_reservations)
		`, addresses[0], addresses[1]).Scan(&n[0], &n[1], &n[2], &n[3])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := orderAndReservationCounts()
	if before[0] != 3 || before[1] != 3 {
		t.Fatal("want three mounted invoices and reservations for the fixture projects before denied create")
	}
	readOnlyIntent := map[string]string{"external_order_id": "read-scope-no-write", "trade_type": "usdt.bep20", "money": "12.30", "fiat": "USD"}
	deniedCreate, _ := c.request("POST", buyerOrigin, merchantPath, readOnlyIntent, readOnly, 401)
	assertDenial(deniedCreate, "credential_authentication_failed")
	if after := orderAndReservationCounts(); after != before {
		t.Fatalf("read-only create changed orders or reservations: before %v after %v", before, after)
	}

	// Neither kind of credential grants the other authority.
	merchantOnly := runtimeClient{t: t, server: c.server}
	deniedOwner, _ := merchantOnly.request("GET", ownerOrigin, projectPaths[1]+"/credentials", nil, readOnly, 403)
	assertDenial(deniedOwner, "auth.session_expired")
	deniedBearer, _ := c.request("GET", buyerOrigin, ownReadPath, nil, c.ownerCookie.Value, 401)
	assertDenial(deniedBearer, "credential_authentication_failed")

	readAWire, _ := c.requestJSON("POST", ownerOrigin, projectPaths[0]+"/credentials",
		map[string]any{"label": "Connection read A", "scopes": []string{"orders:read"}}, "", 201)
	readOnlyA := field(t, decode(t, readAWire), "secret")
	createBWire, _ := c.requestJSON("POST", ownerOrigin, projectPaths[1]+"/credentials",
		map[string]any{"label": "Connection create B", "scopes": []string{"orders:create"}}, "", 201)
	createOnlyB := field(t, decode(t, createBWire), "secret")

	connectionBefore := orderAndReservationCounts()
	c.expectMerchantConnection(ctx, readOnlyA, projectIDs[0], http.StatusOK)
	c.expectMerchantConnection(ctx, readOnly, projectIDs[1], http.StatusOK)
	c.expectMerchantConnection(ctx, readOnlyA, projectIDs[1], http.StatusNotFound)
	c.expectMerchantConnection(ctx, readOnly, projectIDs[0], http.StatusNotFound)
	c.expectMerchantConnection(ctx, createOnlyB, projectIDs[1], http.StatusNotFound)
	c.expectMerchantConnection(ctx, "", projectIDs[1], http.StatusNotFound)

	c.request("DELETE", ownerOrigin, projectPaths[1]+"/credentials/"+readCredentialID, nil, "", 200)
	c.expectMerchantConnection(ctx, readOnly, projectIDs[1], http.StatusNotFound)
	c.expectMerchantConnection(ctx, readOnlyA, projectIDs[0], http.StatusOK)
	if after := orderAndReservationCounts(); after != connectionBefore {
		t.Fatal("merchant connection proof changed orders or reservations")
	}

	revokedRead, _ := c.request("GET", buyerOrigin, ownReadPath, nil, readOnly, 401)
	assertDenial(revokedRead, "credential_authentication_failed")
	c.request("GET", buyerOrigin, ownReadPath, nil, tokens[1], 200)

	c.server.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(runtimeDSN)
	c = start(db)
	chainReady.Store(false)
	intent["external_order_id"] = "demo-42"
	out, _ = c.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 200)
	replay := decode(t, out)
	if !reflect.DeepEqual(a.Data, replay.Data) {
		t.Fatal("restart or RPC hold changed the original order response")
	}
}

func assertCompatibleCheckout(t *testing.T, client runtimeClient, page []byte, method string) {
	t.Helper()
	checkoutAsset := regexp.MustCompile(`src="(/pay/checkout-assets/([0-9a-f]{64})/checkout\.mjs)"`)
	matches := checkoutAsset.FindAllSubmatch(page, -1)
	if len(matches) != 1 || !bytes.Contains(page, []byte(`data-checkout-ui="compatible-v1"`)) ||
		!bytes.Contains(page, []byte(`&#34;trade_type&#34;:&#34;`+method+`&#34;`)) {
		t.Fatalf("checkout did not pin its browser client and saved %s method", method)
	}
	served, _ := client.request("GET", buyerOrigin, string(matches[0][1]), nil, "", 200)
	if bytes.Count(served, []byte("/qr.mjs")) != 1 || fmt.Sprintf("%x", sha256.Sum256(served)) != string(matches[0][2]) {
		t.Fatal("mounted checkout script has wrong digest or lacks its local QR module")
	}
}
