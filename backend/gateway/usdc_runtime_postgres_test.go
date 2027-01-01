package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
	"golang.org/x/crypto/bcrypt"
)

func TestUSDCRuntimeProfileOff(t *testing.T) {
	c, err := ParseUSDCRuntime("", "", "")
	if err != nil || c.Schema || c.Issuance || c.Preview || len(USDCRuntimeMigrations(c.Schema)) != 7 {
		t.Fatal(c, err)
	}
	if _, err := ParseUSDCRuntime("", "1", ""); err == nil {
		t.Fatal("issuance without paired schema accepted")
	}
	if _, err := ParseUSDCRuntime("0", "", "secret-path"); err == nil {
		t.Fatal("source without explicit schema accepted")
	}
	a, b := Migrations(), USDCRuntimeMigrations(true)
	if len(a) != 7 || len(b) != 9 || b[7].Name != "bsc-usdc" || b[8].Name != "bsc-usdc-issuance" {
		t.Fatal("not a paired append")
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("old migration %d changed", i+1)
		}
	}
}

// newUSDCFixtureRuntimeDB admits only a new tagged loopback database, never
// a development server. Every native test receives a separate fresh instance.
func newUSDCFixtureRuntimeDB(t *testing.T, ctx context.Context, schema18 ...bool) *sql.DB {
	t.Helper()
	md, rd := os.Getenv("HUETIX_USDC_RUNTIME_MIGRATION_DSN"), os.Getenv("HUETIX_USDC_RUNTIME_DSN")
	if md == "" || rd == "" {
		t.Skip("isolated PG18.6 runtime fixture not configured")
	}
	murl, e := url.Parse(md)
	if e != nil {
		t.Fatal("invalid fixture DSN")
	}
	rurl, e := url.Parse(rd)
	if e != nil {
		t.Fatal("invalid fixture DSN")
	}
	if murl.User == nil || rurl.User == nil || murl.User.String() != "usdc_fixture_migration" || rurl.User.String() != "usdc_fixture_runtime" ||
		murl.Hostname() != "127.0.0.1" || murl.Host != rurl.Host || murl.Path != "/huetix_usdc_disposable" || rurl.Path != murl.Path ||
		murl.RawQuery != "sslmode=disable" || rurl.RawQuery != murl.RawQuery {
		t.Fatal("only marked isolated fixture roles")
	}
	mig, e := database.Open(ctx, md)
	if e != nil {
		t.Fatal(e)
	}
	defer mig.Close()
	var clean bool
	e = mig.QueryRowContext(ctx, `SELECT current_database()='huetix_usdc_disposable' AND current_user='usdc_fixture_migration'
	    AND current_setting('server_version_num')::integer=180006 AND to_regnamespace('huetix_m0') IS NULL
	    AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:bsc-usdc'`).Scan(&clean)
	if e != nil || !clean {
		t.Fatal("not virgin marked PG", e)
	}
	steps := USDCRuntimeMigrations(true)
	if len(schema18) == 1 && schema18[0] {
		steps = append(EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true), USDCPreviewDebtMigration())
		if len(steps) != 18 {
			t.Fatal("fixture requires the exact schema18 profile")
		}
	}
	if e = database.Migrate(ctx, mig, "usdc_fixture_runtime", steps); e != nil {
		t.Fatal(e)
	}
	db, e := database.Open(ctx, rd)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = db.Close() })
	if e = database.CheckRuntime(ctx, db, steps); e != nil {
		t.Fatal(e)
	}
	if database.CheckRuntime(ctx, db, USDCRuntimeMigrations(false)) == nil {
		t.Fatal("7-step writer accepted 9-step PG")
	}

	return db
}

type mountedUSDCShop interface {
	delivery.Sender
	Enroll(context.Context, []byte) error
	Observe(context.Context, string, []byte, int, int) error
	EnrollLegacy(context.Context, string, []byte) error
	SendLegacy(context.Context, delivery.Message) delivery.Result
	ObserveLegacy(context.Context, string, delivery.Message) error
}

type newMountedUSDCShop func(*testing.T, context.Context, string, string, string, string) mountedUSDCShop

func TestDisposableUSDCMountedRuntime(t *testing.T) {
	testDisposableUSDCMountedRuntime(t, nil)
}

func testDisposableUSDCMountedRuntime(t *testing.T, mountShop newMountedUSDCShop) {
	t.Helper()
	testDisposableUSDCMountedRuntimeMode(t, mountShop, false)
}

func testDisposableUSDCMountedRuntimeMode(t *testing.T, mountShop newMountedUSDCShop, processPauseProbe bool) {
	testDisposableUSDCMountedDelivery(t, mountShop, processPauseProbe, deliverLegacyEnrollmentFixtures)
}

type usdcPreviewFixture uint8

const (
	usdcPreviewSyntheticBudget usdcPreviewFixture = iota + 1
	usdcPreviewMountedSchema18
	usdcRecoveryProcessPause
	usdcLegacyCallbackHandoff
)

