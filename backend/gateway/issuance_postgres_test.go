package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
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
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"golang.org/x/crypto/bcrypt"
)

// Uses a fresh database owned by huetix_migrate and a separate application
// login, both on a disposable PostgreSQL in a loopback-only container.
func prepareWorkspaceIssuanceDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("HUETIX_ISSUANCE_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated Workspace issuance PostgreSQL")
	}
	nets, err := net.Interfaces()
	u, uriErr := url.Parse(dsn)
	if err != nil || len(nets) != 1 || nets[0].Flags&net.FlagLoopback == 0 ||
		uriErr != nil || u.Host != "127.0.0.1" || u.Path != "/huetix_issuance_fixture" ||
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
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(0)
		return db
	}
	migrate, runtime := open("huetix_migrate"), open("huetix_runtime")
	legacy, err := runtime.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := networksettings.MayIssue(ctx, legacy, "bsc", "usdt.bep20")
	legacy.Rollback()
	if err != nil || !allowed {
		t.Fatal("legacy deployment without preferences lost issuance")
	}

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
	return migrate, runtime
}

func TestWorkspaceIssuanceMountedPostgres(t *testing.T) {
	migrate, runtime := prepareWorkspaceIssuanceDB(t)
	ctx := t.Context()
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
	auth, err := owner.New(runtime, owner.Config{Origin: ownerOrigin, CheckoutOrigin: checkoutOrigin, Username: operator, PasswordHash: string(pw),
		EnablePayments: true, Sources: &owner.NetworkSources{Key: make([]byte, 32), IssuanceObservation: testIssueObservation}})
	if err != nil {
		t.Fatal(err)
	}
	store := &orderstore.Store{DB: runtime, CheckoutOrigin: checkoutOrigin, Ready: func(context.Context, string) (bool, error) { return true, nil }}
	bscStore, err := bscsettings.New(runtime, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = bscStore.Seed(ctx, "https://fixture.rpc.org"); err != nil {
		t.Fatal(err)
	}
	bsc, err := bscStore.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gen := bscGeneration{generation: bsc.Generation}
	store.SelectBSC = func() (orderstore.BSCReadiness, orderstore.IssueCheck) {
		return store.Ready, gen.check("usdt.bep20")
	}
	store.Quote = func(context.Context) (orderstore.Quote, error) {
		return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "fixture-usdt", ObservedAt: time.Now().UTC()}, nil
	}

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
	const issuance = "/api/admin/workspace/issuance"
	readBSC := gin.H{"network": "bsc", "action": "read"}
	call(ownerOrigin, issuance, http.MethodPost, readBSC, 403, "")

	login := call(ownerOrigin, "/api/auth/login", http.MethodPost, gin.H{"username": operator, "password": pass}, 200, "")
	cookie = login.Result().Cookies()[0]
	csrf = data(login)["csrf_token"].(string)
	if initial := data(call(ownerOrigin, issuance, http.MethodPost, readBSC, 200, "")); initial["revision"] != float64(0) ||
		initial["cursor"] != float64(101) || initial["tip"] != float64(102) || initial["checked_at"] == nil ||
		initial["webhooks"] != "unknown" {
		t.Fatalf("unexpected source observation %#v", initial)
	}

	base := "/api/admin/workspace/projects/" + project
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
	// Create an ordinary v1 order through the same allocation check.
	ordinary := gin.H{"version": "v1", "id": key, "token": token, "external_order_id": "ordinary-before", "amount": "12.00", "confirm": true}
	v1 := data(call(ownerOrigin, base+"/sdk-create", http.MethodPost, ordinary, 200, ""))
	if v1["created"] != true {
		t.Fatal("expected ordinary issuance before switch")
	}
	off := gin.H{"network": "bsc", "action": "save", "revision": 0,
		"enabled": gin.H{"usdt.bep20": false, "usdc.bep20": true, "bsc.bnb": true}}
	wrong := gin.H{"network": "bsc", "action": "save", "revision": 0, "enabled": gin.H{"usdt.bep20": false}}
	call(ownerOrigin, issuance, http.MethodPost, wrong, 400, "")
	call(checkoutOrigin, issuance, http.MethodPost, off, 403, "")
	csrfValue := csrf
	csrf = ""
	call(ownerOrigin, issuance, http.MethodPost, off, 403, "")
	csrf = csrfValue

	// A transaction holding the absent policy's default TRUE must complete
	// before the first settings writer can publish FALSE. The scope makes a
	// disjoint network independent.
	guard, err := runtime.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Rollback()
	enabled, err := networksettings.MayIssue(ctx, guard, "bsc", "usdt.bep20")
	if err != nil || !enabled {
		t.Fatal("first issue did not see defaults")
	}
	waitCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	waiter, err := runtime.BeginTx(waitCtx, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_, err = networksettings.SaveIssuance(waitCtx, waiter, "bsc", 0, map[string]bool{"usdt.bep20": false, "usdc.bep20": true, "bsc.bnb": true})
	waiter.Rollback()
	cancel()
	if !errors.Is(err, networksettings.ErrUnavailable) {
		t.Fatal("first save passed an unfinished issue transaction")
	}
	if err = guard.Commit(); err != nil {
		t.Fatal(err)
	}
	// Concurrent saves based on revision zero produce a single winner.
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for range 2 {
		wg.Go(func() {
			raw, _ := json.Marshal(off)
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, ownerOrigin+issuance, bytes.NewReader(raw))
			request.Header.Set("Origin", ownerOrigin)
			request.Header.Set("X-Huetix-CSRF", csrf)
			request.Header.Set("Content-Type", "application/json")
			request.AddCookie(cookie)
			w := httptest.NewRecorder()
			route.ServeHTTP(w, request)
			results <- w.Code
		})
	}
	wg.Wait()
	a, b := <-results, <-results
	if a != 200 || b != 409 {
		if a != 409 || b != 200 {
			t.Fatalf("first writes returned %d and %d", a, b)
		}
	}
	currentIssue := data(call(ownerOrigin, issuance, http.MethodPost, readBSC, 200, ""))
	if currentIssue["revision"] != float64(1) || currentIssue["enabled"].(map[string]any)["usdt.bep20"] != false {
		t.Fatalf("switch did not persist: %#v", currentIssue)
	}
	if replay := data(call(ownerOrigin, base+"/sdk-create", http.MethodPost, probe, 200, "")); replay["created"] != false ||
		replay["trade_id"] != issued["trade_id"] || replay["rate"] != "150" {
		t.Fatal("manual replay changed or vanished")
	}
	if replay := data(call(ownerOrigin, base+"/sdk-create", http.MethodPost, ordinary, 200, "")); replay["created"] != false ||
		replay["trade_id"] != v1["trade_id"] {
		t.Fatal("ordinary replay changed or vanished")
	}
	probe["external_order_id"] = "manual-after"
	ordinary["external_order_id"] = "ordinary-after"
	call(ownerOrigin, base+"/sdk-create", http.MethodPost, probe, 503, "")
	call(ownerOrigin, base+"/sdk-create", http.MethodPost, ordinary, 503, "")
	var count int
	if runtime.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.orders WHERE project_id=$1", project).Scan(&count) != nil || count != 2 {
		t.Fatal("a disabled path persisted an unexpected order")
	}

	for network, methods := range map[string][]string{"ton": {"usdt.ton", "ton.gram"},
		"tron": {"usdt.trc20", "tron.trx"}, "ethereum": {"usdt.erc20", "usdc.erc20", "ethereum.eth"}} {
		matrix := make(map[string]bool, len(methods))
		for i, method := range methods {
			matrix[method] = i != 0
		}
		updated := data(call(ownerOrigin, issuance, http.MethodPost, gin.H{"network": network, "action": "save", "revision": 0, "enabled": matrix}, 200, ""))
		if updated["revision"] != float64(1) || updated["cursor"] != nil || updated["tip"] != nil || updated["checked_at"] != nil {
			t.Fatalf("unexpected source data for %s", network)
		}
		tx, err := runtime.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for method, want := range matrix {
			got, err := networksettings.MayIssue(ctx, tx, network, method)
			if err != nil || got != want {
				tx.Rollback()
				t.Fatalf("policy did not select %s", method)
			}
		}
		tx.Rollback()
	}
	// Read the same installation endpoints as the overview and the project
	// statistics screen with the stock application role and owner session.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	rangeBody := gin.H{"from": today.AddDate(0, 0, -6).Format(time.DateOnly), "to": today.AddDate(0, 0, 1).Format(time.DateOnly), "live": true}
	for _, scope := range []string{"", project} {
		if scope != "" {
			rangeBody["project"] = scope
		}
		overview := data(call(ownerOrigin, "/api/admin/workspace/overview", http.MethodPost, rangeBody, 200, ""))
		projects, ok := overview["projects"].([]any)
		if !ok || len(projects) != 1 || projects[0].(map[string]any)["project_id"] != project {
			t.Fatal("overview report lost the installation project scope")
		}
		activity := data(call(ownerOrigin, "/api/admin/workspace/overview-activity", http.MethodGet, nil, 200, ""))
		if activity["waiting"] != "1" || activity["last_paid"] != nil {
			t.Fatal("wrong pending or confirmed projection")
		}
	}
	rangeBody["project"] = foreign
	call(ownerOrigin, "/api/admin/workspace/overview", http.MethodPost, rangeBody, 503, "")
	rangeBody["project"] = "unknown"
	call(ownerOrigin, "/api/admin/workspace/overview", http.MethodPost, rangeBody, 400, "")

	// A key rotation affects the next order, not an existing invoice.
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
 VALUES($1,3,'https://sink.example.org/current','synthetic-workspace-sdk-third-signing-key')`, project)
	exec(`UPDATE huetix_m0.projects SET callback_version=3 WHERE id=$1`, project)
	enable := gin.H{"network": "bsc", "action": "save", "revision": 1, "enabled": gin.H{"usdt.bep20": true, "usdc.bep20": true, "bsc.bnb": true}}
	call(ownerOrigin, issuance, http.MethodPost, enable, 200, "")
	ordinary["external_order_id"] = "ordinary-rotated"
	fresh := data(call(ownerOrigin, base+"/sdk-create", http.MethodPost, ordinary, 200, ""))
	for version, trade := range map[int]any{2: v1["trade_id"], 3: fresh["trade_id"]} {
		var saved int
		if err := migrate.QueryRowContext(ctx, `SELECT callback_version FROM huetix_m0.orders WHERE project_id=$1 AND trade_id=$2`, project, trade).Scan(&saved); err != nil || saved != version {
			t.Fatalf("frozen callback version %d: %v", saved, err)
		}
	}

}

func testIssueObservation(network string) owner.IssuanceObservation {
	if network != "bsc" {
		return owner.IssuanceObservation{}
	}
	cursor, tip := uint64(101), uint64(102)
	checked := time.Now().UTC()
	return owner.IssuanceObservation{Cursor: &cursor, Tip: &tip, CheckedAt: &checked}
}
