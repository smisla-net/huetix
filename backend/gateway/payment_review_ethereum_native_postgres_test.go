package gateway

import (
	"bytes"
	"context"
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
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"golang.org/x/crypto/bcrypt"
)

func TestEthereumNativeReviewThroughStockHTTPAndPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_ETH_NATIVE_REVIEW_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked network-isolated PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-eth-native-review-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated native ETH review database socket")
	}
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	const dbName = "huetix_eth_native_review_fixture"
	const runner = "eth_native_review_fixture_runtime"
	open := func(role string) *sql.DB {
		t.Helper()
		d, e := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable", socket, role, dbName))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = d.Close() })
		var ok bool
		e = d.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()=$2
		  AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
		  AND to_regnamespace('huetix_m0') IS NULL
		  AND shobj_description(oid,'pg_database')='huetix-test:eth-native-review:isolated-v1'
		  FROM pg_database WHERE datname=current_database()`, role, dbName).Scan(&ok)
		if e != nil || !ok {
			t.Fatalf("unmarked or non-virgin native ETH review fixture: %v", e)
		}
		return d
	}
	mig, db := open("eth_native_review_fixture_migrate"), open(runner)
	steps := EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(steps) != 17 {
		t.Fatalf("unexpected profile length %d", len(steps))
	}
	migrate := func(n int) {
		t.Helper()
		if e := database.Migrate(ctx, mig, runner, steps[:n]); e != nil {
			t.Fatal(e)
		}
		if e := database.CheckRuntime(ctx, db, steps[:n]); e != nil {
			t.Fatal(e)
		}
	}
	migrate(16)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	const username = "fixture-native-review-owner"
	const password = "fixture-only-password"
	const origin = "https://owner.example.org"
	project := func(id string) string { return "prj_" + strings.Repeat(id, 32) }
	addr := func(id string) string { return "0x" + strings.Repeat(id, 40) }
	hash := func(id string) string { return "0x" + strings.Repeat(id, 64) }
	created := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	at := created.Add(time.Minute)
	startTime := at.Add(-12 * time.Second)
	for _, id := range []string{"a", "b", "c", "d"} {
		owner := username
		if id == "d" {
			owner = "fixture-foreign-owner"
		}
		exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'fixture')`, project(id), owner)
		exec(`INSERT INTO huetix_m0.eth_recipients(recipient_hex,project_id,recipient_display) VALUES($1,$2,$1)`, addr(id), project(id))
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile)
		  VALUES($1,1,'https://merchant.example.org/callback','fixture-only-signing-key','epusdt-ethereum-v1')`, project(id))
	}
	// A retains an older watched recipient; C has no watch or retained invoice.
	exec(`INSERT INTO huetix_m0.eth_recipients(recipient_hex,project_id,recipient_display) VALUES($1,$2,$1)`, addr("e"), project("a"))
	exec(`UPDATE huetix_m0.projects SET current_eth_recipient=$1 WHERE id=$2`, addr("e"), project("a"))
	for _, id := range []string{"a", "b"} {
		exec(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash,native_cursor_time)
		  VALUES('ethereum.eth',$1,100,100,$2,$3)`, addr(id), hash("8"), startTime.Unix())
	}
	addOrder := func(p, id, amount, usd string) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
		  quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
		  eth_recipient_hex,eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile)
		  VALUES($1,$2,$1,'ethereum.eth',$3::text::numeric*1000000000000000000,$4::text::numeric,
		    'ethereum-native-micro-allocation-v1','kraken-spot-eth-usd-eth-v1',$5,'https://pay.example.org/pay',1,
		    $5,$5::timestamptz+interval '1200 seconds','waiting',$6,$6,100,2000,$3::text::numeric,0,$3::text::numeric,'epusdt-ethereum-v1')`,
			id, project(p), amount, usd, created, addr(p))
	}
	addOrder("b", "amb-B-one", "0.000050", "0.10")
	addOrder("b", "amb-B-two", "0.000050", "0.10")
	addOrder("a", "book-A", "0.000060", "0.12")
	const precise = "12345678901234567890123456789"
	event := func(id, mark, raw string, index int64, state ethnative.Disposition, reason string) ethnative.Event {
		e := ethnative.Event{TxHash: hash(mark), BlockHash: hash("9"), From: addr("f"), To: addr(id), Raw: raw,
			Height: 101, Time: at.Unix(), TxIndex: index, Type: 2, GasLimit: 21000, GasUsed: 21000, Disposition: state, Reason: reason}
		if state == ethnative.Unsupported {
			e.Type = 4
			e.GasLimit = 42000
		}
		return e
	}
	end := ethsource.Header{Height: 101, Time: at.Unix(), Hash: hash("9")}
	heads := ethsource.Heads{Latest: ethsource.Header{Height: 120, Time: at.Add(19 * 12 * time.Second).Unix(), Hash: hash("7")}, Finalized: end}
	// Synthetic decoded evidence enters at the existing atomically covered
	// range boundary. The stock native scanner/worker itself is not started.
	rt := &ethRuntime{db: db}
	if e := rt.commitNativeRange(ctx, ethCohort{height: 100, hash: hash("8"), scopes: []ethScope{
		{ethrail.Native, addr("a")}, {ethrail.Native, addr("b")}}}, heads, ethnative.Range{End: end, Events: []ethnative.Event{
		event("a", "1", precise, 0, ethnative.Verified, ""),
		event("b", "2", "50000000000000", 1, ethnative.Verified, ""),
		event("a", "3", "60000000000000", 2, ethnative.Verified, ""),
		event("a", "4", precise, 3, ethnative.Reverted, "receipt_reverted"),
		event("a", "5", precise, 4, ethnative.Unsupported, "outside_profile"),
		event("a", "6", precise, 5, ethnative.Verified, ""),
	}}, "fixture-prior-native-generation"); e != nil {
		t.Fatal(e)
	}
	// Deliberately imperfect nonbooked facts must not defeat final proof or
	// permanent recipient/owner scope.
	for _, fake := range []struct{ mark, owner string }{{"5", "a"}, {"6", "b"}} {
		exec(`INSERT INTO huetix_m0.eth_native_dispositions(tx_id,disposition,project_id)
		  VALUES($1,'unmatched',$2)`, hash(fake.mark), project(fake.owner))
	}
	for i := 0; ; i++ {
		worked, e := settlement.SettleEthereumNativeNext(ctx, db)
		if e != nil || i > 10 {
			t.Fatalf("stock native settlement failed at %d: %v", i, e)
		}
		if !worked {
			break
		}
	}
	status := func() string {
		t.Helper()
		var result string
		e := db.QueryRowContext(ctx, `SELECT concat(
		  (SELECT count(*) FROM huetix_m0.orders WHERE status='paid'), '/',
		  (SELECT count(*) FROM huetix_m0.payment_effects), '/',
		  (SELECT count(*) FROM huetix_m0.callback_outbox), '/',
		  (SELECT count(*) FROM huetix_m0.callback_delivery), '/',
		  (SELECT md5(encode(signed_body,'hex')) FROM huetix_m0.callback_outbox WHERE trade_id='book-A'))`).Scan(&result)
		if e != nil {
			t.Fatal(e)
		}
		return result
	}
	initial := status()
	if !strings.HasPrefix(initial, "1/1/1/0/") || len(initial) != 40 {
		t.Fatal("expected one exact stock booking and frozen callback")
	}

	pw, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := NewHTTP(db, HTTPConfig{OwnerOrigin: origin, CheckoutOrigin: "https://pay.example.org", Username: username,
		PasswordHash: string(pw), OwnerAssets: fstest.MapFS{
			"owner-cookie.html":               {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)},
			"assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")},
		}}, PaymentServices{}) // No issuing, retained-runtime configuration or provider calls.
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	csrf := ""
	call := func(method, path string, body []byte, withCookie bool, code int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
		req.Header.Set("Origin", origin)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if withCookie && cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("expected review %d/no-store, got %d: %s", code, w.Code, w.Body.String())
		}
		if method == http.MethodPost && code == 200 && len(w.Result().Cookies()) == 1 {
			cookie = w.Result().Cookies()[0]
		}
		return w.Body.Bytes()
	}
	path := func(id string) string {
		return "/api/admin/projects/" + project(id) + "/payment-review/ethereum-native"
	}
	query := func(mark string) string { return "?tx_id=" + hash(mark) }
	call(http.MethodGet, path("a")+query("1"), nil, false, 403)
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	login := call(http.MethodPost, "/api/auth/login", body, false, 200)
	var auth struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if e := json.Unmarshal(login, &auth); e != nil || len(auth.Data.CSRF) != 64 || cookie == nil {
		t.Fatal("fixture owner login failed")
	}
	call(http.MethodGet, path("a")+query("1"), nil, true, 403)
	csrf = auth.Data.CSRF
	call(http.MethodGet, path("d")+query("1"), nil, true, 404)
	call(http.MethodGet, path("a"), nil, true, 400)
	call(http.MethodGet, path("a")+query("1")+"&tx_id="+hash("1"), nil, true, 400)
	read := func(id, mark string) ([]map[string]any, string) {
		t.Helper()
		data := call(http.MethodGet, path(id)+query(mark), nil, true, 200)
		for _, canary := range []string{"fixture-only", addr("a"), addr("b"), addr("f"), "book-A", "amb-B-one", "trade_id", "expected_raw", "event_index"} {
			if bytes.Contains(data, []byte(canary)) {
				t.Fatal("native lookup leaked source, order or non-native ordinal fields")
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
		if e := json.Unmarshal(data, &wire); e != nil || wire.Data.Coverage != "saved_ethereum_native_unassigned_by_tx" ||
			wire.Data.Limit != 1 || wire.Data.HasMore || wire.Data.Items == nil || len(wire.Data.Items) > 1 {
			t.Fatal("unexpected native review envelope")
		}
		return wire.Data.Items, string(data)
	}
	check := func(id, mark, disp, raw string) string {
		t.Helper()
		items, body := read(id, mark)
		if len(items) != 1 {
			t.Fatalf("expected one %s/%s", id, mark)
		}
		i := items[0]
		if len(i) != 7 || i["method"] != ethrail.Native || i["disposition"] != disp || i["tx_id"] != hash(mark) || i["event_kind"] != "native_transfer" ||
			i["received_at"] != at.Format(time.RFC3339) || i["observed_raw"] != raw || i["asset_decimals"] != float64(18) {
			t.Fatalf("incorrect native event projection: %+v", i)
		}
		return body
	}
	empty := func(id, mark string) {
		t.Helper()
		if i, _ := read(id, mark); len(i) != 0 {
			t.Fatalf("unexpected native evidence %s/%s", id, mark)
		}
	}
	a16 := check("a", "1", "unmatched", precise)
	b16 := check("b", "2", "ambiguous", "50000000000000")
	empty("a", "2")
	empty("b", "1")
	empty("c", "1")
	for _, mark := range []string{"3", "4", "5", "6", "0"} {
		empty("a", mark)
	}
	empty("b", "6")
	exec(`UPDATE huetix_m0.eth_scan_watch SET native_cursor_time=native_cursor_time-1 WHERE (method,recipient_hex)=('ethereum.eth',$1)`, addr("a"))
	empty("a", "1")
	check("b", "2", "ambiguous", "50000000000000")
	exec(`UPDATE huetix_m0.eth_scan_watch SET native_cursor_time=native_cursor_time+1,held=true WHERE (method,recipient_hex)=('ethereum.eth',$1)`, addr("a"))
	empty("a", "1")
	check("b", "2", "ambiguous", "50000000000000")
	exec(`UPDATE huetix_m0.eth_scan_watch SET held=false WHERE (method,recipient_hex)=('ethereum.eth',$1)`, addr("a"))
	if status() != initial {
		t.Fatal("read changed ordinary ETH payments or delivery")
	}

	// Optional step 17 must not alter either ordinary booking or the read.
	migrate(17)
	if check("a", "1", "unmatched", precise) != a16 || check("b", "2", "ambiguous", "50000000000000") != b16 || status() != initial {
		t.Fatal("schema 17 changed ordinary native review or its neighboring booking")
	}
}
