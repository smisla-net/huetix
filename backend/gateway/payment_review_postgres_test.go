package gateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
	"golang.org/x/crypto/bcrypt"
)

const tonReviewFixtureDatabase = "huetix_review_disposable"

func validateTONReviewFixture(mDSN, rDSN string) bool {
	m, mErr := pgx.ParseConfig(mDSN)
	r, rErr := pgx.ParseConfig(rDSN)
	return mErr == nil && rErr == nil && len(m.Fallbacks) == 0 && len(r.Fallbacks) == 0 &&
		filepath.IsAbs(m.Host) && m.Host == r.Host && m.Port == r.Port &&
		m.Database == tonReviewFixtureDatabase && r.Database == tonReviewFixtureDatabase &&
		m.User != "" && r.User != "" && m.User != r.User
}

func TestTONReviewFixtureRejectsWrongDatabase(t *testing.T) {
	m := "host=/tmp/fixture-socket dbname=huetix_review_disposable user=postgres sslmode=disable"
	r := "host=/tmp/fixture-socket dbname=huetix_review_disposable user=fixture_runtime sslmode=disable"
	if !validateTONReviewFixture(m, r) {
		t.Fatal("denied one disposable Unix socket with distinct roles")
	}
	for _, other := range []string{
		m, strings.ReplaceAll(r, "huetix_review_disposable", "other"),
		strings.ReplaceAll(r, "/tmp/fixture-socket", "/tmp/other-socket"),
		strings.ReplaceAll(r, "/tmp/fixture-socket", "db.example.org"),
		r + " port=5500",
	} {
		if validateTONReviewFixture(m, other) {
			t.Fatal("accepted mismatched or nondisposable runtime fixture")
		}
	}
}

func TestTONPaymentReviewThroughOwnerHTTPAndPostgres(t *testing.T) {
	testTONPaymentReviewThroughOwnerHTTPAndPostgres(t, false)
}

func TestTONExactTradeOwnerHTTPSPostgres(t *testing.T) {
	_, migration := os.LookupEnv("HUETIX_REVIEW_QA_MIGRATION_DSN")
	_, runtime := os.LookupEnv("HUETIX_REVIEW_QA_RUNTIME_DSN")
	if !migration && !runtime {
		t.Skip("requires the isolated TON review database from scripts/test-postgres.sh")
	}
	testTONPaymentReviewThroughOwnerHTTPAndPostgres(t, true)
}

