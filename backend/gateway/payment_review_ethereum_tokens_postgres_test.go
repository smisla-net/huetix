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
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"golang.org/x/crypto/bcrypt"
)

func TestEthereumTokenReviewThroughStockHTTPAndPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_ETH_TOKEN_REVIEW_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked network-isolated PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-eth-token-review-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated Ethereum token review database socket")
	}
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	const dbName = "huetix_eth_token_review_fixture"
	const runner = "eth_token_review_fixture_runtime"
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
		  AND shobj_description(oid,'pg_database')='huetix-test:eth-token-review:isolated-v1'
		  FROM pg_database WHERE datname=current_database()`, role, dbName).Scan(&marked)
		if err != nil || !marked {
			t.Fatalf("unmarked or non-virgin Ethereum token review fixture: %v", err)
		}
		return d
	}
	mig, db := open("eth_token_review_fixture_migrate"), open(runner)
	steps := EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	if err := database.Migrate(ctx, mig, runner, steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	execOn := func(q *sql.DB, sqlText string, args ...any) {
		t.Helper()
		if _, err := q.ExecContext(ctx, sqlText, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) { t.Helper(); execOn(db, q, args...) }
	const username = "fixture-eth-token-review-owner"
	const password = "fixture-only-password"
	const origin = "https://owner.example.org"
	project := func(id string) string { return "prj_" + strings.Repeat(id, 32) }
	addr := func(id string) string { return "0x" + strings.Repeat(id, 40) }
	hash := func(id string) string { return "0x" + strings.Repeat(id, 64) }
	var scopes []ethScope
	start, end := int64(100), int64(101)
	for _, id := range []string{"a", "b", "c"} {
		login := username
		if id == "c" {
			login = "different-owner"
		}
		exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'fixture')`, project(id), login)
		exec(`INSERT INTO huetix_m0.eth_recipients(recipient_hex,project_id,recipient_display) VALUES($1,$2,$1)`, addr(id), project(id))
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile)
		  VALUES($1,1,'https://merchant.example.org/callback','fixture-only-signing-key','epusdt-ethereum-v1')`, project(id))
		for _, method := range []string{ethrail.USDT, ethrail.USDC} {
			exec(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash)
			  VALUES($1,$2,$3,$3,$4)`, method, addr(id), start, hash("8"))
			scopes = append(scopes, ethScope{method, addr(id)})
		}
	}
	// Keep A's original permanent address, but no longer select it live.
	exec(`INSERT INTO huetix_m0.eth_recipients(recipient_hex,project_id,recipient_display) VALUES($1,$2,$1)`, addr("d"), project("a"))
	exec(`UPDATE huetix_m0.projects SET current_eth_recipient=$1 WHERE id=$2`, addr("d"), project("a"))
	created := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	at := created.Add(time.Minute)
	addOrder := func(p, id, method, price string, createdAt time.Time) {
		t.Helper()
		tok, ok := ethrail.Lookup(method)
		if !ok {
			t.Fatal("fixture token unknown")
		}
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,
		  amount_policy,quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
		  eth_recipient_hex,eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile)
		  VALUES($1,$2,$1,$3,$4::text::numeric*1000000,$4::text::numeric,'ethereum-token-cent-allocation-v1',
		    $5,$6,'https://pay.example.org/pay',1,$6,$6::timestamptz+interval '1200 seconds','waiting',
		    $7,$7,100,1,$4::text::numeric,0,$4::text::numeric,'epusdt-ethereum-v1')`, id, project(p), method, price, tok.QuoteSource, createdAt, addr(p))
	}
	// Exercise an otherwise unusual historical ambiguity without changing allocation.
	addOrder("a", "amb-A-one", ethrail.USDT, "0.11", created)
	addOrder("a", "amb-A-two", ethrail.USDT, "0.11", created)
	addOrder("a", "book-A", ethrail.USDC, "0.12", created)

	var events []ethsource.Event
	event := func(id, mark, method, raw string, txIndex, ordinal int) {
		t.Helper()
		tok, ok := ethrail.Lookup(method)
		if !ok {
			t.Fatal("fixture token unknown")
		}
		events = append(events, ethsource.Event{TxHash: hash(mark), BlockHash: hash("9"), Contract: tok.Contract,
			From: addr("f"), To: addr(id), Raw: raw, Height: end, Time: at.Unix(), TxIndex: int64(txIndex),
			LogIndex: int64(100*txIndex + ordinal), Ordinal: ordinal})
	}
	const precise = "12345678901234567890123456789"
	event("a", "1", ethrail.USDT, "110000", 1, 2)
	event("b", "1", ethrail.USDC, "130000", 1, 7)
	event("a", "1", ethrail.USDC, "120000", 1, 12) // already booked sibling
	event("a", "2", ethrail.USDC, precise, 2, 1)
	event("a", "3", ethrail.USDT, "500001", 3, 1) // forged project after committed inbox
	event("a", "4", ethrail.USDT, "500002", 4, 1)
	for i := range 51 {
		event("a", "5", ethrail.USDT, "500003", 5, i)
	}
	event("b", "5", ethrail.USDC, "500004", 5, 70)
	// Synthetic events enter only after the existing exact scanner's verification
	// boundary. The actual stock atomic commit moves all method/address watches.
	rt := &ethRuntime{db: db, qualified: map[string]string{ethrail.USDT: "fixture-verified-usdt", ethrail.USDC: "fixture-verified-usdc"}}
	finalized := ethsource.Header{Height: end, Time: at.Unix(), Hash: hash("9")}
	heads := ethsource.Heads{Latest: ethsource.Header{Height: 120, Time: at.Add(19 * 12 * time.Second).Unix(), Hash: hash("7")}, Finalized: finalized}
	if err := rt.commitRange(ctx, ethCohort{height: start, hash: hash("8"), scopes: scopes}, heads, finalized, events); err != nil {
		t.Fatal(err)
	}
	// Wrong project is permitted for an unassigned d row alone, never for the projection.
	exec(`INSERT INTO huetix_m0.eth_dispositions(network,tx_id,event_kind,event_index,disposition,project_id)
	  VALUES('ethereum-mainnet',$1,'erc20_log',1,'unmatched',$2)`, hash("3"), project("b"))
	for i := 0; ; i++ {
		worked, err := settlement.SettleEthereumNext(ctx, db)
		if err != nil || i > 100 {
			t.Fatalf("stock settlement/replay failed at %d: %v", i, err)
		}
		if !worked {
			break
		}
	}
	// Subsequent equal-amount order is not retroactively assigned to B's
	// historical unmatched event, whose original decision is immutable.
	addOrder("b", "later-B-usdc", ethrail.USDC, "0.13", created.Add(55*time.Minute))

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
	var coherent bool
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects)=1
	  AND (SELECT count(*) FROM huetix_m0.callback_outbox)=1
	  AND EXISTS(SELECT 1 FROM huetix_m0.orders WHERE trade_id='book-A' AND status='paid')
	  AND EXISTS(SELECT 1 FROM huetix_m0.payment_effects WHERE eth_tx_id=$1 AND eth_event_index=12)`, hash("1")).Scan(&coherent)
	if err != nil || !coherent {
		t.Fatalf("booked sibling not present: %v", err)
	}

	pw, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := NewHTTP(db, HTTPConfig{OwnerOrigin: origin, CheckoutOrigin: "https://pay.example.org", Username: username,
		PasswordHash: string(pw), OwnerAssets: fstest.MapFS{
			"owner-cookie.html":               {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)},
			"assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")},
		}}, PaymentServices{}) // No payment runtime or provider needed for historical review.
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
			t.Fatalf("review route expected %d no-store, got %d: %s", code, w.Code, w.Body.String())
		}
		if method == http.MethodPost && code == 200 && len(w.Result().Cookies()) == 1 {
			cookie = w.Result().Cookies()[0]
		}
		return w.Body.Bytes()
	}
	path := func(id string) string {
		return "/api/admin/projects/" + project(id) + "/payment-review/ethereum-tokens"
	}
	query := func(mark string) string { return "?tx_id=" + hash(mark) }
	call(http.MethodGet, path("a")+query("1"), nil, false, 403)
	logBody, _ := json.Marshal(map[string]string{"username": username, "password": password})
	login := call(http.MethodPost, "/api/auth/login", logBody, false, 200)
	var auth struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if err = json.Unmarshal(login, &auth); err != nil || len(auth.Data.CSRF) != 64 || cookie == nil {
		t.Fatal("fixture owner login failed")
	}
	call(http.MethodGet, path("a")+query("1"), nil, true, 403)
	csrf = auth.Data.CSRF
	call(http.MethodGet, path("c")+query("1"), nil, true, 404)
	call(http.MethodGet, path("d")+query("1"), nil, true, 404)
	call(http.MethodGet, path("a"), nil, true, 400)
	call(http.MethodGet, path("a")+query("1")+"&tx_id="+hash("1"), nil, true, 400)
	read := func(id, mark string, more bool) []map[string]any {
		t.Helper()
		data := call(http.MethodGet, path(id)+query(mark), nil, true, 200)
		for _, canary := range []string{"fixture-only", addr("a"), addr("b"), addr("f"), "book-A", "amb-A-one", "trade_id", "expected_raw", ethrail.USDTContract, ethrail.USDCContract} {
			if bytes.Contains(data, []byte(canary)) {
				t.Fatal("lookup exposed private, order or callback data")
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
		if err := json.Unmarshal(data, &wire); err != nil || wire.Data.Coverage != "saved_ethereum_token_unassigned_by_tx" ||
			wire.Data.Limit != 50 || wire.Data.HasMore != more || wire.Data.Items == nil {
			t.Fatal("unexpected bounded token review response")
		}
		return wire.Data.Items
	}
	check := func(item map[string]any, method, reason, mark, raw string, index int) {
		t.Helper()
		if len(item) != 8 || item["method"] != method || item["disposition"] != reason || item["tx_id"] != hash(mark) ||
			item["event_kind"] != "erc20_log" || item["event_index"] != float64(index) || item["received_at"] != at.Format(time.RFC3339) ||
			item["observed_raw"] != raw || item["asset_decimals"] != float64(6) {
			t.Fatalf("incorrect exact event projection: %+v", item)
		}
	}
	a, b := read("a", "1", false), read("b", "1", false)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("same tx did not isolate A/B and booked sibling: %d/%d", len(a), len(b))
	}
	check(a[0], ethrail.USDT, "ambiguous", "1", "110000", 2)
	check(b[0], ethrail.USDC, "unmatched", "1", "130000", 7)
	p := read("a", "2", false)
	if len(p) != 1 || len(read("b", "2", false)) != 0 {
		t.Fatal("exact precision A item crossed projects or was discarded")
	}
	check(p[0], ethrail.USDC, "unmatched", "2", precise, 1)
	if len(read("a", "3", false)) != 0 || len(read("b", "3", false)) != 0 {
		t.Fatal("forged project disposition was exposed")
	}
	if len(read("a", "6", false)) != 0 || len(read("b", "6", false)) != 0 {
		t.Fatal("unknown tx invented evidence")
	}
	allA, onlyB := read("a", "5", true), read("b", "5", false)
	if len(allA) != 50 || len(onlyB) != 1 {
		t.Fatal("lookahead counted another project's logs")
	}
	check(allA[0], ethrail.USDT, "unmatched", "5", "500003", 0)
	check(allA[49], ethrail.USDT, "unmatched", "5", "500003", 49)
	check(onlyB[0], ethrail.USDC, "unmatched", "5", "500004", 70)

	// Persistent proof/ownership contradictions must fail closed. None of
	// these fixture-only inconsistencies can change the saved effect.
	exec(`UPDATE huetix_m0.eth_scan_watch SET cursor_hash=$1 WHERE (method,recipient_hex)=($2,$3)`, hash("0"), ethrail.USDT, addr("a"))
	if len(read("a", "4", false)) != 0 || len(read("b", "1", false)) != 1 {
		t.Fatal("mismatched cursor hash leaked or suppressed an unrelated watch")
	}
	exec(`UPDATE huetix_m0.eth_scan_watch SET cursor_hash=$1,held=true WHERE (method,recipient_hex)=($2,$3)`, hash("9"), ethrail.USDT, addr("a"))
	if len(read("a", "1", false)) != 0 || len(read("a", "2", false)) != 1 {
		t.Fatal("scoped hold crossed asset boundaries")
	}
	exec(`UPDATE huetix_m0.eth_scan_watch SET finalized_time=finalized_time-1 WHERE (method,recipient_hex)=($1,$2)`, ethrail.USDC, addr("b"))
	if len(read("b", "1", false)) != 0 {
		t.Fatal("mismatched saved finalized timestamp leaked")
	}
	exec(`UPDATE huetix_m0.eth_scan_watch SET finalized_time=finalized_time+1,checked_epoch=NULL WHERE (method,recipient_hex)=($1,$2)`, ethrail.USDC, addr("b"))
	if len(read("b", "1", false)) != 0 {
		t.Fatal("unstamped coverage leaked")
	}
	exec(`UPDATE huetix_m0.eth_scan_watch SET checked_epoch='fixture-verified-usdc' WHERE (method,recipient_hex)=($1,$2)`, ethrail.USDC, addr("b"))
	execOn(mig, `UPDATE huetix_m0.evm_address_owners SET project_id=$1 WHERE address=$2`, project("a"), addr("b"))
	if len(read("b", "1", false)) != 0 {
		t.Fatal("independently mismatched permanent owner leaked")
	}
	if after := financial(); after != before {
		t.Fatal("read changed orders, effects, outbox or delivery")
	}
}
