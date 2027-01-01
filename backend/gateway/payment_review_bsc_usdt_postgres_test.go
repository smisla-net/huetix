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
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"golang.org/x/crypto/bcrypt"
)

func TestBSCUSDTReviewThroughStockHTTPAndPostgres(t *testing.T) {
	bscUSDTReviewStockFixture(t, false)
}

func TestBSCUSDTLinkedOwnerCaseV16(t *testing.T) {
	bscUSDTReviewStockFixture(t, true)
}

// Each named test requires its own freshly marked database. The V16 case
// adds the ordinary unassigned entrypoint's EVM ownership fact.
func bscUSDTReviewStockFixture(t *testing.T, joined bool) {
	t.Helper()
	socket := os.Getenv("HUETIX_BSC_REVIEW_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked network-isolated PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-bsc-review-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated BSC review database socket")
	}
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	const dbName = "huetix_bsc_review_fixture"
	const runtimeRole = "bsc_review_fixture_runtime"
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
		  AND shobj_description(oid,'pg_database')='huetix-test:bsc-review:isolated-v1'
		  FROM pg_database WHERE datname=current_database()`, role, dbName).Scan(&marked)
		if err != nil || !marked {
			t.Fatalf("unmarked or non-virgin BSC review fixture: %v", err)
		}
		return d
	}
	mig, db := open("bsc_review_fixture_migrate"), open(runtimeRole)
	steps := Migrations()
	if joined {
		steps = EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, false)
		if len(steps) != 16 || steps[15].Name != "ethereum-native-plain" {
			t.Fatal("expected ordinary V16 profile")
		}
	}
	if err = database.Migrate(ctx, mig, runtimeRole, steps); err != nil {
		t.Fatal(err)
	}
	if err = database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const username = "fixture-bsc-review-owner"
	const password = "fixture-only-password"
	const origin = "https://owner.example.org"
	project := func(subject string) string { return "prj_" + strings.Repeat(subject, 32) }
	address := func(subject string) string { return "0x" + strings.Repeat(subject, 40) }
	hash := func(marker string) string { return "0x" + strings.Repeat(marker, 64) }
	created := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	for _, subject := range []string{"a", "b", "c"} {
		admin := username
		if subject == "c" {
			admin = "different-owner"
		}
		exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'fixture')`, project(subject), admin)
		exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height,created_at) VALUES($1,$2,1,$3)`,
			address(subject), project(subject), created.Add(-time.Hour))
		exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,200,$2,true)`, address(subject), hash("1"))
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
		  VALUES($1,1,'https://callback.example.org','fixture-only-callback-signing-key')`, project(subject))
	}
	const first = "1010000000000000000"
	const originalA = "OrderTradeTest0001"
	const second = "1020000000000000000"
	const reused = "1030000000000000000"
	const falsePaid = "1040000000000000000"
	const legacy = "1050000000000000000"
	addOrder := func(subject, id, raw, status, policy string, start time.Time) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders
		  (trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,price_usd,
		   rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,
		   quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status)
		  VALUES($1,$2,$1,56,$3,$4,$5::text::numeric,1,1,
		   $5::text::numeric*0.000000000000000001,0,$5::text::numeric*0.000000000000000001,$6,'fixture',
		   $7::timestamptz,'https://pay.example.org/pay',1,1,$7::timestamptz,$7::timestamptz+interval '20 min',$8)`,
			id, project(subject), scanner.USDT, address(subject), raw, policy, start, status)
	}
	addOrder("a", originalA, first, "waiting", settlement.CentPolicy, created)
	// Issuing the same amount strictly after this payment does not erase the
	// historical first-use review. Earlier reuse below remains excluded.
	addOrder("a", "future-reissue-A", first, "waiting", settlement.CentPolicy, created.Add(30*time.Minute))
	addOrder("a", "cancel-A", second, "cancelled", settlement.CentPolicy, created)
	addOrder("b", "cancel-B", second, "cancelled", settlement.CentPolicy, created)
	addOrder("c", "cancel-C", second, "cancelled", settlement.CentPolicy, created)
	addOrder("a", "old-reused-A", reused, "expired", settlement.CentPolicy, created.Add(-30*time.Minute))
	addOrder("a", "new-reused-A", reused, "cancelled", settlement.CentPolicy, created)
	addOrder("a", "manual-paid-A", falsePaid, "paid", settlement.CentPolicy, created)
	addOrder("a", "uncertain-old-A", legacy, "cancelled", settlement.LegacyPolicy, created.Add(250*time.Millisecond))
	addReceipt := func(subject, mark, raw string, at time.Time, ordinal uint64, state string) settlement.Key {
		t.Helper()
		k := settlement.Key{ChainID: 56, TxHash: hash(mark), Ordinal: ordinal}
		exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
		  block_hash,block_height,block_time,tx_index,global_index,state)
		  VALUES(56,$1,$2,$3,'[]','fixture-only-provider-payload',$4,$5,$6::text::numeric,$7,2,$8,0,$2,$9)`,
			k.TxHash, k.Ordinal, scanner.USDT, address("f"), address(subject), raw, hash("1"), at.Unix(), state)
		return k
	}
	worker, err := settlement.NewWorker(db, freezeCallback)
	if err != nil {
		t.Fatal(err)
	}
	run := func(k settlement.Key, want settlement.Disposition, trade string) {
		t.Helper()
		res, err := worker.Process(ctx, k)
		if err != nil || res.Disposition != want || res.TradeID != trade {
			t.Fatalf("stock settlement mismatch: %+v %v", res, err)
		}
	}
	tPlus := created.Add(time.Minute)
	run(addReceipt("a", "2", first, tPlus, 0, "pending"), settlement.Booked, originalA)
	run(addReceipt("a", "2", first, tPlus, 1, "pending"), settlement.AlreadyPaid, originalA)
	if joined {
		run(addReceipt("a", "2", "660000000000000000", tPlus, 2, "pending"), settlement.Unmatched, "")
		run(addReceipt("b", "2", "660000000000000000", tPlus, 3, "pending"), settlement.Unmatched, "")
	}
	run(addReceipt("a", "3", second, tPlus.Add(time.Second), 0, "pending"), settlement.CancelledOrder, "cancel-A")
	run(addReceipt("b", "4", second, tPlus, 0, "pending"), settlement.CancelledOrder, "cancel-B")
	run(addReceipt("c", "5", second, tPlus, 0, "pending"), settlement.CancelledOrder, "cancel-C")
	run(addReceipt("a", "6", reused, tPlus, 0, "pending"), settlement.CancelledOrder, "new-reused-A")
	run(addReceipt("a", "7", falsePaid, tPlus, 0, "pending"), settlement.AlreadyPaid, "manual-paid-A")
	run(addReceipt("a", "8", legacy, created, 0, "pending"), settlement.LegacyBoundary, "")
	run(addReceipt("a", "9", second, created.Add(20*time.Minute), 0, "pending"), settlement.Unmatched, "")
	_ = addReceipt("a", "0", first, tPlus, 0, "pending") // no durable disposition
	wrong := addReceipt("b", "a", second, tPlus, 0, "review")
	exec(`INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id)
	  VALUES(56,$1,$2,'cancelled_order',$3,'cancel-A')`, wrong.TxHash, wrong.Ordinal, project("a"))

	pw, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	router, err := NewHTTP(db, HTTPConfig{OwnerOrigin: origin, CheckoutOrigin: "https://pay.example.org",
		Username: username, PasswordHash: string(pw), OwnerAssets: fstest.MapFS{
			"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
			"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture */")},
		}}, PaymentServices{})
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	var csrf string
	call := func(method, path string, body []byte, auth bool, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, bytes.NewReader(body)).WithContext(ctx)
		if len(body) > 0 {
			r.Header.Set("Content-Type", "application/json")
		}
		if method == http.MethodPost {
			r.Header.Set("Origin", origin)
		}
		if auth {
			r.AddCookie(cookie)
			r.Header.Set("X-Huetix-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("stock review: got %d want %d, %s", w.Code, want, w.Body)
		}
		if c := w.Result().Cookies(); len(c) == 1 && !auth {
			cookie = c[0]
		}
		return w.Body.Bytes()
	}
	path := func(subject string) string {
		return "/api/admin/projects/" + project(subject) + "/payment-review/bsc-usdt"
	}
	call(http.MethodGet, path("a"), nil, false, 403)
	loginBody, _ := json.Marshal(map[string]string{"username": username, "password": password})
	login := call(http.MethodPost, "/api/auth/login", loginBody, false, 200)
	var logged struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if err := json.Unmarshal(login, &logged); err != nil || len(logged.Data.CSRF) != 64 || cookie == nil {
		t.Fatal("stock owner login did not return expected session")
	}
	call(http.MethodGet, path("a"), nil, true, 403) // cookie without X-Huetix-CSRF
	csrf = logged.Data.CSRF
	call(http.MethodGet, path("c"), nil, true, 404)
	call(http.MethodGet, path("d"), nil, true, 404)
	call(http.MethodGet, path("a")+"?all=1", nil, true, 400)
	read := func(subject string, rawQuery ...string) []map[string]any {
		t.Helper()
		data := call(http.MethodGet, path(subject)+strings.Join(rawQuery, ""), nil, true, 200)
		if text := string(data); strings.Contains(text, "fixture-only") || strings.Contains(text, address("f")) {
			t.Fatal("review exposed source payload, sender or callback secret")
		}
		var wire struct {
			Data struct {
				Coverage string           `json:"coverage"`
				Limit    int              `json:"limit"`
				HasMore  bool             `json:"has_more"`
				Items    []map[string]any `json:"items"`
			}
		}
		if err := json.Unmarshal(data, &wire); err != nil || wire.Data.Coverage != "saved_first_use_bsc_usdt_review" ||
			wire.Data.Limit != 50 || wire.Data.HasMore || wire.Data.Items == nil {
			t.Fatal("unexpected bounded BSC review contract")
		}
		return wire.Data.Items
	}
	check := func(got map[string]any, trade, reason, mark, raw string, ord uint32, when time.Time) {
		t.Helper()
		if len(got) != 9 || got["trade_id"] != trade || got["method"] != "usdt.bep20" || got["disposition"] != reason ||
			got["tx_hash"] != hash(mark) || got["receipt_log_ordinal"] != float64(ord) || got["received_at"] != when.Format(time.RFC3339) ||
			got["asset_decimals"] != float64(18) || got["expected_raw"] != raw || got["observed_raw"] != raw {
			t.Fatalf("incorrect exact event/order projection: %+v", got)
		}
	}
	a, b := read("a"), read("b")
	if len(a) != 2 || len(b) != 1 {
		t.Fatalf("wrong project/unknown/reuse fence: A=%d B=%d", len(a), len(b))
	}
	check(a[0], "cancel-A", "cancelled_order", "3", second, 0, tPlus.Add(time.Second))
	check(a[1], originalA, "already_paid", "2", first, 1, tPlus)
	check(b[0], "cancel-B", "cancelled_order", "4", second, 0, tPlus)

	if joined {
		// One stock owner case through saved-review -> exact invoice -> webhook
		// state, with the same tx hash's booked ordinal 0 excluded from review.
		finance := func() string {
			t.Helper()
			var digest string
			if err := db.QueryRowContext(ctx, `SELECT md5(jsonb_build_array(
			  (SELECT jsonb_agg(to_jsonb(x) ORDER BY x.event_id) FROM huetix_m0.payment_effects x),
			  (SELECT jsonb_agg(to_jsonb(x) ORDER BY x.event_id) FROM huetix_m0.callback_outbox x),
			  (SELECT jsonb_agg(to_jsonb(x) ORDER BY x.event_id) FROM huetix_m0.callback_delivery x))::text)`).Scan(&digest); err != nil {
				t.Fatal("fixture finance snapshot unavailable")
			}
			return digest
		}
		snapshot := finance()
		exact := "?tx_id=" + hash("2")
		unassigned := func(subject string, ordinal float64) {
			t.Helper()
			route := path(subject) + "-unassigned" + exact
			var info struct {
				Data struct {
					Coverage string           `json:"coverage"`
					Items    []map[string]any `json:"items"`
				} `json:"data"`
			}
			wire := call(http.MethodGet, route, nil, true, 200)
			if err := json.Unmarshal(wire, &info); err != nil || info.Data.Coverage != "saved_bsc_usdt_unassigned_by_tx" ||
				len(info.Data.Items) != 1 || info.Data.Items[0]["receipt_log_ordinal"] != ordinal ||
				info.Data.Items[0]["tx_id"] != hash("2") || info.Data.Items[0]["disposition"] != "unmatched" {
				t.Fatal("same-hash unassigned search crossed project or receipt identity")
			}
			if _, linked := info.Data.Items[0]["trade_id"]; linked {
				t.Fatal("unassigned search suggested an invoice")
			}
		}
		unassigned("a", 2)
		unassigned("b", 3)
		call(http.MethodGet, path("a")+exact+"&tx_id="+hash("3"), nil, true, 400)
		call(http.MethodGet, path("c")+exact, nil, true, 404)
		linked := read("a", exact)
		if len(linked) != 1 || len(read("b", exact)) != 0 || len(read("a", "?tx_id="+hash("7"))) != 0 {
			t.Fatal("exact linked query mixed another ordinal, project or unproved booking")
		}
		check(linked[0], originalA, "already_paid", "2", first, 1, tPlus)
		linkedID, ok := linked[0]["trade_id"].(string)
		if !ok || linkedID != originalA {
			t.Fatal("expected the exact saved invoice reference")
		}
		order := func(subject string) string {
			return "/api/admin/projects/" + project(subject) + "/orders/" + linkedID
		}
		call(http.MethodGet, order("a"), nil, false, 403)
		call(http.MethodGet, order("b"), nil, true, 404)
		var invoice struct {
			Data struct {
				Project  string `json:"project_id"`
				Trade    string `json:"trade_id"`
				Payment  string `json:"payment_state"`
				Delivery string `json:"delivery_state"`
				TxHash   string `json:"tx_hash"`
			} `json:"data"`
		}
		data := call(http.MethodGet, order("a"), nil, true, 200)
		if err := json.Unmarshal(data, &invoice); err != nil || invoice.Data.Project != project("a") ||
			invoice.Data.Trade != originalA || invoice.Data.Payment != "paid" ||
			invoice.Data.Delivery != "pending" || invoice.Data.TxHash != hash("2") {
			t.Fatal("existing stock order must show Paid and the original saved pending webhook, not a new credit")
		}
		if finance() != snapshot {
			t.Fatal("owner case changed frozen financial or delivery facts")
		}
	}
	exec(`UPDATE huetix_m0.inbox SET incident=true WHERE tx_hash=$1 AND ordinal=0`, hash("2"))
	if a := read("a"); len(a) != 1 || a[0]["trade_id"] != "cancel-A" {
		t.Fatal("review still counted a disputed original booking")
	}
	// A later-imported legacy candidate within the inclusion second makes the
	// apparent exact cancellation match unsafe to expose as first use.
	addOrder("a", "same-second-uncertain-A", second, "cancelled", settlement.LegacyPolicy, tPlus.Add(time.Second+250*time.Millisecond))
	if a := read("a"); len(a) != 0 {
		t.Fatal("review ignored legacy competition in the inclusion second")
	}
	exec(`UPDATE huetix_m0.scan_cursors SET incident=true WHERE recipient=$1`, address("b"))
	if b := read("b"); len(b) != 0 {
		t.Fatal("held watch still returned confirmed facts")
	}
	var effects, outbox, deliveries int
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
	   (SELECT count(*) FROM huetix_m0.callback_outbox),(SELECT count(*) FROM huetix_m0.callback_delivery)`).Scan(&effects, &outbox, &deliveries)
	if err != nil || effects != 1 || outbox != 1 || deliveries != 0 {
		t.Fatalf("read-only review changed financial state: %d/%d/%d: %v", effects, outbox, deliveries, err)
	}
}