func testTONPaymentReviewThroughOwnerHTTPAndPostgres(t *testing.T, exactTLS bool) {
	mDSN, rDSN := os.Getenv("HUETIX_REVIEW_QA_MIGRATION_DSN"), os.Getenv("HUETIX_REVIEW_QA_RUNTIME_DSN")
	if mDSN == "" || rDSN == "" {
		if exactTLS {
			t.Fatal("TON_EXACT_TLS_DISPOSABLE_PEERS_REQUIRED")
		}
		t.Skip("requires a virgin huetix_review_disposable PostgreSQL database with separate migration/runtime roles")
	}
	if !validateTONReviewFixture(mDSN, rDSN) {
		t.Fatal("both connections must use the same disposable Unix socket and database with distinct roles")
	}
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	migrator, err := database.Open(ctx, mDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close()
	db, err := database.Open(ctx, rDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if exactTLS {
		requireTONExactTLSMarkedPeers(t, ctx, migrator, db)
	}
	role := ""
	for _, conn := range []*sql.DB{migrator, db} {
		var virgin bool
		if err := conn.QueryRowContext(ctx, `SELECT current_database()=$1 AND to_regnamespace('huetix_m0') IS NULL, current_user`, tonReviewFixtureDatabase).Scan(&virgin, &role); err != nil || !virgin {
			t.Fatal("both fixture connections must use a virgin huetix_review_disposable database", err)
		}
	}
	steps := gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(steps) != 17 {
		t.Fatal("expected stock extended schema")
	}
	steps = steps[:16]
	if err := database.Migrate(ctx, migrator, role, steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	const admin = "review-qa-owner"
	const pass = "review-qa-password"
	const origin = "https://review-owner.example.org"
	password, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	projectA, projectB, projectC := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32), "prj_"+strings.Repeat("c", 32)
	rawA, rawB, rawC, jetA := "0:"+strings.Repeat("1", 64), "0:"+strings.Repeat("2", 64), "0:"+strings.Repeat("3", 64), "0:"+strings.Repeat("4", 64)
	ownerAddressA, err := tonsource.ParseAddress(rawA)
	if err != nil {
		t.Fatal(err)
	}
	friendlyA := ownerAddressA.Friendly(true)
	const fixtureSigning = "private-fixture-signing-key"
	const master = "0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe"
	created := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	hash := func(n byte) []byte { return bytes.Repeat([]byte{n}, 32) }
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ id, login, account, friendly string }{
		{projectA, admin, rawA, friendlyA},
		{projectB, admin, rawB, strings.Repeat("b", 48)},
		{projectC, "independent-other-owner", rawC, strings.Repeat("c", 48)},
	} {
		exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'fixture')`, p.id, p.login)
		exec(`INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)`, p.account, p.id, p.friendly)
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile)
		 VALUES($1,1,'https://receiver.example.org/callback',$2,'epusdt-ton-memo-v1')`, p.id, fixtureSigning)
	}
	exec(`INSERT INTO huetix_m0.ton_usdt_bindings(owner_raw,wallet_raw,master_raw,lookup_mc_seqno,lookup_root,source_profile)
	  VALUES($1,$2,$3,1,$4,'fixture')`, rawA, jetA, master, hash(90))
	for _, w := range []struct {
		account, method string
		jetOwner        any
	}{{rawA, "ton.gram", nil}, {rawB, "ton.gram", nil}, {rawC, "ton.gram", nil}, {jetA, "usdt.ton", rawA}} {
		exec(`INSERT INTO huetix_m0.ton_watch(network,account_raw,last_lt,last_hash,last_fingerprint,mc_seqno,source_profile,checked_at,method,jetton_owner_raw)
		 VALUES('ton-mainnet',$1,1000,$2,$2,1,'fixture',$3,$4,$5)`, w.account, hash(91), created, w.method, w.jetOwner)
	}
	const olderTrade = "TONPAYMENTOLDER001"
	const expected = "90071992547409938"
	const under = "90071992547409937"
	const over = "90071992547409939"
	addOrder := func(project, trade, ownerRaw, address, memo, method string, wallet, token any, orderAt time.Time) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,payable_raw,price_usd,amount_policy,
		   quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,method,
		   ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,
		   ton_payment_uri,ton_start_lt,ton_start_hash,ton_jetton_wallet_raw,ton_jetton_master_raw)
		 VALUES($1,$2,$1,$3::text::numeric,1,'ton-invoice-exact-v1','fixture',$4,'https://checkout.example.org/',1,$4,
		   $4::timestamptz+interval '1200 seconds','waiting',$5,$6,$7,$8,1,
		   trunc($3::text::numeric/CASE WHEN $5='usdt.ton' THEN 1000000 ELSE 1000000000 END,
		    CASE WHEN $5='usdt.ton' THEN 6 ELSE 9 END),'ton-memo-v1',
		   'ton://transfer/'||$7||CASE WHEN $5='usdt.ton' THEN '?jetton=EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs&amount=' ELSE '?amount=' END||$3||'&text='||$8,
		   0,NULL,$9,$10)`, trade, project, expected, orderAt, method, ownerRaw, address, memo, wallet, token)
	}
	memoA, memoB, memoC, memoJ := "61029955", "61032372", "61034789", "61037206"
	addOrder(projectA, "a-gram", rawA, friendlyA, memoA, "ton.gram", nil, nil, created)
	addOrder(projectA, olderTrade, rawA, friendlyA, memoJ, "usdt.ton", jetA, master, created)
	addOrder(projectB, "b-gram", rawB, strings.Repeat("b", 48), memoB, "ton.gram", nil, nil, created)
	addOrder(projectC, "c-gram", rawC, strings.Repeat("c", 48), memoC, "ton.gram", nil, nil, created)
	addObservation := func(account, memo, amount string, lt int64, marker byte, received time.Time) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,inbound_hash,tx_at,mc_seqno,shard,block_seqno,
		  raw_amount,memo,mode,review,source_profile,decoder_version,original,fingerprint,method,
		  jetton_owner_raw,jetton_master_raw,jetton_code_hash,jetton_verified_mc,jetton_query_id,jetton_forward_ton)
		 SELECT w.network,w.account_raw,$2,$3,0,$2,$4,1,'8000000000000000',1,$5::text::numeric,convert_to($6,'UTF8'),
		   CASE WHEN w.method='usdt.ton' THEN 'jetton_internal_transfer' ELSE 'active_wallet' END,
		   '','fixture','fixture','{"memo":"private-source-canary","sender":"private-same-sender-canary"}'::jsonb,$2,w.method,
		   b.owner_raw,b.master_raw,CASE WHEN b.owner_raw IS NOT NULL THEN $2::bytea END,
		   CASE WHEN b.owner_raw IS NOT NULL THEN 1 END,CASE WHEN b.owner_raw IS NOT NULL THEN 0 END,
		   CASE WHEN b.owner_raw IS NOT NULL THEN 0 END
		 FROM huetix_m0.ton_watch w LEFT JOIN huetix_m0.ton_usdt_bindings b ON (b.network,b.wallet_raw)=(w.network,w.account_raw)
		 WHERE w.account_raw=$1`, account, hash(marker), lt, received, amount, memo)
	}
	addObservation(rawA, memoA, under, 1, 1, created)
	addObservation(jetA, memoJ, over, 1, 2, created.Add(time.Second))
	addObservation(rawB, memoB, expected, 1, 3, created.Add(1200*time.Second))
	addObservation(rawC, memoC, under, 1, 4, created)
	addObservation(rawA, "", under, 2, 5, created)
	addObservation(rawA, memoB, under, 3, 6, created)
	addObservation(rawA, memoA, under, 4, 7, created)
	for n := 0; n < 7; n++ {
		if worked, err := settlement.SettleTONNext(ctx, db); err != nil || !worked {
			t.Fatalf("expected stock settlement review %d, got %v, %v", n, worked, err)
		}
	}
	exec(`UPDATE huetix_m0.ton_inbox SET incident=true WHERE account_raw=$1 AND tx_hash=$2`, rawA, hash(7))
	// A well-shaped stored disposition is not proof of attribution. The
	// schema does not FK nonbooked project/trade fields to orders.
	addObservation(rawB, memoA, under, 2, 8, created)
	exec(`INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id)
	 VALUES('ton-mainnet',$1,$2,'underpayment',$3,'a-gram')`, rawB, hash(8), projectA)
	addObservation(rawA, memoB, under, 5, 9, created)
	exec(`INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id)
	 VALUES('ton-mainnet',$1,$2,'underpayment',$3,'a-gram')`, rawA, hash(9), projectA)

	// This candidate's address/memo match, but its recorded review label
	// is contradicted by exact timely amount and LT. Do not display it.
	addObservation(rawA, memoA, expected, 6, 10, created)
	exec(`INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id)
	 VALUES('ton-mainnet',$1,$2,'underpayment',$3,'a-gram')`, rawA, hash(10), projectA)

	// An exact receipt/memo and saved reason still cannot move an observation
	// beyond its durable watch frontier. An absent exact receipt cannot be
	// replaced by another hit on the same account: the disposition FK rejects it.
	addObservation(rawA, memoA, under, 1001, 12, created.Add(10*time.Minute))
	exec(`INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id)
	 VALUES('ton-mainnet',$1,$2,'underpayment',$3,'a-gram')`, rawA, hash(12), projectA)
	_, missingReceipt := db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id)
	 VALUES('ton-mainnet',$1,$2,'underpayment',$3,'a-gram')`, rawA, hash(13), projectA)
	var pgErr *pgconn.PgError
	if !errors.As(missingReceipt, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("expected stock exact receipt FK, got %v", missingReceipt)
	}

	mount := func(pool *sql.DB) http.Handler {
		t.Helper()
		h, err := gateway.NewHTTP(pool, gateway.HTTPConfig{
			OwnerOrigin: origin, CheckoutOrigin: "https://review-checkout.example.org",
			Username: admin, PasswordHash: string(password),
			OwnerAssets: fstest.MapFS{
				"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
				"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture */")},
			},
		}, gateway.PaymentServices{TONCatalog: true})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	g := mount(db)
	var csrf string
	req := func(method, path string, body []byte, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, bytes.NewReader(body)).WithContext(ctx)
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
			r.Header.Set("X-Huetix-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	path := func(project string) string { return "/api/admin/projects/" + project + "/payment-review" }
	reportPath := func(project string) string {
		return "/api/admin/projects/" + project + "/report?from=2026-01-10T00:00:00Z&to=2026-01-11T00:00:00Z"
	}
	if got := req(http.MethodGet, reportPath(projectA), nil, nil); got.Code != http.StatusForbidden {
		t.Fatalf("anonymous report received %d", got.Code)
	}
	if got := req(http.MethodGet, path(projectA), nil, nil); got.Code != http.StatusForbidden {
		t.Fatalf("anonymous received %d", got.Code)
	}
	loginOwner := func() (*http.Cookie, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": admin, "password": pass})
		login := req(http.MethodPost, "/api/auth/login", body, nil)
		if login.Code != http.StatusOK || len(login.Result().Cookies()) != 1 {
			t.Fatalf("stock owner login returned %d", login.Code)
		}
		var loginWire struct {
			Data struct {
				CSRF string `json:"csrf_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(login.Body.Bytes(), &loginWire); err != nil || len(loginWire.Data.CSRF) != 64 {
			t.Fatal("stock owner login did not establish the expected CSRF wire", err)
		}
		return login.Result().Cookies()[0], loginWire.Data.CSRF
	}
	cookie, ownerCSRF := loginOwner()
	if got := req(http.MethodGet, path(projectA), nil, cookie); got.Code != http.StatusForbidden {
		t.Fatalf("cookie without owner CSRF received %d", got.Code)
	}
	csrf = ownerCSRF
	if got := req(http.MethodGet, path(projectC), nil, cookie); got.Code != http.StatusNotFound {
		t.Fatalf("foreign owner project received %d", got.Code)
	}
	if got := req(http.MethodGet, reportPath(projectC), nil, cookie); got.Code != http.StatusNotFound {
		t.Fatalf("foreign owner report received %d", got.Code)
	}
	if got := req(http.MethodGet, path(projectA)+"?include=all", nil, cookie); got.Code != http.StatusBadRequest {
		t.Fatalf("undocumented query received %d", got.Code)
	}
	readPath := func(target string, more bool) []map[string]any {
		t.Helper()
		w := req(http.MethodGet, target, nil, cookie)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("read-only review status %d / cache %q: %s", w.Code, w.Header().Get("Cache-Control"), w.Body)
		}
		if text := w.Body.String(); strings.Contains(text, "private-") || strings.Contains(text, memoA) || strings.Contains(text, memoB) || strings.Contains(text, memoC) || strings.Contains(text, memoJ) || strings.Contains(text, `"memo":`) || strings.Contains(text, rawA) || strings.Contains(text, rawB) {
			t.Fatal("review returned nonpublic source, account, signing key or memo fields")
		}
		var envelope struct {
			Data struct {
				Coverage string           `json:"coverage"`
				HasMore  bool             `json:"has_more"`
				Limit    int              `json:"limit"`
				Items    []map[string]any `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Data.Coverage != "saved_order_linked_ton_review" || envelope.Data.HasMore != more || envelope.Data.Limit != 50 || envelope.Data.Items == nil {
			t.Fatalf("unexpected bounded contract %+v: %v", envelope, err)
		}
		return envelope.Data.Items
	}
	read := func(project string, more bool) []map[string]any { return readPath(path(project), more) }
	check := func(got map[string]any, trade, method, reason, observed string, marker byte, decimals int, at time.Time) {
		t.Helper()
		if len(got) != 8 || got["trade_id"] != trade || got["method"] != method || got["disposition"] != reason ||
			got["expected_raw"] != expected || got["observed_raw"] != observed || got["asset_decimals"] != float64(decimals) ||
			got["tx_hash"] != hex.EncodeToString(hash(marker)) || got["received_at"] != at.Format(time.RFC3339) {
			t.Fatalf("incorrect receipt projection: %+v", got)
		}
	}
	a, b := read(projectA, false), read(projectB, false)
	if len(a) != 2 || len(b) != 1 {
		t.Fatalf("expected only linked, undisputed A/B transfers: A=%d B=%d", len(a), len(b))
	}
	check(a[0], olderTrade, "usdt.ton", "overpayment", over, 2, 6, created.Add(time.Second))
	check(a[1], "a-gram", "ton.gram", "underpayment", under, 1, 9, created)
	check(b[0], "b-gram", "ton.gram", "late", expected, 3, 9, created.Add(1200*time.Second))
	if got := req(http.MethodGet, path(projectA)+"?trade_id="+olderTrade, nil, nil); got.Code != http.StatusForbidden {
		t.Fatalf("anonymous exact lookup received %d", got.Code)
	}
	if got := req(http.MethodGet, path(projectC)+"?trade_id="+olderTrade, nil, cookie); got.Code != http.StatusNotFound {
		t.Fatalf("foreign exact lookup received %d", got.Code)
	}
	if got := readPath(path(projectB)+"?trade_id="+olderTrade, false); len(got) != 0 {
		t.Fatal("A's exact trade escaped into B")
	}
	for _, bad := range []string{"trade_id=", "trade_id=a-usdt", "trade_id=" + olderTrade + "&trade_id=" + olderTrade, "trade_id=%54ONPAYMENTOLDER001"} {
		if got := req(http.MethodGet, path(projectA)+"?"+bad, nil, cookie); got.Code != http.StatusBadRequest {
			t.Fatalf("invalid trade filter received %d", got.Code)
		}
	}
	// The same owner composition and real PostgreSQL keep review events out
	// of monetary totals, while invoice counts remain scoped to A/B.
	for _, project := range []string{projectA, projectB} {
		got := req(http.MethodGet, reportPath(project), nil, cookie)
		if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("stock scoped report: status %d: %s", got.Code, got.Body)
		}
		var report struct {
			Data struct {
				Totals []struct {
					Method         string `json:"method"`
					InvoiceCount   int    `json:"invoice_count"`
					PaymentCount   int    `json:"payment_count"`
					InvoicedAtomic string `json:"invoiced_atomic"`
					PaidAtomic     string `json:"paid_atomic"`
				} `json:"totals"`
			} `json:"data"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		methods := map[string]bool{"ton.gram": true}
		if project == projectA {
			methods["usdt.ton"] = true
		}
		if len(report.Data.Totals) != len(methods) {
			t.Fatalf("stock report mixed project or missing invoices: %s", got.Body)
		}
		for _, row := range report.Data.Totals {
			if !methods[row.Method] || row.InvoiceCount != 1 || row.PaymentCount != 0 ||
				row.InvoicedAtomic != expected || row.PaidAtomic != "0" {
				t.Fatalf("review contaminated report: %+v", row)
			}
			delete(methods, row.Method)
		}
	}
	if !exactTLS {
		exec(`UPDATE huetix_m0.ton_watch SET incident=true WHERE account_raw=$1`, rawB)
		if b := read(projectB, false); len(b) != 0 {
			t.Fatal("a held watch cannot assert confirmed facts")
		}
	}
	for n := 0; n < 50; n++ {
		addObservation(rawA, memoA, under, int64(100+n), byte(100+n), created.Add(time.Duration(100+n)*time.Second))
		if worked, err := settlement.SettleTONNext(ctx, db); err != nil || !worked {
			t.Fatalf("expected stock settlement additional review %d, got %v, %v", n, worked, err)
		}
	}
	page := read(projectA, true)
	if len(page) != 50 {
		t.Fatalf("review lookahead leaked beyond cap: got %d", len(page))
	}
	check(page[0], "a-gram", "ton.gram", "underpayment", under, 149, 9, created.Add(149*time.Second))
	// Same sender and memo, but a different receiving transaction survives.
	check(page[1], "a-gram", "ton.gram", "underpayment", under, 148, 9, created.Add(148*time.Second))
	check(page[49], "a-gram", "ton.gram", "underpayment", under, 100, 9, created.Add(100*time.Second))
	exact := readPath(path(projectA)+"?trade_id="+olderTrade, false)
	if len(exact) != 1 {
		t.Fatalf("exact lookup must reach one older qualifying transfer past the latest page, got %d", len(exact))
	}
	check(exact[0], olderTrade, "usdt.ton", "overpayment", over, 2, 6, created.Add(time.Second))
	if missing := readPath(path(projectA)+"?trade_id=TONPAYMENTOTHER999", false); len(missing) != 0 {
		t.Fatal("a missing trade produced saved transfer evidence")
	}
	var effects, outbox, changedOrders int
	count := func(q string, into *int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, q).Scan(into); err != nil {
			t.Fatal(err)
		}
	}
	count(`SELECT count(*) FROM huetix_m0.payment_effects`, &effects)
	count(`SELECT count(*) FROM huetix_m0.callback_outbox`, &outbox)
	count(`SELECT count(*) FROM huetix_m0.orders WHERE status <> 'waiting'`, &changedOrders)
	if effects != 0 || outbox != 0 || changedOrders != 0 {
		t.Fatal("review is not a money, notification or order transition")
	}

	if exactTLS {
		proveTONExactTradeOwnerHTTPS(t, ctx, db, g, origin, admin, pass, projectA, projectB, projectC,
			olderTrade, expected, over, hex.EncodeToString(hash(2)), created.Add(time.Second))
		return // No historical booking/delivery exercises in this exact read witness.
	}

	// One real stock settlement over fixture chain evidence crosses the UTC
	// report boundary. Keep the earlier no-write assertion separate above.
	issued := time.Date(2026, 1, 11, 23, 58, 0, 0, time.UTC)
	chainPaidAt := issued.Add(3 * time.Minute)
	midnightTrade := strings.Repeat("M", 18)
	midnightMemo := "61039623"
	addOrder(projectA, midnightTrade, rawA, friendlyA, midnightMemo, "usdt.ton", jetA, master, issued)
	addObservation(jetA, midnightMemo, under, 2, 11, issued.Add(2*time.Minute))
	addObservation(jetA, midnightMemo, expected, 3, 12, chainPaidAt)
	addObservation(jetA, midnightMemo, expected, 4, 13, chainPaidAt.Add(time.Second))
	addObservation(jetA, midnightMemo, expected, 5, 14, issued.Add(20*time.Minute))
	addObservation(jetA, "", expected, 6, 15, chainPaidAt.Add(2*time.Second))
	for n := 0; n < 5; n++ {
		if worked, err := settlement.SettleTONNext(ctx, db); err != nil || !worked {
			t.Fatalf("midnight stock settlement %d: %v, %v", n, worked, err)
		}
	}
	if worked, err := settlement.SettleTONNext(ctx, db); err != nil || worked {
		t.Fatalf("re-running the settled transfer must be inert: %v, %v", worked, err)
	}
	reportDay := func(project, day string, wantInvoices, wantPaid int, wantInvoiceRaw, wantPaidRaw string) {
		t.Helper()
		start, err := time.Parse(time.DateOnly, day)
		if err != nil {
			t.Fatal(err)
		}
		params := url.Values{"from": {start.Format(time.RFC3339)}, "to": {start.AddDate(0, 0, 1).Format(time.RFC3339)}}
		got := req(http.MethodGet, "/api/admin/projects/"+project+"/report?"+params.Encode(), nil, cookie)
		var wire struct {
			Data struct {
				Totals []struct {
					Method         string
					InvoiceCount   int    `json:"invoice_count"`
					PaymentCount   int    `json:"payment_count"`
					InvoicedAtomic string `json:"invoiced_atomic"`
					PaidAtomic     string `json:"paid_atomic"`
				}
			}
		}
		if err := json.Unmarshal(got.Body.Bytes(), &wire); got.Code != 200 || err != nil || wire.Data.Totals == nil {
			t.Fatalf("midnight report status %d: %v", got.Code, err)
		}
		if wantInvoices == 0 && wantPaid == 0 {
			if len(wire.Data.Totals) != 0 {
				t.Fatal("foreign project acquired A's invoice or payment")
			}
			return
		}
		if len(wire.Data.Totals) != 1 {
			t.Fatal("wrong midnight rail count")
		}
		row := wire.Data.Totals[0]
		if row.Method != "usdt.ton" || row.InvoiceCount != wantInvoices || row.PaymentCount != wantPaid ||
			row.InvoicedAtomic != wantInvoiceRaw || row.PaidAtomic != wantPaidRaw {
			t.Fatalf("midnight invoice and effect should use distinct clocks: %+v", row)
		}
	}
	orderState := func(wantDelivery string) {
		t.Helper()
		w := req(http.MethodGet, "/api/admin/projects/"+projectA+"/orders/"+midnightTrade, nil, cookie)
		var response struct {
			Data struct {
				State    string `json:"payment_state"`
				Delivery string `json:"delivery_state"`
				Tx       string `json:"tx_hash"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); w.Code != 200 || err != nil ||
			response.Data.State != "paid" || response.Data.Delivery != wantDelivery || response.Data.Tx != hex.EncodeToString(hash(12)) {
			t.Fatalf("booked payment was confused with webhook state %s: status %d, %v", wantDelivery, w.Code, err)
		}
	}
	checkMidnightReport := func() {
		t.Helper()
		reportDay(projectA, "2026-01-11", 1, 0, expected, "0")
		reportDay(projectA, "2026-01-12", 0, 1, "0", expected)
		reportDay(projectB, "2026-01-11", 0, 0, "0", "0")
		reportDay(projectB, "2026-01-12", 0, 0, "0", "0")
	}
	orderState("pending")
	checkMidnightReport()
	mid := read(projectA, true)
	if len(mid) != 50 {
		t.Fatal("midnight did not preserve bounded review")
	}
	check(mid[0], midnightTrade, "usdt.ton", "late", expected, 14, 6, issued.Add(20*time.Minute))
	check(mid[1], midnightTrade, "usdt.ton", "already_paid", expected, 13, 6, chainPaidAt.Add(time.Second))
	check(mid[2], midnightTrade, "usdt.ton", "underpayment", under, 11, 6, issued.Add(2*time.Minute))
	for _, item := range mid[3:] {
		if item["trade_id"] == midnightTrade {
			t.Fatal("booked or no-memo evidence entered order-linked review")
		}
	}
	if b := read(projectB, false); len(b) != 0 {
		t.Fatal("A's midnight review escaped into B")
	}

	queue := delivery.PGQueue{DB: db}
	first, found, err := queue.ClaimDue(ctx, 30*time.Second)
	if err != nil || !found || first.Attempt != 1 || first.Message.ProjectID != projectA {
		t.Fatalf("stock callback lease: found=%v err=%v", found, err)
	}
	merchant := make(map[string][]byte)
	acceptSynthetic := func(lease delivery.Lease) {
		t.Helper()
		decoder := json.NewDecoder(bytes.NewReader(lease.Message.Body))
		decoder.UseNumber()
		var fields map[string]any
		if err := decoder.Decode(&fields); err != nil {
			t.Fatal(err)
		}
		signature, ok := fields["signature"].(string)
		identity, validTrade := fields["trade_id"].(string)
		delete(fields, "signature")
		if !ok || !merchanttest.VerifyFlatSignature(fields, fixtureSigning, signature) ||
			!validTrade || identity != midnightTrade || fields["trade_type"] != "usdt.ton" || fields["actual_amount_raw"] != expected {
			t.Fatal("stock callback failed scoped identity, exact amount or signature check")
		}
		if saved, exists := merchant[identity]; exists && !bytes.Equal(saved, lease.Message.Body) {
			t.Fatal("signed bytes changed on replay")
		} else if !exists {
			merchant[identity] = append([]byte(nil), lease.Message.Body...)
		}
	}
	acceptSynthetic(first)
	// Model acknowledgement loss after the mock consumer counted the event.
	// No HTTP receiver or external callback is used in this fixture.
	if err := queue.Finish(ctx, first, delivery.TransportFailure, time.Minute); err != nil {
		t.Fatal(err)
	}
	orderState("retry")
	if advanced, err := queue.Retry(ctx, projectB, first.EventID); err != nil || advanced {
		t.Fatalf("foreign callback retry: advanced=%v err=%v", advanced, err)
	}
	if advanced, err := queue.Retry(ctx, projectA, first.EventID); err != nil || !advanced {
		t.Fatalf("own callback retry: advanced=%v err=%v", advanced, err)
	}
	replay, found, err := queue.ClaimDue(ctx, 30*time.Second)
	if err != nil || !found || replay.Attempt != 2 || replay.EventID != first.EventID ||
		replay.Message.ProjectID != projectA || !bytes.Equal(first.Message.Body, replay.Message.Body) {
		t.Fatalf("replay did not retain the one frozen event: found=%v err=%v", found, err)
	}
	acceptSynthetic(replay)
	if err := queue.Finish(ctx, replay, delivery.ACK, 0); err != nil {
		t.Fatal(err)
	}
	orderState("acknowledged")
	checkMidnightReport()
	persistedACK := func() time.Time {
		t.Helper()
		var attempts int
		var state string
		var deliveredAt time.Time
		var body []byte
		err := db.QueryRowContext(ctx, `SELECT d.attempts,d.state,d.delivered_at,o.signed_body
			FROM huetix_m0.callback_delivery d JOIN huetix_m0.callback_outbox o USING(event_id)
			WHERE d.event_id=$1 AND o.project_id=$2 AND o.trade_id=$3`, first.EventID, projectA, midnightTrade).
			Scan(&attempts, &state, &deliveredAt, &body)
		if err != nil || attempts != 2 || state != "delivered" || deliveredAt.IsZero() || !bytes.Equal(body, first.Message.Body) {
			t.Fatal("persisted ACK or frozen callback changed", err)
		}
		return deliveredAt
	}
	originalACK := persistedACK()

	// Replace the runtime pool and mounted HTTP handler against the same
	// disposable database. This is not an operating-system process restart.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := database.Open(ctx, rDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if err := database.CheckRuntime(ctx, reopened, steps); err != nil {
		t.Fatal(err)
	}
	db = reopened
	g = mount(db)
	cookie, csrf = loginOwner()
	queue = delivery.PGQueue{DB: db}

	if worked, err := settlement.SettleTONNext(ctx, db); err != nil || worked {
		t.Fatalf("stock settlement replay after reopening the runtime pool: worked=%v err=%v", worked, err)
	}
	if err := queue.Finish(ctx, replay, delivery.ACK, 0); !errors.Is(err, delivery.ErrLease) {
		t.Fatal("stale ACK could rewrite completed delivery", err)
	}
	if advanced, err := queue.Retry(ctx, projectA, first.EventID); err != nil || advanced {
		t.Fatalf("retry after ACK: advanced=%v err=%v", advanced, err)
	}
	if _, found, err := queue.ClaimDue(ctx, 30*time.Second); err != nil || found {
		t.Fatalf("reopened queue rediscovered an acknowledged callback: found=%v err=%v", found, err)
	}
	if !persistedACK().Equal(originalACK) {
		t.Fatal("ACK time changed after reconnect and replay")
	}
	orderState("acknowledged")
	checkMidnightReport()
	if b := read(projectB, false); len(b) != 0 {
		t.Fatal("A's midnight review escaped into B after remounting")
	}
	count(`SELECT count(*) FROM huetix_m0.payment_effects`, &effects)
	count(`SELECT count(*) FROM huetix_m0.callback_outbox`, &outbox)
	if effects != 1 || outbox != 1 || len(merchant) != 1 {
		t.Fatalf("midnight replay duplicated accounting: effects=%d outbox=%d mock merchant=%d", effects, outbox, len(merchant))
	}
	t.Log("PASS: TON midnight report and signed ACK survived a new runtime pool and mounted handler; A/B remain isolated, one effect and outbox")
	checkSavedInvoiceBeforeIssueBoundary := func() {
		t.Helper()
		// The original B watch is held by an earlier control. Enroll a
		// distinct healthy fixture account for B without changing either
		// current address or clearing the old watch's incident.
		otherB := "0:" + strings.Repeat("5", 64)
		friendlyB := strings.Repeat("d", 48)
		const tradeA, tradeB = "boundary-order-A", "boundary-order-B"
		memo := "61042040"
		otherMemo := "61044457"
		at := issued.Add(24 * time.Hour)
		beforeIssue := at.Add(-time.Second)
		seed := func(label, query string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(ctx, query, args...); err != nil {
				t.Fatalf("%s fixture setup failed", label) // Do not print account, receipt or memo.
			}
		}
		seed("B recipient", `INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)`,
			otherB, projectB, friendlyB)
		seed("B watch", `INSERT INTO huetix_m0.ton_watch(network,account_raw,last_lt,last_hash,last_fingerprint,mc_seqno,source_profile,checked_at,method)
			VALUES('ton-mainnet',$1,1000,$2,$2,1,'fixture',$3,'ton.gram')`, otherB, hash(163), at)
		for _, o := range []struct{ project, trade, owner, friendly, memo string }{
			{projectA, tradeA, rawA, friendlyA, memo}, {projectB, tradeB, otherB, friendlyB, otherMemo},
		} {
			seed("immutable invoice", `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,payable_raw,price_usd,amount_policy,
				quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,method,
				ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,
				ton_payment_uri,ton_start_lt,ton_start_hash)
				VALUES($1,$2,$1,$3::text::numeric,1,'ton-invoice-exact-v1','fixture',$4,'https://checkout.example.org/',1,$4,
				$4::timestamptz+interval '1200 seconds','waiting','ton.gram',$5,$6,$7,1,trunc($3::text::numeric/1000000000,9),
				'ton-memo-v1','ton://transfer/'||$6||'?amount='||$3||'&text='||$7,0,NULL)`,
				o.trade, o.project, expected, at, o.owner, o.friendly, o.memo)
		}
		for _, o := range []struct {
			account, comment string
			marker           byte
			lt               int
			received         time.Time
		}{{rawA, memo, 160, 160, beforeIssue}, {rawA, "", 161, 161, at}, {otherB, memo, 162, 1, at}} {
			seed("receiving evidence", `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,inbound_hash,tx_at,
				mc_seqno,shard,block_seqno,raw_amount,memo,mode,review,source_profile,decoder_version,original,fingerprint,method)
				VALUES('ton-mainnet',$1,$2,$3,0,$2,$4,1,'8000000000000000',1,$5::text::numeric,convert_to($6,'UTF8'),
				'active_wallet','','fixture','fixture','{}',$2,'ton.gram')`, o.account, hash(o.marker), o.lt, o.received, expected, o.comment)
		}
		type reviewFact struct {
			TradeID     string    `json:"trade_id"`
			Method      string    `json:"method"`
			Disposition string    `json:"disposition"`
			ReceivedAt  time.Time `json:"received_at"`
			ExpectedRaw string    `json:"expected_raw"`
			ObservedRaw string    `json:"observed_raw"`
		}
		readSafe := func(project string) []reviewFact {
			t.Helper()
			got := req(http.MethodGet, path(project), nil, cookie)
			var wire struct {
				Data struct {
					Items []reviewFact `json:"items"`
				} `json:"data"`
			}
			if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(got.Body.Bytes(), &wire) != nil || wire.Data.Items == nil {
				t.Fatalf("scoped boundary review returned %d or invalid evidence", got.Code)
			}
			return wire.Data.Items
		}
		for _, item := range readSafe(projectA) {
			if item.TradeID == tradeA {
				t.Fatal("unprocessed receipt was exposed as a boundary disposition")
			}
		}
		for n := 0; n < 3; n++ {
			if worked, err := settlement.SettleTONNext(ctx, db); err != nil || !worked {
				t.Fatalf("stock boundary settlement step %d did not complete", n+1)
			}
		}
		if worked, err := settlement.SettleTONNext(ctx, db); err != nil || worked {
			t.Fatal("boundary review left a receipt to book on replay")
		}
		var total int
		for _, item := range readSafe(projectA) {
			if item.TradeID == tradeA {
				total++
				if item.Method != "ton.gram" || item.Disposition != "legacy_boundary" || !item.ReceivedAt.Equal(beforeIssue) ||
					item.ExpectedRaw != expected || item.ObservedRaw != expected {
					t.Fatal("receipt without an eligible inclusion time was not classified as an exact review item")
				}
			}
		}
		if total != 1 || len(readSafe(projectB)) != 0 {
			t.Fatal("boundary result duplicated or escaped the linked project")
		}
		var intact bool
		err := db.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT FROM huetix_m0.ton_dispositions WHERE (network,account_raw,tx_hash,disposition,project_id,trade_id)
				=('ton-mainnet',$1,$4,'legacy_boundary',$2,$3) AND paid_event_id IS NULL)
			AND (SELECT count(*) FROM huetix_m0.ton_dispositions
				WHERE network='ton-mainnet' AND ((account_raw,tx_hash,disposition)=($1,$5,'missing_memo')
					OR (account_raw,tx_hash,disposition)=($6,$7,'unmatched'))
				AND project_id IS NULL AND trade_id IS NULL AND paid_event_id IS NULL)=2
			AND (SELECT count(*) FROM huetix_m0.orders WHERE (project_id,trade_id) IN (($2,$3),($8,$9)) AND status='waiting')=2
			AND (SELECT count(*) FROM huetix_m0.payment_effects)=1
			AND (SELECT count(*) FROM huetix_m0.callback_outbox)=1`,
			rawA, projectA, tradeA, hash(160), hash(161), otherB, hash(162), projectB, tradeB).Scan(&intact)
		if err != nil || !intact {
			t.Fatal("review attributed an unlinked receipt or changed an invoice, credit, or callback")
		}
		t.Log("PASS: stock TON review separates a linked pre-issue receipt from unmatched and missing-memo receipts without moving money")
	}
	checkSavedInvoiceBeforeIssueBoundary()
	if got := req(http.MethodPost, "/api/auth/logout", nil, cookie); got.Code != http.StatusOK {
		t.Fatalf("stock owner logout returned %d", got.Code)
	}
	if got := req(http.MethodGet, path(projectA), nil, cookie); got.Code != http.StatusForbidden {
		t.Fatalf("expired owner session received %d", got.Code)
	}
}
