package owner_test

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"golang.org/x/crypto/bcrypt"
)

//go:embed checkout_analytics.sql
var stockCheckoutAnalyticsSQL string

// This fixture uses only the exact stock migrations, not a handwritten copy
// of their columns or an analytics-specific grant. An external test package
// reaches the same HTTPS mount as the ordinary gateway start path.
// On a separate empty cluster with network disabled, provision only:
//
//	CREATE ROLE checkout_stock_migrate LOGIN;
//	CREATE ROLE checkout_stock_runtime LOGIN NOINHERIT;
//	CREATE DATABASE huetix_checkout_stock_fixture OWNER checkout_stock_migrate;
//	COMMENT ON DATABASE huetix_checkout_stock_fixture
//	    IS 'huetix-test:checkout-analytics-stock:isolated-v1';
//
// Do not install schema/grants from a fixture; database.Migrate does that.
func TestCheckoutAnalyticsStockMigrationsHTTPS(t *testing.T) {
	socket := os.Getenv("HUETIX_CHECKOUT_ANALYTICS_STOCK_SOCKET")
	if socket == "" {
		t.Skip("requires a marked disposable PostgreSQL 18.6 stock analytics database")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-checkout-stock-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated analytics stock fixture socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	const dbName = "huetix_checkout_stock_fixture"
	const migrationRole = "checkout_stock_migrate"
	const runtimeRole = "checkout_stock_runtime"
	const runtimeApp = "huetix_checkout_stock_app"
	open := func(role, app string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, fmt.Sprintf("host=%s port=5432 dbname=%s user=%s sslmode=disable application_name=%s", socket, dbName, role, app))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var marked bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()=$2
			AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
			AND shobj_description(oid,'pg_database')='huetix-test:checkout-analytics-stock:isolated-v1'
			FROM pg_database WHERE datname=current_database()`, role, dbName).Scan(&marked)
		if err != nil || !marked {
			t.Fatal("not the marked dedicated checkout analytics database", err)
		}
		return db
	}
	mig := open(migrationRole, "huetix_checkout_stock_migration")
	db := open(runtimeRole, runtimeApp)
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var empty bool
	if err := mig.QueryRowContext(ctx, "SELECT to_regnamespace('huetix_m0') IS NULL").Scan(&empty); err != nil || !empty {
		t.Fatal("expected a fresh marked fixture database", err)
	}
	steps := gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(steps) != 17 {
		t.Fatal("unexpected all-rail migration ledger", len(steps))
	}
	steps = append(steps, gateway.USDCPreviewDebtMigration())
	checkProfile := func(n int) {
		t.Helper()
		if err := database.Migrate(ctx, mig, runtimeRole, steps[:n]); err != nil {
			t.Fatalf("apply stock profile %d: %v", n, err)
		}
		if err := database.CheckRuntime(ctx, db, steps[:n]); err != nil {
			t.Fatalf("restricted role on stock profile %d: %v", n, err)
		}
	}
	checkProfile(16)
	if db.Stats().MaxOpenConnections != 12 {
		t.Fatal("stock app must share its normal 12 connections")
	}

	const ownerHost = "owner.example.org"
	const checkoutHost = "pay.example.org"
	const username = "stock-fixture-owner"
	const password = "synthetic-checkout-stock"
	const day1 = "2024-08-01T00:00:00Z"
	const day2 = "2024-08-02T00:00:00Z"
	const day3 = "2024-08-03T00:00:00Z"

	// The ordinary stock handler still has no capture or default reader.
	// Deliberately supply one synthetic aggregate only for one test-owned
	// B request path, never by trusting a buyer/request header.
	observedProject := "prj_" + strings.Repeat("b", 32)
	observedPath := "/api/admin/projects/" + observedProject + "/checkout-analytics"
	var observeFixture atomic.Bool
	var unavailableObservationFixture atomic.Bool
	var observedCalls atomic.Int32
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	startHTTP := func() *httptest.Server {
		t.Helper()
		app, err := gateway.NewHTTP(db, gateway.HTTPConfig{
			OwnerOrigin: "https://" + ownerHost, CheckoutOrigin: "https://" + checkoutHost,
			Username: username, PasswordHash: string(hash),
			OwnerAssets: fstest.MapFS{
				"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
				"assets/owner-cookie-testHash01.js": {Data: []byte("/* no checkout instrumentation */")},
			},
		}, gateway.PaymentServices{})
		if err != nil {
			t.Fatal(err)
		}
		return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if observeFixture.Load() && r.Method == http.MethodGet && r.URL.Path == observedPath {
				r = owner.WithCheckoutObserved(r, func(ctx context.Context, project string, from, to, asOf time.Time) *int64 {
					if ctx.Err() != nil || project != observedProject || from.UTC().Format(time.RFC3339) != day1 ||
						to.UTC().Format(time.RFC3339) != day3 || asOf.Before(to) {
						return nil
					}
					observedCalls.Add(1)
					if unavailableObservationFixture.Load() {
						return nil
					}
					one := int64(1)
					return &one
				})
			}
			app.ServeHTTP(w, r)
		}))
	}
	server := startHTTP()
	defer func() { server.Close() }()
	type reply struct {
		httpCode int
		header   http.Header
		body     []byte
		err      error
	}
	var session *http.Cookie
	var csrf string
	request := func(c context.Context, host, method, path, body string, auth bool, accept ...string) reply {
		r, err := http.NewRequestWithContext(c, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			return reply{err: err}
		}
		r.Host = host
		if method == http.MethodPost {
			r.Header.Set("Origin", "https://"+host)
			r.Header.Set("Content-Type", "application/json")
		}
		for _, value := range accept {
			r.Header.Add("Accept", value)
		}
		if auth {
			r.AddCookie(session)
			r.Header.Set("X-Huetix-CSRF", csrf)
		}
		out, err := server.Client().Do(r)
		if err != nil {
			return reply{err: err}
		}
		defer out.Body.Close()
		raw, err := io.ReadAll(out.Body)
		if method == http.MethodPost && !auth {
			if cookies := out.Cookies(); len(cookies) == 1 {
				session = cookies[0]
			}
		}
		return reply{out.StatusCode, out.Header, raw, err}
	}
	requireCode := func(r reply, status int) {
		t.Helper()
		if r.err != nil || r.httpCode != status {
			t.Fatalf("ordinary HTTPS code=%d want=%d err=%v", r.httpCode, status, r.err)
		}
	}
	loginOwner := func() {
		t.Helper()
		session, csrf = nil, ""
		login := request(ctx, ownerHost, http.MethodPost, "/api/auth/login", `{"username":"stock-fixture-owner","password":"synthetic-checkout-stock"}`, false)
		requireCode(login, 200)
		var loginData struct {
			Data struct {
				CSRF string `json:"csrf_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(login.body, &loginData); err != nil || loginData.Data.CSRF == "" ||
			session == nil || !session.Secure || !session.HttpOnly {
			t.Fatal("missing ordinary secure owner session", err)
		}
		csrf = loginData.Data.CSRF
	}
	loginOwner()
	proj := func(tag string) string { return "prj_" + strings.Repeat(tag, 32) }
	addr := func(tag string) string { return "0x" + strings.Repeat(tag, 40) }
	trade := func(n int) string { return fmt.Sprintf("I%017d", n) }
	txhash := func(n int) string { return fmt.Sprintf("0x%064x", n) }
	for _, tag := range []string{"a", "b"} {
		exec(db, "INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,$3)", proj(tag), username, "fixture-"+tag)
		exec(db, "INSERT INTO huetix_m0.recipients(project_id,address) VALUES($1,$2)", proj(tag), addr(tag))
		exec(db, "INSERT INTO huetix_m0.callback_versions VALUES($1,1,'https://merchant.example.org','fixture-signing-key-stock-analytics')", proj(tag))
	}
	exec(db, "INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'different-owner','fixture-foreign')", proj("c"))
	seed := func(tag string, n int, at, state string, receipt bool) {
		t.Helper()
		raw := fmt.Sprint(int64(1000000000000000000) + int64(n))
		exec(db, `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
		  payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
		  payment_url,start_height,callback_version,created_at,expires_at,status)
		  VALUES($1,$2,$1,56,$3,$4,$5::numeric,1,1,$5::numeric*0.000000000000000001,
		  'legacy-half-up18','synthetic-fixture',$6::timestamptz,'https://pay.example.org/pay/'||$1,1,1,
		  $6::timestamptz,$6::timestamptz+interval '20 minutes',$7)`,
			trade(n), proj(tag), orderstore.TokenContract, addr(tag), raw, at, state)
		if receipt {
			exec(db, `INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,
			  raw_amount,block_hash,block_height,block_time,tx_index,global_index,state)
			  VALUES(56,$1,0,$2,'[]','fixture','fixture',$3,$4::numeric,'fixture',2,
			  extract(epoch FROM $5::timestamptz)::bigint+20,0,0,'pending')`,
				txhash(n), orderstore.TokenContract, addr(tag), raw, at)
		}
	}
	seed("a", 1, "2024-08-01T12:00:00Z", "expired", false)
	seed("b", 2, "2024-07-31T23:59:55Z", "waiting", true) // Not in cohort, even though included on day 1.
	seed("b", 3, "2024-08-01T23:59:55Z", "waiting", true) // In cohort, even though included on day 2.
	seed("b", 4, "2024-08-01T13:00:00Z", "paid", false)   // Manual status alone is not a payment fact.
	seed("b", 5, "2024-08-01T14:00:00Z", "cancelled", false)
	seed("b", 6, "2024-08-02T00:00:00Z", "waiting", false) // Exact exclusive upper bound.
	seed("b", 7, "2024-09-01T01:00:00Z", "waiting", true)  // Independent stock booking during blocked report.
	worker, err := settlement.NewWorker(db, func(_ context.Context, e settlement.Event, o settlement.Order, secret []byte) ([]byte, error) {
		wire, err := delivery.Freeze(delivery.Snapshot{ProjectID: o.ProjectID, TradeID: o.TradeID,
			OrderID: o.ExternalID, Destination: o.Callback.Destination, KeyRef: o.Callback.KeyRef,
			KeyVersion: o.Callback.KeyVersion, USD: o.PriceUSD, USDT: o.FinalUSDT, Recipient: o.Recipient}, e.Key.TxHash,
			delivery.SigningKey{ProjectID: o.ProjectID, Ref: o.Callback.KeyRef, Version: o.Callback.KeyVersion, Secret: secret})
		return wire.Body, err
	})
	if err != nil {
		t.Fatal(err)
	}
	book := func(task context.Context, n int) {
		t.Helper()
		result, err := worker.Process(task, settlement.Key{ChainID: 56, TxHash: txhash(n)})
		if err != nil || result.Disposition != settlement.Booked || result.ProjectID != proj("b") || result.TradeID != trade(n) {
			t.Fatalf("stock worker: %+v %v", result, err)
		}
	}
	book(ctx, 2)
	book(ctx, 3)
	path := func(tag, from, to string) string {
		return "/api/admin/projects/" + proj(tag) + "/checkout-analytics?from=" + from + "&to=" + to
	}
	check := func(tag, from, to string, issued, booked, ack, noACK int) {
		t.Helper()
		r := request(ctx, ownerHost, http.MethodGet, path(tag, from, to), "", true)
		requireCode(r, 200)
		var obj struct {
			Data struct {
				From   string `json:"from"`
				To     string `json:"to"`
				AsOf   string `json:"as_of"`
				Basis  string `json:"cohort_basis"`
				Issued int    `json:"eligible_invoices"`
				Booked int    `json:"booked_invoices"`
				ACK    int    `json:"callback_ack_recorded_invoices"`
				NoACK  int    `json:"callback_ack_not_recorded_invoices"`
				Ready  struct {
					State string          `json:"state"`
					Count json.RawMessage `json:"count"`
				} `json:"checkout_ready"`
			} `json:"data"`
		}
		err := json.Unmarshal(r.body, &obj)
		x := obj.Data
		if err != nil || r.header.Get("Cache-Control") != "no-store" || r.header.Get("X-Huetix-Report-Project") != proj(tag) ||
			bytes.Contains(r.body, []byte(proj(tag))) || x.From != from || x.To != to || x.AsOf == "" || x.Basis != "invoice_created_at_utc" ||
			x.Issued != issued || x.Booked != booked || x.ACK != ack || x.NoACK != noACK ||
			x.Ready.State != "not_instrumented" || string(x.Ready.Count) != "null" ||
			bytes.Contains(r.body, []byte(`"breakdown":`)) || bytes.Contains(r.body, []byte(trade(3))) {
			t.Fatalf("invalid cohort response %d/%d/%d/%d: %s", issued, booked, ack, noACK, r.body)
		}
	}
	const grouped = "&breakdown=day_method_v1"
	const scopedReportHeader = "X-Huetix-Report-Project"
	checkBreakdownReady := func(tag, from, to, want, readyState, readyCount string) {
		t.Helper()
		r := request(ctx, ownerHost, http.MethodGet, path(tag, from, to)+grouped, "", true)
		requireCode(r, 200)
		var response struct {
			Data struct {
				Breakdown json.RawMessage `json:"breakdown"`
				Ready     struct {
					State string          `json:"state"`
					Count json.RawMessage `json:"count"`
				} `json:"checkout_ready"`
			} `json:"data"`
		}
		if err := json.Unmarshal(r.body, &response); err != nil || response.Data.Ready.State != readyState ||
			string(response.Data.Ready.Count) != readyCount || r.header.Get("Cache-Control") != "no-store" ||
			r.header.Get(scopedReportHeader) != proj(tag) || bytes.Contains(r.body, []byte(proj(tag))) ||
			string(response.Data.Breakdown) != want {
			t.Fatal("unexpected scoped checkout breakdown, counts or readiness semantics")
		}
	}
	checkBreakdown := func(tag, from, to, want string) {
		t.Helper()
		checkBreakdownReady(tag, from, to, want, "not_instrumented", "null")
	}
	const bBreakdownBefore = `{"kind":"day_method_v1","rows":[{"utc_day":"2024-08-01","method":"usdt.bep20","eligible_invoices":3,"booked_invoices":1,"callback_ack_recorded_invoices":0,"callback_ack_not_recorded_invoices":1},{"utc_day":"2024-08-02","method":"usdt.bep20","eligible_invoices":1,"booked_invoices":0,"callback_ack_recorded_invoices":0,"callback_ack_not_recorded_invoices":0}]}`
	const bBreakdownAfter = `{"kind":"day_method_v1","rows":[{"utc_day":"2024-08-01","method":"usdt.bep20","eligible_invoices":3,"booked_invoices":1,"callback_ack_recorded_invoices":1,"callback_ack_not_recorded_invoices":0},{"utc_day":"2024-08-02","method":"usdt.bep20","eligible_invoices":1,"booked_invoices":0,"callback_ack_recorded_invoices":0,"callback_ack_not_recorded_invoices":0}]}`
	requireCode(request(ctx, ownerHost, http.MethodGet, path("b", day1, day2), "", false), 403)
	requireCode(request(ctx, ownerHost, http.MethodGet, path("c", day1, day2), "", true), 404)
	for _, denied := range []struct {
		tag    string
		auth   bool
		status int
	}{{"b", false, 403}, {"c", true, 404}} {
		reply := request(ctx, ownerHost, http.MethodGet, path(denied.tag, day1, day3)+grouped, "", denied.auth)
		requireCode(reply, denied.status)
		if reply.header.Get(scopedReportHeader) != "" {
			t.Fatal("denied checkout analytics received a project header")
		}
	}
	checkBreakdown("a", day2, day3, `{"kind":"day_method_v1","rows":[]}`)
	checkBreakdown("b", day1, day3, bBreakdownBefore)
	checkCSVDenied := func(r reply, code int) {
		t.Helper()
		requireCode(r, code)
		if r.header.Get("Cache-Control") != "no-store" || r.header.Get("Content-Disposition") != "" ||
			r.header.Get(scopedReportHeader) != "" ||
			strings.HasPrefix(r.header.Get("Content-Type"), "text/csv") || bytes.Contains(r.body, []byte("eligible_invoices")) {
			t.Fatal("unauthorized or invalid checkout report exposed an attachment or cohort")
		}
	}
	checkCSV := func(tag, from, to string, want []string, readState, readCount string) {
		t.Helper()
		r := request(ctx, ownerHost, http.MethodGet, path(tag, from, to)+grouped, "", true, "text/csv")
		requireCode(r, 200)
		if r.header.Get("Content-Type") != "text/csv; charset=utf-8" ||
			r.header.Get("Content-Disposition") != `attachment; filename="huetix-project-checkout-analytics-v1.csv"` ||
			r.header.Get("Cache-Control") != "no-store" || r.header.Get(scopedReportHeader) != proj(tag) ||
			!strings.Contains(strings.Join(r.header.Values("Vary"), ","), "Accept") {
			t.Fatal("owner checkout CSV response lacks its fixed attachment, proper type, or cache control")
		}
		rows, err := csv.NewReader(bytes.NewReader(r.body)).ReadAll()
		if err != nil || len(rows) != len(want)+2 || len(rows[0]) != 16 ||
			rows[1][0] != "total" || rows[1][1] != from || rows[1][2] != to ||
			rows[1][4] != "invoice_created_at_utc" || rows[1][12] != readState || rows[1][13] != readCount ||
			rows[1][14] != "not_in_cohort_view" || rows[1][15] != "" ||
			bytes.Contains(r.body, []byte(proj(tag))) || bytes.Contains(r.body, []byte(trade(3))) {
			t.Fatal("checkout CSV lost its authorized scope, cutoff, or honest missing-data semantics")
		}
		for i, row := range rows[2:] {
			if row[0] != "day_method" || strings.Join(row[6:], ",") != want[i] {
				t.Fatal("unexpected scoped day-method checkout CSV row")
			}
		}
	}
	checkCSV("a", day2, day3, nil, "not_instrumented", "")
	checkCSVDenied(request(ctx, ownerHost, http.MethodGet, path("b", day1, day3)+grouped, "", false, "text/csv"), 403)
	checkCSVDenied(request(ctx, ownerHost, http.MethodGet, path("c", day1, day3)+grouped, "", true, "text/csv"), 404)
	checkCSVDenied(request(ctx, ownerHost, http.MethodGet, path("b", "2024-08-01T00:00:01Z", day3)+grouped, "", true, "text/csv"), 400)
	bCSVBefore := []string{
		"2024-08-01,usdt.bep20,3,1,0,1,not_measured_for_breakdown,,not_in_cohort_view,",
		"2024-08-02,usdt.bep20,1,0,0,0,not_measured_for_breakdown,,not_in_cohort_view,",
	}
	checkCSV("b", day1, day3, bCSVBefore, "not_instrumented", "")
	for _, tc := range []struct{ query, accept string }{{grouped, "text/csv, application/json"}, {"", "text/csv"}} {
		r := request(ctx, ownerHost, http.MethodGet, path("b", day1, day3)+tc.query, "", true, tc.accept)
		requireCode(r, 200)
		if r.header.Get("Content-Disposition") != "" || r.header.Get("Cache-Control") != "no-store" ||
			!json.Valid(r.body) || !bytes.Contains(r.body, []byte(`"checkout_ready":{"state":"not_instrumented","count":null}`)) ||
			bytes.Contains(r.body, []byte(`"breakdown":`)) != (tc.query == grouped) {
			t.Fatal("ordinary unselected or ambiguous CSV request changed the JSON contract")
		}
	}
	observeFixture.Store(true)
	requireCode(request(ctx, ownerHost, http.MethodGet, path("b", day1, day3)+grouped, "", false), 403)
	checkBreakdownReady("b", day1, day3, bBreakdownBefore, "observed_lower_bound", "1")
	checkCSV("b", day1, day3, bCSVBefore, "observed_lower_bound", "1")
	unavailableObservationFixture.Store(true)
	checkBreakdownReady("b", day1, day3, bBreakdownBefore, "unknown", "null")
	checkCSV("b", day1, day3, bCSVBefore, "unknown", "")
	observeFixture.Store(false)
	if observedCalls.Load() != 4 {
		t.Fatal("optional aggregate was not scoped to the authorized owner representations")
	}
	// The authorized observation is only for the whole requested range.
	// Exact row JSON above proves no day/method visit was inferred.
	check("a", day1, day2, 1, 0, 0, 0)
	check("b", day1, day2, 3, 1, 0, 1)
	check("b", day2, day3, 1, 0, 0, 0)

	// ACK the fixture via the real persisted queue contract, not via SQL
	// setting delivered_at. No external receiver/network is exercised here.
	exec(db, `INSERT INTO huetix_m0.callback_delivery(event_id,due_at)
		SELECT event_id,clock_timestamp()+interval '1 day' FROM huetix_m0.callback_outbox WHERE trade_id=$1`, trade(2))
	q := delivery.PGQueue{DB: db}
	lease, found, err := q.ClaimDue(ctx, 20*time.Second)
	if err != nil || !found || lease.Message.ProjectID != proj("b") || lease.Message.TradeID != trade(3) {
		t.Fatal("wrong fixture delivery lease", found, err)
	}
	if err := q.Finish(ctx, lease, delivery.ACK, 0); err != nil {
		t.Fatal(err)
	}
	check("b", day1, day2, 3, 1, 1, 0)
	checkBreakdown("b", day1, day3, bBreakdownAfter)
	checkCSV("b", day1, day3, []string{
		"2024-08-01,usdt.bep20,3,1,1,0,not_measured_for_breakdown,,not_in_cohort_view,",
		bCSVBefore[1],
	}, "not_instrumented", "")
	t.Log("stock owner checkout breakdown keeps the late booking and persisted ACK in the original issued UTC cohort")

	planBefore := explainStockCheckoutB(t, ctx, db, proj("b"), username, day1, day2)
	seedStockCheckoutHistory(t, ctx, db, proj("a"), addr("a"))
	exec(mig, "ANALYZE")
	planAfter := explainStockCheckoutB(t, ctx, db, proj("b"), username, day1, day2)
	checkBreakdown("b", day1, day3, bBreakdownAfter)
	t.Logf("stock16 B plan, visits/block hits+reads; before and after 20,480 old A invoices/10,240 facts: %+v -> %+v", planBefore, planAfter)
	if planAfter.Visited > 1024 || planAfter.Blocks > 1024 {
		t.Error("small B read exceeded the lab bound; inspect cross-tenant work before enabling")
	}
	check("a", day1, day2, 1, 0, 0, 0)
	check("b", day1, day2, 3, 1, 1, 0)

	// Force a real PostgreSQL wait after admission. A second analytics
	// request and the stock report must share the same non-queueing slot.
	blocker, err := mig.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var blockingPID int
	if err := blocker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blockingPID); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.ExecContext(ctx, "LOCK TABLE huetix_m0.ton_dispositions IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	reqCtx, stop := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer stop()
	inflight := make(chan reply, 1)
	go func() { inflight <- request(reqCtx, ownerHost, http.MethodGet, path("a", day1, day2), "", true) }()
	for {
		var waiting bool
		err := mig.QueryRowContext(reqCtx, `SELECT EXISTS(SELECT FROM pg_catalog.pg_stat_activity
			WHERE application_name=$1 AND $2=ANY(pg_catalog.pg_blocking_pids(pid)))`, runtimeApp, blockingPID).Scan(&waiting)
		if err != nil {
			t.Fatal("analytics never waited on the designated fixture backend", err)
		}
		if waiting {
			break
		}
		select {
		case r := <-inflight:
			t.Fatalf("analytics never waited on stock evidence: code=%d err=%v", r.httpCode, r.err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if db.Stats().InUse != 1 {
		t.Fatalf("wrong shared pool occupancy: %+v", db.Stats())
	}
	rejectCtx, endReject := context.WithTimeout(reqCtx, 500*time.Millisecond)
	defer endReject()
	for _, target := range []string{path("b", day1, day2), strings.Replace(path("b", day1, day2), "/checkout-analytics?", "/report?", 1)} {
		r := request(rejectCtx, ownerHost, http.MethodGet, target, "", true)
		requireCode(r, 503)
		if r.header.Get("Retry-After") != "2" {
			t.Fatal("missing stock admission backoff")
		}
	}
	book(reqCtx, 7)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	requireCode(<-inflight, 200)
	check("b", "2024-09-01T00:00:00Z", "2024-09-02T00:00:00Z", 1, 1, 0, 1)

	// Revoke this ordinary HTTPS session after the handler has admitted its
	// scoped report, but before the snapshot can return. The preceding case
	// is the live-session control on this same PostgreSQL lock.
	func() {
		raceCtx, stopRace := context.WithTimeout(ctx, 5*time.Second)
		defer stopRace()
		gate, err := mig.BeginTx(raceCtx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback()
		var gatePID int
		if err := gate.QueryRowContext(raceCtx, "SELECT pg_backend_pid()").Scan(&gatePID); err != nil {
			t.Fatal(err)
		}
		if _, err := gate.ExecContext(raceCtx, "LOCK TABLE huetix_m0.ton_dispositions IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		target := path("a", day1, day2) + grouped
		pending := make(chan reply, 1)
		go func() { pending <- request(raceCtx, ownerHost, http.MethodGet, target, "", true, "text/csv") }()
		joined := false
		defer func() {
			stopRace()
			_ = gate.Rollback()
			if !joined {
				select {
				case <-pending:
				case <-time.After(time.Second):
					t.Error("revoked-session fixture request did not drain")
				}
			}
		}()

		waitCtx, stopWait := context.WithTimeout(raceCtx, 2*time.Second)
		defer stopWait()
		poll := time.NewTicker(5 * time.Millisecond)
		defer poll.Stop()
		for {
			var blocked bool
			err := mig.QueryRowContext(waitCtx, `SELECT EXISTS(SELECT FROM pg_catalog.pg_stat_activity
				WHERE application_name=$1 AND $2=ANY(pg_catalog.pg_blocking_pids(pid)))`, runtimeApp, gatePID).Scan(&blocked)
			if err != nil {
				t.Fatal("owner request did not wait on this fixture blocker", err)
			}
			if blocked {
				break
			}
			select {
			case r := <-pending:
				joined = true
				t.Fatalf("owner request returned before reaching the fixture blocker: code=%d err=%v", r.httpCode, r.err)
			case <-waitCtx.Done():
				t.Fatal("owner request did not reach the fixture blocker")
			case <-poll.C:
			}
		}
		stopWait()
		logoutCtx, stopLogout := context.WithTimeout(raceCtx, time.Second)
		defer stopLogout()
		logout := request(logoutCtx, ownerHost, http.MethodPost, "/api/auth/logout", "", true)
		requireCode(logout, http.StatusOK)
		var loggedOut struct {
			Data struct {
				State string `json:"state"`
			} `json:"data"`
		}
		if json.Unmarshal(logout.body, &loggedOut) != nil || loggedOut.Data.State != "anonymous" {
			t.Fatal("ordinary owner logout did not confirm session revocation")
		}
		if err := gate.Rollback(); err != nil {
			t.Fatal("failed to release this fixture blocker after logout", err)
		}

		assertRevoked := func(r reply) {
			t.Helper()
			checkCSVDenied(r, http.StatusForbidden)
			var wire map[string]json.RawMessage
			var reason map[string]string
			if r.header.Get("Cache-Control") != "no-store" || json.Unmarshal(r.body, &wire) != nil ||
				len(wire) != 2 || string(wire["code"]) != "403" || json.Unmarshal(wire["error"], &reason) != nil ||
				len(reason) != 1 || reason["code"] != "auth.session_expired" {
				t.Fatal("revoked session did not receive the exact non-cacheable, aggregate-free error")
			}
		}
		select {
		case r := <-pending:
			joined = true
			assertRevoked(r)
		case <-raceCtx.Done():
			t.Fatal("in-flight revoked-session response did not complete")
		}
		assertRevoked(request(raceCtx, ownerHost, http.MethodGet, target, "", true))
		// The previous request is joined before replacing the old cookie/CSRF
		// in the same fixture client. Both control projects remain readable.
		loginOwner()
		check("a", day1, day2, 1, 0, 0, 0)
		check("b", day1, day2, 3, 1, 1, 0)
		t.Log("stock checkout analytics withheld the in-flight aggregate after ordinary logout; fresh owner session restored scoped reads")
		t.Log("stock owner checkout analytics exported one scoped CSV with unknown readiness and refused an in-flight CSV after logout")
	}()

	// The same API and historical amounts stay readable as the stock role
	// gains the optional delegated evidence/profile 17 and preview tail 18.
	for _, n := range []int{17, 18} {
		server.Close()
		checkProfile(n)
		server = startHTTP()
		loginOwner()
		check("a", day1, day2, 1, 0, 0, 0)
		check("b", day1, day2, 3, 1, 1, 0)
	}
	var preserved bool
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM huetix_m0.payment_effects WHERE project_id=$1)=3 AND
		(SELECT signed_body=$2 FROM huetix_m0.callback_outbox WHERE trade_id=$3) AND
		(SELECT count(*) FROM huetix_m0.callback_delivery WHERE state='delivered')=1`,
		proj("b"), lease.Message.Body, trade(3)).Scan(&preserved); err != nil || !preserved {
		t.Fatal("finance and frozen bytes must remain unchanged by analytics and later profiles", err)
	}
}

type checkoutStockPlanStats struct {
	Visited float64
	Blocks  float64
}

// This is an actual execution plan of the same embedded query used by the
// handler in schema 16, not a simplified SELECT nor wall-time SLA.
func explainStockCheckoutB(t *testing.T, ctx context.Context, db *sql.DB, project, username, from, to string) checkoutStockPlanStats {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL jit=off"); err != nil {
		t.Fatal(err)
	}
	fromTime, err := time.Parse(time.RFC3339, from)
	if err != nil {
		t.Fatal(err)
	}
	toTime, err := time.Parse(time.RFC3339, to)
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+stockCheckoutAnalyticsSQL,
		project, username, fromTime, toTime, time.Now().UTC()).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	type node struct {
		Relation string  `json:"Relation Name"`
		Actual   float64 `json:"Actual Rows"`
		Loops    float64 `json:"Actual Loops"`
		Removed  float64 `json:"Rows Removed by Filter"`
		Recheck  float64 `json:"Rows Removed by Index Recheck"`
		Hit      float64 `json:"Shared Hit Blocks"`
		Read     float64 `json:"Shared Read Blocks"`
		Plans    []node  `json:"Plans"`
	}
	var output []struct{ Plan node }
	if err := json.Unmarshal(raw, &output); err != nil || len(output) != 1 {
		t.Fatal("unexpected analyzer plan", err)
	}
	var stats checkoutStockPlanStats
	var visit func(node)
	visit = func(n node) {
		if n.Relation == "orders" || n.Relation == "payment_effects" || n.Relation == "callback_outbox" || n.Relation == "settlement_results" {
			stats.Visited += (n.Actual + n.Removed + n.Recheck) * n.Loops
			stats.Blocks += n.Hit + n.Read
		}
		for _, child := range n.Plans {
			visit(child)
		}
	}
	visit(output[0].Plan)
	if stats.Visited == 0 || stats.Blocks == 0 {
		t.Fatal("fixture did not collect actual relation visits")
	}
	return stats
}

func seedStockCheckoutHistory(t *testing.T, ctx context.Context, db *sql.DB, project, recipient string) {
	t.Helper()
	// Rows are deliberately old and use synthetic immutable callback bytes.
	// Paid fixture controls in the actual cohort go through the stock worker.
	const insertOrder = `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
		payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
		payment_url,start_height,callback_version,created_at,expires_at,status)
		SELECT 'I'||lpad(g::text,17,'0'),$1,'history-'||g,56,$2,$3,1000000000000000000+g,1,1,
		   (1000000000000000000+g)*0.000000000000000001,'legacy-half-up18','synthetic-history',
		   '2022-01-01 00:00:00Z','https://pay.example.org/pay/history',1,1,'2022-01-01 00:00:00Z',
		   '2022-01-01 00:20:00Z',CASE WHEN g%2=0 THEN 'paid' ELSE 'expired' END
		FROM generate_series(1000,21479) g`
	const insertSource = `INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,
		raw_amount,block_hash,block_height,block_time,tx_index,global_index,state)
		SELECT 56,'0x'||lpad(to_hex(g),64,'0'),0,$1,'[]','fixture','fixture',$2,
		  1000000000000000000+g,'fixture',g+1,1640995201,0,0,'settled' FROM generate_series(1000,21479,2) g`
	const insertEffects = `INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
		SELECT 'history-'||g,56,'0x'||lpad(to_hex(g),64,'0'),0,$1,'I'||lpad(g::text,17,'0')
		FROM generate_series(1000,21479,2) g`
	const insertOutbox = `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
		SELECT e.event_id,e.project_id,e.trade_id,'https://merchant.example.org','project-callback','1',decode('ab','hex')
		FROM huetix_m0.payment_effects e WHERE e.project_id=$1`
	const insertResults = `INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
		SELECT e.chain_id,e.tx_hash,e.ordinal,'booked',e.project_id,e.trade_id,e.event_id FROM huetix_m0.payment_effects e WHERE e.project_id=$1`
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i, step := range []struct {
		stmt string
		args []any
	}{{insertOrder, []any{project, orderstore.TokenContract, recipient}}, {insertSource, []any{orderstore.TokenContract, recipient}},
		{insertEffects, []any{project}}, {insertOutbox, []any{project}}, {insertResults, []any{project}}} {
		if _, err := tx.ExecContext(ctx, step.stmt, step.args...); err != nil {
			t.Fatalf("seed stock history operation %d: %v", i+1, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