func testDisposableUSDCMountedDelivery(t *testing.T, mountShop newMountedUSDCShop, processPauseProbe bool,
	deliverLegacy func(*testing.T, context.Context, *sql.DB, [2]*legacyEnrollmentFixture), probe ...usdcPreviewFixture) {
	t.Helper()
	handoff := len(probe) == 1 && probe[0] == usdcLegacyCallbackHandoff
	if handoff && (mountShop == nil || deliverLegacy == nil || processPauseProbe) {
		t.Fatal("legacy callback handoff requires the mounted delivery path")
	}
	if processPauseProbe && mountShop == nil {
		t.Fatal("process pause requires both mounted merchant fixtures")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 38*time.Second)
	defer cancel()
	var recovery *usdcRecoveryPairFixture
	mounted18 := len(probe) == 1 && probe[0] == usdcPreviewMountedSchema18
	db := newUSDCFixtureRuntimeDB(t, ctx, mounted18)

	world := usdcRuntimeWorld{now: uint64(time.Now().Unix()), head: 100, mixedReceipt: !processPauseProbe}
	var burst atomic.Pointer[usdcPreviewBudget]
	rpc := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
		if scoped := burst.Load(); scoped != nil {
			scoped.serve(&world, out, req)
			return
		}
		world.serve(out, req)
	}))
	defer rpc.Close()
	w, e := NewWorkers(db, "")
	if e != nil {
		t.Fatal(e)
	}
	var quotePause atomic.Pointer[usdcQuotePause]
	var quoteCalls atomic.Int32
	fixtureQuote := func(quoteCtx context.Context) (usdcstore.Quote, error) {
		quoteCalls.Add(1)
		if pause := quotePause.Load(); pause != nil {
			close(pause.entered)
			select {
			case <-pause.release:
			case <-quoteCtx.Done():
				return usdcstore.Quote{}, quoteCtx.Err()
			}
		}
		return usdcstore.Quote{RateUSDPerUSDC: "0.8", SourceVersion: "fixture-actual-usdc", ObservedAt: time.Now()}, nil
	}
	var source *scanner.HTTP
	if mounted18 {
		dir := t.TempDir()
		sourceFile := filepath.Join(dir, "fixture-source")
		if e = os.WriteFile(sourceFile, []byte(rpc.URL), 0600); e != nil {
			t.Fatal(e)
		}
		if e = w.ConfigureUSDC(USDCRuntimeConfig{Schema: true, Preview: true, PreviewDebt: true, SourceFile: sourceFile}); e != nil {
			t.Fatal("configured mounted ON:", e)
		}
		// Only pricing/merchant admission are fixtures, as in the existing
		// test. Real preview and debt flags come from ConfigureUSDC.
		w.usdc.quote, w.usdc.approvals = fixtureQuote, make(usdcReceiverApprovals)
		source = w.usdc.source
	} else {
		source, e = scanner.NewHTTP(rpc.URL, 512)
		if e != nil {
			t.Fatal(e)
		}
		w.usdc = &usdcRuntime{db: db, approvals: make(usdcReceiverApprovals)}
		if e = w.configureUSDCSource(source, true, fixtureQuote); e != nil {
			t.Fatal(e)
		}
	}
	defer source.Close()
	pw, e := bcrypt.GenerateFromPassword([]byte("local fixture password"), bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	const ownerURL = "https://owner.example.test"
	const buyerURL = "https://buyer.example.test"
	c := HTTPConfig{OwnerOrigin: ownerURL, CheckoutOrigin: buyerURL, Username: "fixture-owner", PasswordHash: string(pw), OwnerAssets: fstest.MapFS{
		"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
		"assets/owner-cookie-testHash01.js": {Data: []byte("/* local fixture */")},
	}}
	payments := w.Payments()
	if mountShop != nil {
		configureLegacyEnrollmentFixture(&payments)
	}
	handler, e := NewHTTP(db, c, payments)
	if e != nil {
		t.Fatal(e)
	}
	web := httptest.NewTLSServer(handler)
	defer web.Close()
	var cookie *http.Cookie
	var csrf string
	call := func(origin, verb, path string, fields any, token string, want int) (map[string]any, string) {
		t.Helper()
		payload, _ := json.Marshal(fields)
		var body io.Reader
		if fields != nil {
			body = bytes.NewReader(payload)
		}
		req, e := http.NewRequestWithContext(ctx, verb, web.URL+path, body)
		if e != nil {
			t.Fatal(e)
		}
		req.Host = strings.TrimPrefix(origin, "https://")
		req.Header.Set("Origin", origin)
		if fields != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if origin == ownerURL && cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, e := web.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s got %d want %d: %s", verb, path, resp.StatusCode, want, raw)
		}
		if path == "/api/auth/login" && len(resp.Cookies()) == 1 {
			cookie = resp.Cookies()[0]
		}
		var out map[string]any
		if json.Unmarshal(raw, &out) != nil {
			return nil, string(raw)
		}
		return out, string(raw)
	}
	data := func(out map[string]any) map[string]any {
		t.Helper()
		d, ok := out["data"].(map[string]any)
		if !ok {
			t.Fatal("expected data", out)
		}
		return d
	}
	str := func(m map[string]any, k string) string {
		t.Helper()
		s, ok := m[k].(string)
		if !ok || s == "" {
			t.Fatal("missing "+k, m)
		}
		return s
	}
	out, _ := call(ownerURL, "POST", "/api/auth/login", map[string]string{"username": "fixture-owner", "password": "local fixture password"}, "", 200)
	csrf = str(data(out), "csrf_token")
	addr := []string{"0x" + strings.Repeat("a", 40), "0x" + strings.Repeat("b", 40)}
	var projects, bearer, refs [2]string
	var shops [2]mountedUSDCShop
	var legacyEnrollments [2]*legacyEnrollmentFixture
	var pausedOld []usdcPauseLegacyRetry
	for j := range projects {
		arm := string(rune('a' + j))
		out, _ = call(ownerURL, "POST", "/api/admin/projects", map[string]string{"name": "fixture-" + arm}, "", 201)
		project := str(data(out), "project_id")
		projects[j] = project
		path := "/api/admin/projects/" + project
		call(ownerURL, "PUT", path+"/address", map[string]string{"address": addr[j]}, "", 200)
		dest := "https://usdc-shop-" + arm + ".example.org/receiver"
		key := "fixture-ordinary-callback-" + arm
		call(ownerURL, "POST", path+"/callback", map[string]string{"destination": dest, "signing_key": key, "ton_contract": "epusdt-ton-memo-v1"}, "", 200)
		got, _ := call(ownerURL, "POST", path+"/credentials", map[string]string{"label": "fixture payment credential"}, "", 201)
		bearer[j] = str(data(got), "secret")
		var legacy *legacyEnrollmentFixture
		if mountShop != nil {
			shops[j] = mountShop(t, ctx, arm, project, key, dest)
			legacy = newLegacyEnrollmentFixture(t, ctx, db, call, ownerURL, buyerURL, project, bearer[j], addr[j], dest, arm)
			legacy.shop = shops[j]
			legacyEnrollments[j] = legacy
			legacy.issue(t, ctx, false)
		}
		enabled := map[string]any{"enabled": true, "callback_contract": usdcstore.CallbackProfile}
		out, _ = call(ownerURL, "POST", path+"/usdc", enabled, "", 409)
		if out["error"].(map[string]any)["code"] != "usdc_receiver_not_qualified" {
			t.Fatal(out)
		}
		sum := sha256.Sum256([]byte(key))
		w.usdc.approvals[usdcReceiverKey{project, dest, hex.EncodeToString(sum[:])}] = struct{}{}
		call(ownerURL, "POST", path+"/usdc", enabled, "", 200)
		var matching int
		e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.callback_versions WHERE project_id=$1
		  AND destination=$2 AND signing_key=$3 AND ton_profile='epusdt-ton-memo-v1'`, project, dest, key).Scan(&matching)
		if e != nil || matching != 2 {
			t.Fatal("callback opt-in rewrote URL/key or TON profile", matching, e)
		}
		if legacy != nil {
			legacy.issue(t, ctx, true)
		}
	}
	if processPauseProbe {
		pausedOld = primeUSDCProcessPauseLegacy(t, ctx, db, legacyEnrollments)
	} else if mountShop != nil {
		deliverLegacy(t, ctx, db, legacyEnrollments)
	}
	if world.logReads.Load() != 0 {
		t.Fatal("enrollment falsely counted as observed receipt range")
	}
	if handoff {
		// Return through normal defers to shut down V9 HTTP and RPC. The
		// merchant listeners and their independent stores belong to t.Cleanup.
		return
	}
	world.set(101, "", "")
	if moved, e := w.usdc.observation.Step(ctx); e != nil || !moved {
		t.Fatal("USDC qualified range", moved, e)
	}

	// Seed one genuine legacy USDT invoice through stock orderstore without
	// turning this fixture into a live USDT FX or RPC test.
	legacy := orderstore.Store{DB: db, CheckoutOrigin: buyerURL, Ready: func(context.Context, string) (bool, error) { return true, nil },
		Quote: func(context.Context) (orderstore.Quote, error) {
			return orderstore.Quote{RateUSDPerUSDT: "0.8", SourceVersion: "old-fixture", ObservedAt: time.Now()}, nil
		}}
	for _, a := range addr {
		if _, e = db.ExecContext(ctx, "UPDATE huetix_m0.recipients SET start_height=100 WHERE address=$1", a); e != nil {
			t.Fatal(e)
		}
		if _, e = db.ExecContext(ctx, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
			VALUES($1,100,$2,true) ON CONFLICT(recipient) DO NOTHING`, a, "0x"+strings.Repeat("a", 64)); e != nil {
			t.Fatal(e)
		}
	}
	old, _, e := legacy.Create(ctx, projects[0], orderstore.Intent{ExternalOrderID: "existing-usdt", PriceUSD: "10"})
	if e != nil {
		t.Fatal(e)
	}
	for j, project := range projects {
		path := "/api/admin/projects/" + project
		snapshot, _ := call(ownerURL, "GET", path+"/usdc", nil, "", 200)
		if data(snapshot)["receiving_ready"] != true {
			t.Fatal(snapshot)
		}
		if j == 0 {
			out, _ = call(ownerURL, "POST", path+"/payments", map[string]string{"external_order_id": "mounted-shared", "amount": "10", "trade_type": "usdc.bep20"}, "", 201)
		} else {
			out, _ = call(buyerURL, "POST", "/api/merchant/v1/order", map[string]string{"external_order_id": "mounted-shared", "money": "10", "fiat": "USD", "trade_type": "usdc.bep20"}, bearer[j], 201)
		}
		refs[j] = str(data(out), "trade_id")
		if data(out)["amount_raw"] != "12500000000000000000" || data(out)["address"] != addr[j] {
			t.Fatal(out)
		}
		if shops[j] != nil {
			var pinned bool
			e = db.QueryRowContext(ctx, `SELECT callback_version=2 AND status='waiting'
				FROM huetix_m0.orders WHERE (project_id,trade_id)=($1,$2)`, project, refs[j]).Scan(&pinned)
			wire, encodeErr := json.Marshal(data(out))
			if e != nil || !pinned || encodeErr != nil {
				t.Fatal("issued callback version did not match the merchant fixture", e, encodeErr)
			}
			if e := shops[j].Enroll(ctx, wire); e != nil {
				t.Fatal("merchant could not enroll immutable issuance wire", e)
			}
		}
		_, page := call(buyerURL, "GET", "/pay/checkout/"+refs[j], nil, "", 200)
		if !strings.Contains(page, `&#34;trade_type&#34;:&#34;usdc.bep20&#34;`) {
			t.Fatal("checkout did not bind the saved USDC method")
		}
		info, _ := call(buyerURL, "POST", "/api/v1/pay/info", map[string]string{"trade_id": refs[j]}, "", 200)
		if data(info)["trade_type"] != "usdc.bep20" || data(info)["actual_amount_raw"] != "12500000000000000000" {
			t.Fatal(info)
		}
	}
	if mounted18 {
		read := func(trade string) map[string]any {
			out, _ := call(buyerURL, "POST", "/api/v1/pay/info", map[string]string{"trade_id": trade}, "", 200)
			return data(out)
		}
		exerciseUSDCSchema18Mounted(t, ctx, w.usdc, &world, addr, refs, read)
		return
	}
	if len(probe) == 1 && probe[0] == usdcPreviewSyntheticBudget {
		issue := func(i int) (string, string) {
			out, _ := call(ownerURL, "POST", "/api/admin/projects/"+projects[0]+"/payments",
				map[string]string{"external_order_id": usdcBudgetExternal(i), "amount": strconv.Itoa(11 + i), "trade_type": "usdc.bep20"}, "", 201)
			return usdcPreviewBudgetInvoice(data(out))
		}
		read := func(trade string) map[string]any {
			out, _ := call(buyerURL, "POST", "/api/v1/pay/info", map[string]string{"trade_id": trade}, "", 200)
			return data(out)
		}
		exerciseUSDCPreviewSettlementBudget(t, ctx, w.usdc, &world, &burst, addr[0], issue, read, refs[1])
		return
	}
	if !processPauseProbe && mountShop == nil {
		// Exercise the actual mounted endpoint and A/B saved orders, not
		// a frontend override. Only the synthetic source has seen height 102;
		// the settlement worker still holds finalized height 101.
		var issued time.Time
		if err := db.QueryRowContext(ctx, `SELECT max(created_at) FROM huetix_m0.orders WHERE trade_id IN($1,$2)`, refs[0], refs[1]).Scan(&issued); err != nil {
			t.Fatal(err)
		}
		if w.usdc.preview != nil {
			t.Fatal("preview made active by default")
		}
		w.usdc.enablePreview()
		world.previewFinalized.Store(101)
		// Move only the isolated B fixture behind. A is healthy and
		// has an actionable candidate; B catch-up gets the entire
		// shared source budget nonetheless.
		olderHash := fmt.Sprintf("0x%064x", 1100)
		if _, err := db.ExecContext(ctx, `UPDATE huetix_m0.usdc_scan_cursors SET height=100,block_hash=$1,block_time=$2 WHERE recipient=$3`,
			olderHash, world.now, addr[1]); err != nil {
			t.Fatal(err)
		}
		nRPC := world.totalReads.Load()
		if err := w.usdc.previewPass(ctx); err != nil || world.totalReads.Load() != nRPC {
			t.Fatal("preview contended with durable catch-up", err)
		}
		if moved, err := w.usdc.observation.Step(ctx); err != nil || !moved {
			t.Fatal("B could not catch up", moved, err)
		}
		world.setTimed(102, addr[0], "12500000000000000000", uint64(issued.Unix()))
		nRPC = world.totalReads.Load()
		if err := w.usdc.previewPass(ctx); err != nil || world.totalReads.Load()-nRPC != 6 {
			t.Fatal("bounded USDC preview did not resume at the checked head", world.totalReads.Load()-nRPC, err)
		}
		n := world.logReads.Load()
		for i, ref := range refs {
			info, _ := call(buyerURL, "POST", "/api/v1/pay/info", map[string]string{"trade_id": ref}, "", 200)
			wire := data(info)
			if wire["status"] != float64(1) || (wire["confirmation_state"] == "confirming") != (i == 0) || wire["actual_amount_raw"] != "12500000000000000000" || wire["token"] != addr[i] || world.logReads.Load() != n {
				t.Fatal("buyer hint crossed tenant, changed invoice, or hit RPC", i, wire)
			}
		}
		var credits int
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id IN($1,$2))+(SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id IN($1,$2))+(SELECT count(*) FROM huetix_m0.usdc_inbox)`, refs[0], refs[1]).Scan(&credits); err != nil || credits != 0 {
			t.Fatal("USDC preview changed money", credits, err)
		}
		w.usdc.preview.Clear()
		world.previewFinalized.Store(0)
		world.set(101, "", "")
		t.Log("stock buyer API, zero preview calls during shared catch-up; afterward: A confirming (status 1), B waiting; no credits, callbacks, inbox writes, or buyer-triggered RPC")
	}
	call(ownerURL, "GET", "/api/admin/projects/"+projects[0]+"/orders/"+refs[1], nil, "", 404)
	_, oldPage := call(buyerURL, "GET", "/pay/checkout/"+old.TradeID, nil, "", 200)
	if !strings.Contains(oldPage, `&#34;trade_type&#34;:&#34;usdt.bep20&#34;`) {
		t.Fatal("existing checkout did not bind the saved USDT method")
	}
	call(buyerURL, "POST", "/api/merchant/v1/order", map[string]string{"external_order_id": "existing-usdt", "money": "10", "fiat": "USD", "trade_type": "usdc.bep20"}, bearer[0], 409)
	call(buyerURL, "POST", "/api/merchant/v1/order", map[string]string{"external_order_id": "mounted-shared", "money": "10", "fiat": "USD", "trade_type": "usdt.bep20"}, bearer[0], 409)
	pathA := "/api/admin/projects/" + projects[0]
	issuer := w.usdc.dispatch(buyerURL).Issuer
	auth := func(_ context.Context, tx *sql.Tx, id string) error {
		if tx == nil || id != projects[0] {
			return orderstore.ErrInvalid
		}
		return nil
	}
	countAllocation := func(t *testing.T) [2]int {
		t.Helper()
		var total [2]int
		if err := db.QueryRowContext(ctx, `SELECT
		 (SELECT count(*) FROM huetix_m0.orders WHERE method=$1),
		 (SELECT count(*) FROM huetix_m0.amount_reservations WHERE token_contract=$2)`,
			usdcstore.Method, usdcstore.Contract).Scan(&total[0], &total[1]); err != nil {
			t.Fatal(err)
		}
		return total
	}
	sourceDown := func(t *testing.T) {
		t.Helper()
		world.offline.Store(true)
		if _, err := w.usdc.observation.Step(ctx); err == nil {
			t.Fatal("503 did not invalidate the USDC readiness view")
		}
		if ready, err := w.usdc.ready(ctx, addr[0]); err != nil || ready {
			t.Fatal("unhealthy source retained issuance readiness", ready, err)
		}
	}
	sourceBack := func(t *testing.T) {
		t.Helper()
		world.offline.Store(false)
		if advanced, err := w.usdc.observation.Step(ctx); err != nil || advanced {
			t.Fatal("expected healthy requalification of the same finalized anchor", advanced, err)
		}
		if ready, err := w.usdc.ready(ctx, addr[0]); err != nil || !ready {
			t.Fatal("recovered source did not establish fresh readiness", ready, err)
		}
	}
	blockedQuote := func(t *testing.T, ref string, transition func(*testing.T)) {
		t.Helper()
		want := countAllocation(t)
		pause := &usdcQuotePause{entered: make(chan struct{}), release: make(chan struct{})}
		quotePause.Store(pause)
		defer quotePause.Store(nil)
		attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, _, err := issuer.CreateAuthorized(attempt, projects[0], orderstore.Intent{ExternalOrderID: ref, PriceUSD: "10"}, auth)
			result <- err
		}()
		select {
		case <-pause.entered:
		case <-attempt.Done():
			t.Fatal("known-ready issuance did not reach the external quote")
		}
		transition(t)
		close(pause.release)
		select {
		case err := <-result:
			if !errors.Is(err, orderstore.ErrPaymentNotReady) {
				t.Fatalf("new invoice admitted without its original live scope: %v", err)
			}
		case <-attempt.Done():
			t.Fatal("issuance did not resolve after quote returned")
		}
		if got := countAllocation(t); got != want {
			t.Fatalf("rejected quote changed order/reservation counts: got %v, wanted %v", got, want)
		}
	}
	replayWhileUnready := func(t *testing.T) {
		t.Helper()
		n := quoteCalls.Load()
		replay, _ := call(ownerURL, "POST", pathA+"/payments", map[string]string{"external_order_id": "mounted-shared", "amount": "10", "trade_type": usdcstore.Method}, "", 200)
		if data(replay)["trade_id"] != refs[0] || data(replay)["amount_raw"] != "12500000000000000000" || quoteCalls.Load() != n {
			t.Fatal("old intent depended on new issuance readiness or a new quote")
		}
	}
	if processPauseProbe {

		// Process-level pause only; no owner callback toggle at this point.
		var approvalRows []map[string]string
		for p := range w.usdc.approvals {
			approvalRows = append(approvalRows, map[string]string{
				"project_id": p.Project, "destination": p.Destination, "key_sha256": p.KeySHA256,
			})
		}
		dir := t.TempDir()
		src, approvals := filepath.Join(dir, "fixture-source"), filepath.Join(dir, "fixture-approvals")
		raw, err := json.Marshal(approvalRows)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(src, []byte(rpc.URL), 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(approvals, raw, 0600); err != nil {
			t.Fatal(err)
		}
		profile, err := ParseUSDCRuntime("1", "0", src)
		if err != nil || !profile.Schema || profile.Issuance {
			t.Fatal("process pause profile refused", err)
		}
		profile.ReceiverFile = approvals
		if len(probe) == 1 && probe[0] == usdcRecoveryProcessPause {
			recovery = newUSDCRecoveryPairFixture(t, &world, profile)
			profile = recovery.profile
		}
		web.Close()
		source.Close()
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		db, err = database.Open(ctx, os.Getenv("HUETIX_USDC_RUNTIME_DSN"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, site := range legacyEnrollments {
			site.db = db
		}
		fresh, err := NewWorkers(db, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = fresh.ConfigureUSDC(profile); err != nil || fresh.usdc == nil || fresh.usdc.source == nil ||
			fresh.usdc.observation == nil || fresh.usdc.quote != nil || len(fresh.usdc.approvals) != 2 {
			t.Fatal("pause changed USDC processing dependencies or left new issuance enabled", err)
		}
		if err = database.CheckRuntime(ctx, db, USDCRuntimeMigrations(profile.Schema)); err != nil {
			t.Fatal(err)
		}
		defer fresh.usdc.source.Close()
		newPayments := fresh.Payments()
		configureLegacyEnrollmentFixture(&newPayments)
		pausedHandler, err := NewHTTP(db, c, newPayments)
		if err != nil {
			t.Fatal(err)
		}
		web = httptest.NewTLSServer(pausedHandler)
		defer web.Close()
		w = fresh
		cookie = nil
		login, _ := call(ownerURL, "POST", "/api/auth/login", map[string]string{"username": "fixture-owner", "password": "local fixture password"}, "", 200)
		csrf = str(data(login), "csrf_token")
		beforePauseAlloc := countAllocation(t)
		for i, project := range projects {
			path := "/api/admin/projects/" + project
			var unchanged bool
			if err = db.QueryRowContext(ctx, `SELECT p.callback_version=2 AND v.bsc_usdc_profile=$2
			 FROM huetix_m0.projects p JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
			 WHERE p.id=$1`, project, usdcstore.CallbackProfile).Scan(&unchanged); err != nil || !unchanged {
				t.Fatal("process pause advanced or removed the project callback profile", err)
			}
			flags, _ := call(ownerURL, "GET", path+"/usdc", nil, "", 200)
			if recovery != nil && data(flags)["recovery"] != "verifying" {
				t.Fatal("a cold process inherited an old source proof")
			}
			if data(flags)["enabled"] != true || data(flags)["enrolled"] != true || data(flags)["issuance_enabled"] != false {
				t.Fatal("process pause changed the USDC opt-in or kept issuing")
			}
			call(ownerURL, "POST", path+"/payments", map[string]string{
				"external_order_id": "new-usdc-while-paused", "amount": "10", "trade_type": "usdc.bep20",
			}, "", 503)
			replay, _ := call(buyerURL, "POST", "/api/merchant/v1/order", map[string]string{
				"external_order_id": "mounted-shared", "money": "10", "fiat": "USD", "trade_type": "usdc.bep20",
			}, bearer[i], 200)
			if data(replay)["trade_id"] != refs[i] || data(replay)["amount_raw"] != "12500000000000000000" {
				t.Fatal("saved USDC invoice changed")
			}
			call(buyerURL, "GET", "/pay/checkout/"+refs[i], nil, "", 200)
		}
		if countAllocation(t) != beforePauseAlloc {
			t.Fatal("paused issuance changed USDC orders or reservations")
		}
		finishUSDCProcessPauseLegacy(t, ctx, db, legacyEnrollments, pausedOld)
		t.Log("process pause: both old attempts reopened with exact bytes; A/B six new legacy orders enrolled and credited under the unchanged v2 profile; USDC no new issue, old reads retained")
		t.Log("read-only v3 projections for both sites and all three legacy rails rejected exact enrollment with pins 1->3 and 2->3; no owner toggle")

	} else {
		t.Run("outage while pricing", func(t *testing.T) {
			blockedQuote(t, "lost-source-during-quote", sourceDown)
			replayWhileUnready(t)
			sourceBack(t)
		})
		t.Run("outage and recovery at identical anchor while pricing", func(t *testing.T) {
			blockedQuote(t, "aba-source-during-quote", func(t *testing.T) {
				sourceDown(t)
				sourceBack(t)
			})
		})
		t.Run("callback withdrawal and renewal while pricing", func(t *testing.T) {
			blockedQuote(t, "callback-version-during-quote", func(t *testing.T) {
				call(ownerURL, "POST", pathA+"/usdc", map[string]bool{"enabled": false}, "", 200)
				call(ownerURL, "POST", pathA+"/usdc", map[string]any{"enabled": true, "callback_contract": usdcstore.CallbackProfile}, "", 200)
				if ready, err := w.usdc.ready(ctx, addr[0]); err != nil || !ready {
					t.Fatal("replacement callback did not qualify independently", ready, err)
				}
			})
		})
		pageLimit := "1"
		if mountShop != nil {
			// Six additional legacy invoices belong to this project's mounted fixture.
			pageLimit = "7"
		}
		page, _ := call(ownerURL, "GET", pathA+"/orders?limit="+pageLimit, nil, "", 200)
		cursor := str(data(page), "next_cursor")
		tail, _ := call(ownerURL, "GET", pathA+"/orders?limit=1&cursor="+url.QueryEscape(cursor), nil, "", 200)
		if data(tail)["next_cursor"] != nil {
			t.Fatal(tail)
		}
		call(ownerURL, "POST", pathA+"/usdc", map[string]bool{"enabled": false}, "", 200)
		call(ownerURL, "POST", pathA+"/payments", map[string]string{"external_order_id": "closed", "amount": "10", "trade_type": "usdc.bep20"}, "", 503)
		replayWhileUnready(t)
		optout, _ := call(ownerURL, "GET", pathA+"/usdc", nil, "", 200)
		if data(optout)["enabled"] != false || data(optout)["enrolled"] != true {
			t.Fatal(optout)
		}

	}

	var sender delivery.Sender = usdcProductFixtureSender(func(ctx context.Context, m delivery.Message) delivery.Result {
		for i, project := range projects {
			if m.ProjectID == project && m.TradeID == refs[i] {
				if shops[i] != nil {
					return shops[i].Send(ctx, m)
				}
				if bytes.Contains(m.Body, []byte("usdc.bep20")) {
					return delivery.ACK
				}
			}
		}
		t.Error("wrong asset/project sent")
		return delivery.Rejected
	})
	startRuntime := func(workers *Workers) func() {
		t.Helper()
		workers.delivery.Sender = sender
		play, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = workers.Run(play) }()
		return func() { stop(); <-done }
	}
	var stopRuntime func()
	defer func() {
		if stopRuntime != nil {
			stopRuntime()
		}
	}()
	restart := func() {
		t.Helper()
		stopRuntime()
		fresh, err := NewWorkers(db, "")
		if err != nil {
			t.Fatal(err)
		}
		if recovery != nil {
			recovery.restored.Store(true)
			if err = fresh.ConfigureUSDC(recovery.profile); err != nil || fresh.usdc.observation.recovery == nil {
				t.Fatal("paired recovery restart", err)
			}
			stopRuntime = startRuntime(fresh)
			return
		}
		rpcClient, err := scanner.NewHTTP(rpc.URL, 512)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rpcClient.Close)
		fresh.usdc = &usdcRuntime{db: db}
		if err = fresh.configureUSDCSource(rpcClient, false, nil); err != nil {
			t.Fatal(err)
		}
		stopRuntime = startRuntime(fresh)
	}
	var latestIssue time.Time
	if e = db.QueryRowContext(ctx, "SELECT max(created_at) FROM huetix_m0.orders WHERE trade_id IN ($1,$2)", refs[0], refs[1]).Scan(&latestIssue); e != nil {
		t.Fatal(e)
	}
	paidAt := max(uint64(latestIssue.Unix())+1, world.now+2)
	world.setTimed(102, addr[0], "12500000000000000000", paidAt)
	if !processPauseProbe {
		// Check rejection of the wrong asset on the mounted
		// USDC-only worker and durable store, rather than its test overlay.
		probeState := func() string {
			t.Helper()
			var state string
			err := db.QueryRowContext(ctx, `SELECT jsonb_build_object(
			 'cursors', (SELECT jsonb_agg(to_jsonb(c) ORDER BY recipient) FROM huetix_m0.usdc_scan_cursors c),
			 'incidents', (SELECT count(*) FROM huetix_m0.usdc_scan_incidents),
			 'inbox', (SELECT count(*) FROM huetix_m0.usdc_inbox),
			 'orders', (SELECT jsonb_agg(jsonb_build_array(trade_id,status) ORDER BY trade_id)
			     FROM huetix_m0.orders WHERE trade_id IN ($1,$2,$3)),
			 'effects', (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id IN ($1,$2,$3)),
			 'outbox', (SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id IN ($1,$2,$3)))::text`,
				refs[0], refs[1], old.TradeID).Scan(&state)
			if err != nil {
				t.Fatal("could not read fixture payment state", err)
			}
			return state
		}
		before, calls := probeState(), world.logReads.Load()
		world.wrongLogAsset.Store(true)
		moved, err := w.usdc.observation.Step(ctx)
		world.wrongLogAsset.Store(false)
		if moved || !errors.Is(err, scanner.ErrInvalid) || world.logReads.Load() <= calls || probeState() != before {
			t.Fatal("wrong-contract USDC log escaped refusal or changed durable state", moved, err)
		}
		t.Log("mounted USDC-only scan rejected the wrong-contract response without advancing or changing money")
	}
	if recovery != nil {
		recovery.verifyFailure(t, ctx, w, refs)
		flags, _ := call(ownerURL, "GET", pathA+"/usdc", nil, "", 200)
		if data(flags)["recovery"] != "source_unavailable" || data(flags)["receiving_ready"] != false {
			t.Fatal("owner did not see primary interruption")
		}
		recovery.verifyCold(t, ctx, w, refs)
	}
	stopRuntime = startRuntime(w)
	waitDelivery := func(trade, want string, attempt int) []byte {
		t.Helper()
		until := time.Now().Add(9 * time.Second)
		for time.Now().Before(until) {
			var state string
			var attempts int
			var frozen []byte
			err := db.QueryRowContext(ctx, `SELECT d.state,d.attempts,o.signed_body
				FROM huetix_m0.callback_outbox o JOIN huetix_m0.callback_delivery d USING(event_id)
				WHERE o.trade_id=$1`, trade).Scan(&state, &attempts, &frozen)
			if err == nil && state == want && attempts == attempt {
				return frozen
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("product delivery did not reach expected state", want, attempt)
		return nil
	}
	checkPayment := func(i int) {
		t.Helper()
		if shops[i] == nil {
			waitDelivery(refs[i], "delivered", 1)
			return
		}
		frozen := waitDelivery(refs[i], "retry", 1)
		if err := shops[i].Observe(ctx, refs[i], frozen, 1, 1); err != nil {
			t.Fatal("merchant first credit and lost ACK", err)
		}
		if i == 0 {
			if err := shops[1].Observe(ctx, refs[1], nil, 0, 0); err != nil {
				t.Fatal("A reached B before B payment", err)
			}
		}
		if recovery != nil && i == 0 {
			recovery.verifyReserve(t, ctx, db, w)
			flags, _ := call(ownerURL, "GET", pathA+"/usdc", nil, "", 200)
			if data(flags)["recovery"] != "reserve_checked" || data(flags)["receiving_ready"] != false {
				t.Fatal("confirmed reserve catch-up was missing or became issuance readiness")
			}
		}
		restart()
		retry := waitDelivery(refs[i], "delivered", 2)
		if !bytes.Equal(retry, frozen) {
			t.Fatal("restart changed the frozen signed callback")
		}
		if err := shops[i].Observe(ctx, refs[i], frozen, 1, 2); err != nil {
			t.Fatal("merchant repeated ACK or single credit", err)
		}
	}
	checkPayment(0)
	if !processPauseProbe {
		var ordinal, index int
		err := db.QueryRowContext(ctx, `SELECT ordinal,global_index FROM huetix_m0.usdc_inbox
		  WHERE project_id=$1 AND recipient=$2 AND contract=$3 AND NOT incident`,
			projects[0], addr[0], usdcstore.Contract).Scan(&ordinal, &index)
		if err != nil || ordinal != 2 || index != 12 {
			t.Fatal("mounted receipt lost the USDC log's absolute positions", ordinal, index, err)
		}
		t.Log("corrected response settled once with original receipt ordinal 2 and global log index 12")
	}
	var payStatus, saveState, basestat string
	var paid int
	e = db.QueryRowContext(ctx, `SELECT a.status,b.status,v.status,
	   (SELECT count(*) FROM huetix_m0.payment_effects e JOIN huetix_m0.orders o USING(trade_id) WHERE o.method='usdc.bep20')
	   FROM huetix_m0.orders a,huetix_m0.orders b,huetix_m0.orders v WHERE (a.trade_id,b.trade_id,v.trade_id)=($1,$2,$3)`,
		refs[0], refs[1], old.TradeID).Scan(&payStatus, &saveState, &basestat, &paid)
	if e != nil || payStatus != "paid" || saveState != "waiting" || basestat != "waiting" || paid != 1 {
		t.Fatal(payStatus, saveState, basestat, paid, e)
	}
	var body []byte
	e = db.QueryRowContext(ctx, "SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND key_version='2'", refs[0]).Scan(&body)
	if e != nil || !bytes.Contains(body, []byte("usdc.bep20")) {
		t.Fatal("original opted-in callback not frozen", e)
	}
	info, _ := call(buyerURL, "POST", "/api/v1/pay/info", map[string]string{"trade_id": refs[0]}, "", 200)
	if data(info)["status"] != float64(2) || data(info)["confirmation_state"] != nil {
		t.Fatal(info)
	}
	if recovery != nil {
		stopRuntime()
		stopRuntime = nil
		stopRuntime = startRuntime(recovery.split(t, ctx, db, &world, addr, paidAt))
	} else {
		world.setTimed(103, addr[1], "12500000000000000000", paidAt+1)
	}
	checkPayment(1)
	info, _ = call(buyerURL, "POST", "/api/v1/pay/info", map[string]string{"trade_id": refs[1]}, "", 200)
	if data(info)["status"] != float64(2) || data(info)["confirmation_state"] != nil {
		t.Fatal(info)
	}
	expectedAttempts := 1
	if mountShop != nil {
		expectedAttempts = 2
		if err := shops[0].Observe(ctx, refs[0], body, 1, 2); err != nil {
			t.Fatal("B caused an extra A credit or delivery", err)
		}
		t.Log("A and B each received one PostgreSQL credit and two identical signed attempts across distinct worker restarts; B had no callback until its own payment")
	}
	var matched, delivered int
	e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id IN($1,$2)),
	    (SELECT count(*) FROM huetix_m0.callback_outbox o JOIN huetix_m0.callback_delivery q USING(event_id)
	       WHERE o.trade_id IN($1,$2) AND q.state='delivered' AND q.attempts=$3)`, refs[0], refs[1], expectedAttempts).Scan(&matched, &delivered)
	if e != nil || matched != 2 || delivered != 2 {
		t.Fatal("product worker duplicated or lost effects", matched, delivered, e)
	}
	if recovery != nil {
		if recovery.primaryB.Load() != 1 {
			t.Fatal("missing fresh primary continuation at height 104")
		}
		for i, project := range projects {
			order, _ := call(ownerURL, "GET", "/api/admin/projects/"+project+"/orders/"+refs[i], nil, "", 200)
			if data(order)["payment_state"] != "paid" || data(order)["delivery_state"] != "acknowledged" {
				t.Fatal("owner could not confirm recovered payment and callback")
			}
		}
		t.Log("USDC drain A/B: 403 preserved both checkpoints; 429 and stale generation refused; qualified reserve paid A; retained A=102 and primary paid B from 103; owner read both ACKs")
	}
	if processPauseProbe {
		t.Log("both admitted USDC invoices settled and ACKed after process-level pause; no owner opt-out used in this fixture variant")
	} else {
		t.Log("actual mounted HTTP/session/bearer paths, receiver-qualified opt-in and held opt-out, exact buyer, product observation/settlement/delivery A then B")
	}
}

type usdcQuotePause struct {
	entered, release chan struct{}
}

type usdcProductFixtureSender func(context.Context, delivery.Message) delivery.Result

func (s usdcProductFixtureSender) Send(ctx context.Context, m delivery.Message) delivery.Result {
	return s(ctx, m)
}

type usdcRuntimeWorld struct {
	mu               sync.Mutex
	now, head        uint64
	stamps           map[uint64]uint64
	to, raw          string
	offline          atomic.Bool
	wrongLogAsset    atomic.Bool
	previewFinalized atomic.Uint64
	mixedReceipt     bool
	logReads         atomic.Int32
	totalReads       atomic.Int32
}

func (f *usdcRuntimeWorld) set(head uint64, to, raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head, f.to, f.raw = head, to, raw
}
func (f *usdcRuntimeWorld) setTimed(head uint64, to, raw string, stamp uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stamps == nil {
		f.stamps = make(map[uint64]uint64)
	}
	f.stamps[head] = stamp
	f.head, f.to, f.raw = head, to, raw
}

func (f *usdcRuntimeWorld) serve(w http.ResponseWriter, r *http.Request) {
	f.totalReads.Add(1)
	if f.offline.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var query struct {
		Method string
		Params []json.RawMessage
	}
	if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&query) != nil {
		w.WriteHeader(400)
		return
	}
	num := func(n uint64) string { return fmt.Sprintf("0x%x", n) }
	hash := func(n uint64) string { return fmt.Sprintf("0x%064x", n+1000) }
	var complete any
	switch query.Method {
	case "eth_chainId":
		complete = "0x38"
	case "eth_getBlockByNumber":
		if len(query.Params) != 2 {
			w.WriteHeader(400)
			return
		}
		var tag string
		_ = json.Unmarshal(query.Params[0], &tag)
		h := f.head
		if tag == "finalized" && f.previewFinalized.Load() != 0 {
			h = f.previewFinalized.Load()
		} else if tag != "finalized" && tag != "latest" {
			h, _ = strconv.ParseUint(strings.TrimPrefix(tag, "0x"), 16, 64)
		}
		stamp := f.now + h - 100
		if assigned, ok := f.stamps[h]; ok {
			stamp = assigned
		}
		complete = map[string]string{"number": num(h), "hash": hash(h), "parentHash": hash(h - 1), "timestamp": num(stamp)}
	case "eth_getLogs", "eth_getTransactionReceipt":
		var event *scanner.Log
		if f.to != "" {
			raw, _ := new(big.Int).SetString(f.raw, 10)
			l := scanner.Log{Address: usdcstore.Contract, Topics: []string{scanner.Transfer, "0x" + strings.Repeat("0", 24) + strings.Repeat("e", 40),
				"0x" + strings.Repeat("0", 24) + f.to[2:]}, Data: fmt.Sprintf("0x%064x", raw), Tx: hash(333 + f.head), BlockHash: hash(f.head),
				Number: num(f.head), TxIndex: "0x0", Index: "0x0"}
			if f.mixedReceipt {
				l.Index = "0xc"
			}
			event = &l
		}
		if query.Method == "eth_getLogs" {
			f.logReads.Add(1)
			var filter struct{ Address, FromBlock, ToBlock string }
			if len(query.Params) != 1 || json.Unmarshal(query.Params[0], &filter) != nil || filter.Address != usdcstore.Contract {
				w.WriteHeader(400)
				return
			}
			out := []scanner.Log{}
			if event != nil {
				if f.wrongLogAsset.Load() {
					event.Address = scanner.USDT
				}
				out = append(out, *event)
			}
			complete = out
		} else {
			if event == nil {
				w.WriteHeader(400)
				return
			}
			full := []scanner.Log{*event}
			if f.mixedReceipt {
				first, second := *event, *event
				first.Address, first.Index = "0x"+strings.Repeat("fe", 20), "0xa"
				second.Address, second.Index = scanner.USDT, "0xb"
				full = []scanner.Log{first, second, *event}
			}
			complete = scanner.Receipt{Tx: event.Tx, BlockHash: event.BlockHash, Number: event.Number, TxIndex: event.TxIndex, Status: "0x1", Logs: full}
		}
	default:
		w.WriteHeader(400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": complete})
}
