package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
	"golang.org/x/crypto/bcrypt"
)

func TestTRONPaymentReviewThroughStockHTTPAndPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_TRON_REVIEW_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked network-isolated PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-tron-review-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated TRON review database socket")
	}
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	const dbName = "huetix_tron_review_fixture"
	const runner = "tron_review_fixture_runtime"
	open := func(role string) *sql.DB {
		t.Helper()
		d, err := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable", socket, role, dbName))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		var marked bool
		err = d.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()=$2
		  AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
		  AND to_regnamespace('huetix_m0') IS NULL
		  AND shobj_description(oid,'pg_database')='huetix-test:tron-review:isolated-v1'
		  FROM pg_database WHERE datname=current_database()`, role, dbName).Scan(&marked)
		if err != nil || !marked {
			t.Fatalf("unmarked or non-virgin TRON review fixture: %v", err)
		}
		return d
	}
	mig, db := open("tron_review_fixture_migrate"), open(runner)
	steps := ExtendedRuntimeMigrations(true, true, true)
	if err := database.Migrate(ctx, mig, runner, steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const ownerLogin = "fixture-tron-review-owner"
	const password = "fixture-only-password"
	const origin = "https://owner.example.org"
	project := func(id string) string { return "prj_" + strings.Repeat(id, 32) }
	fact := func(id string) string { return strings.Repeat(id, 64) }
	hex := func(id string) string { return "41" + strings.Repeat(id, 40) }
	addr := func(id string) tron.Address {
		t.Helper()
		a, err := tron.ParseAddress(hex(id))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	created := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	at := created.Add(time.Minute + 123*time.Millisecond)
	start := created.Add(-time.Minute).UnixMilli()
	for _, id := range []string{"a", "b", "c"} {
		login := ownerLogin
		if id == "c" {
			login = "different-owner"
		}
		exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'fixture')`, project(id), login)
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,tron_profile)
	       VALUES($1,1,'https://merchant.example.org/callback','fixture-only-signing-key','epusdt-tron-amount-v1')`, project(id))
		exec(`INSERT INTO huetix_m0.tron_recipients(recipient_hex,project_id,recipient_base58) VALUES($1,$2,$3)`, hex(id), project(id), addr(id).Base58)
		for _, method := range []string{tronrail.TRX, tronrail.USDT} {
			exec(`INSERT INTO huetix_m0.tron_scan_watch(method,recipient_hex,start_height,start_id,start_ms,frontier_ms,head_height,head_ms,head_id)
			  VALUES($1,$2,100,$3,$4,$4,100,$4,$3)`, method, hex(id), fact("8"), start)
		}
	}
	// A's project currently uses a different address. The prior one remains A's.
	exec(`INSERT INTO huetix_m0.tron_recipients(recipient_hex,project_id,recipient_base58) VALUES($1,$2,$3)`, hex("d"), project("a"), addr("d").Base58)
	exec(`UPDATE huetix_m0.projects SET current_tron_recipient=$1 WHERE id=$2`, hex("d"), project("a"))
	order := func(id, price string) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders (trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
		  quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
		  tron_recipient_hex,tron_recipient_base58,tron_start_height,tron_rate,tron_base,tron_adjustment,tron_amount,tron_callback_profile)
		  VALUES($1,$2,$1,'usdt.trc20',$3::text::numeric*1000000,$3::text::numeric,'tron-asset-cent-allocation-v1',
		  'fixture',$4,'https://pay.example.org/pay',1,$4,$4::timestamptz+interval '1200 seconds','waiting',
		  $5,$6,100,1,$3::text::numeric,0,$3::text::numeric,'epusdt-tron-amount-v1')`, id, project("a"), price, created, hex("a"), addr("a").Base58)
	}
	// Synthetic ambiguous historical state to exercise the stock fail-closed
	// handler. Production allocation still prevents concurrent exact reuse.
	order("ambiguity-A-one", "0.11")
	order("ambiguity-A-two", "0.11")
	order("book-A", "0.12")
	kind := func(method string) string {
		if method == tronrail.TRX {
			return "native_transfer"
		}
		return "trc20_log"
	}
	job := func(id, marker, method string) {
		t.Helper()
		hash := sha256.Sum256([]byte("synthetic-verified-receipt-set-" + id + marker + method))
		exec(`INSERT INTO huetix_m0.tron_receipt_jobs(method,recipient_hex,tx_id,windows,state,checked_at,check_time_ms,result_hash)
		  VALUES($1,$2,$3,int8multirange(int8range($4::bigint-100,$4::bigint+100,'[)')),'verified',clock_timestamp(),$4,$5)`,
			method, hex(id), fact(marker), at.UnixMilli(), hash[:])
	}
	event := func(id, marker, method, raw string, index int) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.tron_inbox(network,tx_id,event_kind,event_index,method,recipient_hex,sender_hex,amount_raw,
		  block_number,block_id,block_time_ms,source_profile)
		  VALUES('tron-mainnet',$1,$2,$3,$4,$5,$6,$7::text::numeric,101,$8,$9,'trongrid-account-solidified-v1')`,
			fact(marker), kind(method), index, method, hex(id), hex("f"), raw, fact("9"), at.UnixMilli())
	}
	const exactUSDT = "12345678901234567890123456789"
	const exactTRX = "9223372036854775807"
	job("a", "1", tronrail.USDT)
	job("b", "1", tronrail.USDT)
	event("a", "1", tronrail.USDT, "110000", 2)
	event("b", "1", tronrail.USDT, exactUSDT, 7)
	event("a", "1", tronrail.USDT, "120000", 12) // one real stock booking on another ordinal
	job("a", "2", tronrail.TRX)
	event("a", "2", tronrail.TRX, exactTRX, 0)
	job("a", "3", tronrail.USDT)
	event("a", "3", tronrail.USDT, "500001", 1)
	// A schema-valid forged disposition project must be sent to neither tenant.
	exec(`INSERT INTO huetix_m0.tron_dispositions(network,tx_id,event_kind,event_index,disposition,project_id)
	  VALUES('tron-mainnet',$1,'trc20_log',1,'unmatched',$2)`, fact("3"), project("b"))
	job("a", "4", tronrail.USDT)
	event("a", "4", tronrail.USDT, "500002", 1)
	job("a", "5", tronrail.USDT)
	event("a", "5", tronrail.USDT, "500003", 1)
	job("a", "6", tronrail.USDT)
	event("a", "6", tronrail.USDT, "500004", 1)
	job("a", "7", tronrail.USDT)
	job("b", "7", tronrail.USDT)
	for i := range 51 {
		event("a", "7", tronrail.USDT, "500005", i)
	}
	event("b", "7", tronrail.USDT, "500006", 100)
	for i := 0; ; i++ {
		worked, err := settlement.SettleTRONNext(ctx, db)
		if err != nil || i > 100 {
			t.Fatalf("stock settlement/replay failed at %d: %v", i, err)
		}
		if !worked {
			break
		}
	}
	// These facts used an exact receipt previously; current proof is not clear.
	exec(`UPDATE huetix_m0.tron_receipt_jobs SET state='pending' WHERE tx_id=$1`, fact("4"))
	exec(`INSERT INTO huetix_m0.tron_scan_incidents(method,recipient_hex,tx_id,reason)
	  VALUES('usdt.trc20',$1,$2,'immutable_receipt_conflict')`, hex("a"), fact("5"))
	exec(`UPDATE huetix_m0.tron_receipt_jobs SET check_time_ms=check_time_ms+1 WHERE tx_id=$1`, fact("6"))
	financial := func() string {
		t.Helper()
		var digest string
		err := db.QueryRowContext(ctx, `SELECT jsonb_build_object(
		  'orders',(SELECT jsonb_agg(to_jsonb(o) ORDER BY trade_id) FROM huetix_m0.orders o),
		  'effects',(SELECT jsonb_agg(to_jsonb(e) ORDER BY event_id) FROM huetix_m0.payment_effects e),
		  'outbox',(SELECT jsonb_agg(to_jsonb(o) ORDER BY event_id) FROM huetix_m0.callback_outbox o),
		  'delivery',(SELECT count(*) FROM huetix_m0.callback_delivery))::text`).Scan(&digest)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	before := financial()
	var effects, outbox int
	var paid bool
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
	  (SELECT count(*) FROM huetix_m0.callback_outbox),
	  (SELECT status='paid' FROM huetix_m0.orders WHERE trade_id='book-A')`).Scan(&effects, &outbox, &paid)
	if err != nil || effects != 1 || outbox != 1 || !paid {
		t.Fatalf("stock independent booked ordinal not present: %d/%d %t %v", effects, outbox, paid, err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := NewHTTP(db, HTTPConfig{OwnerOrigin: origin, CheckoutOrigin: "https://pay.example.org", Username: ownerLogin,
		PasswordHash: string(hash), OwnerAssets: fstest.MapFS{
			"owner-cookie.html":               {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)},
			"assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")},
		}}, PaymentServices{}) // Historical lookup must not require active issuance/source.
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	csrf := ""
	call := func(method, path string, body []byte, includeCookie bool, code int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
		req.Header.Set("Origin", origin)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if includeCookie && cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("review route expected %d no-store, got %d: %s", code, w.Code, w.Body.String())
		}
		if method == http.MethodPost && code == 200 && len(w.Result().Cookies()) == 1 {
			cookie = w.Result().Cookies()[0]
		}
		return w.Body.Bytes()
	}
	path := func(id string) string { return "/api/admin/projects/" + project(id) + "/payment-review/tron" }
	selectTx := func(id string) string { return "?tx_id=" + fact(id) }
	call(http.MethodGet, path("a")+selectTx("1"), nil, false, 403)
	logBody, _ := json.Marshal(map[string]string{"username": ownerLogin, "password": password})
	login := call(http.MethodPost, "/api/auth/login", logBody, false, 200)
	var auth struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if err = json.Unmarshal(login, &auth); err != nil || len(auth.Data.CSRF) != 64 || cookie == nil {
		t.Fatal("fixture owner login failed")
	}
	call(http.MethodGet, path("a")+selectTx("1"), nil, true, 403)
	csrf = auth.Data.CSRF
	call(http.MethodGet, path("c")+selectTx("1"), nil, true, 404)
	call(http.MethodGet, path("d")+selectTx("1"), nil, true, 404)
	call(http.MethodGet, path("a"), nil, true, 400)
	call(http.MethodGet, path("a")+selectTx("1")+"&tx_id="+fact("1"), nil, true, 400)
	read := func(id, marker string, more bool) []map[string]any {
		t.Helper()
		b := call(http.MethodGet, path(id)+selectTx(marker), nil, true, 200)
		for _, secret := range []string{"fixture-only-signing-key", hex("a"), hex("b"), hex("f"), "ambiguity-A-one", "book-A", "trade_id", "expected_raw"} {
			if bytes.Contains(b, []byte(secret)) {
				t.Fatal("lookup exposed private or invoice data")
			}
		}
		var wire struct {
			Data struct {
				Coverage string           `json:"coverage"`
				Limit    int              `json:"limit"`
				HasMore  bool             `json:"has_more"`
				Items    []map[string]any `json:"items"`
			}
		}
		if err := json.Unmarshal(b, &wire); err != nil || wire.Data.Coverage != "saved_tron_unassigned_by_tx" ||
			wire.Data.Limit != 50 || wire.Data.HasMore != more || wire.Data.Items == nil {
			t.Fatal("unexpected bounded TRON response contract")
		}
		return wire.Data.Items
	}
	check := func(m map[string]any, method, disposition, marker, raw string, index int) {
		t.Helper()
		if len(m) != 8 || m["method"] != method || m["disposition"] != disposition || m["tx_id"] != fact(marker) || m["event_kind"] != kind(method) ||
			m["event_index"] != float64(index) || m["received_at"] != at.Format(time.RFC3339Nano) || m["observed_raw"] != raw || m["asset_decimals"] != float64(6) {
			t.Fatalf("incorrect exact stored-event projection: %+v", m)
		}
	}
	a, b := read("a", "1", false), read("b", "1", false)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("one shared tx must separate A and B despite another booked ordinal: %d/%d", len(a), len(b))
	}
	check(a[0], tronrail.USDT, "ambiguous", "1", "110000", 2)
	check(b[0], tronrail.USDT, "unmatched", "1", exactUSDT, 7)
	native := read("a", "2", false)
	if len(native) != 1 || len(read("b", "2", false)) != 0 {
		t.Fatal("native lookup crossed projects or failed")
	}
	check(native[0], tronrail.TRX, "unmatched", "2", exactTRX, 0)
	for _, mark := range []string{"0", "3", "4", "5", "6"} {
		if len(read("a", mark, false)) != 0 || len(read("b", mark, false)) != 0 {
			t.Fatalf("insufficient/unverified proof returned for case %s", mark)
		}
	}
	lotsA, lotsB := read("a", "7", true), read("b", "7", false)
	if len(lotsA) != 50 || len(lotsB) != 1 {
		t.Fatal("pagination/has_more used another project's rows")
	}
	check(lotsA[0], tronrail.USDT, "unmatched", "7", "500005", 0)
	check(lotsA[49], tronrail.USDT, "unmatched", "7", "500005", 49)
	check(lotsB[0], tronrail.USDT, "unmatched", "7", "500006", 100)
	exec(`UPDATE huetix_m0.tron_receipt_jobs SET state='verified' WHERE tx_id=$1`, fact("4"))
	if restored := read("a", "4", false); len(restored) != 1 {
		t.Fatal("reverified stored history not restored")
	}
	exec(`UPDATE huetix_m0.tron_scan_watch SET held=true WHERE method='usdt.trc20' AND recipient_hex=$1`, hex("a"))
	if len(read("a", "1", false)) != 0 || len(read("b", "1", false)) != 1 {
		t.Fatal("scoped hold leaked or stopped unaffected project")
	}
	exec(`UPDATE huetix_m0.tron_scan_health SET held=true WHERE singleton`)
	if len(read("b", "1", false)) != 0 || len(read("a", "2", false)) != 0 {
		t.Fatal("global hard conflict still showed clean facts")
	}
	if after := financial(); after != before {
		t.Fatal("lookup changed orders, payment effects, frozen outbox or delivery")
	}
}
