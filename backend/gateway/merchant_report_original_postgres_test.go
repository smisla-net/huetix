package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"golang.org/x/crypto/bcrypt"
)

func TestOriginalCurrencyMerchantReportStockHTTPSAndPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_ORIGINAL_REPORT_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires this fixture's independently marked disposable PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-original-report-pg-") ||
		strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing unscoped PostgreSQL socket")
	}
	ctx, stop := context.WithTimeout(context.Background(), 70*time.Second)
	defer stop()
	const dbName, marker = "huetix_original_report_fixture", "huetix-test:original-currency-report:v1"
	const mr, rr = "original_report_fixture_migrate", "original_report_fixture_runtime"
	open := func(role string) *sql.DB {
		t.Helper()
		sqlDB, err := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable", socket, role, dbName))
		if err != nil {
			t.Fatal("marked PostgreSQL unavailable")
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		var ok bool
		err = sqlDB.QueryRowContext(ctx, `SELECT current_user=session_user AND current_user=$1
		  AND current_database()=$2 AND pg_get_userbyid(datdba)=$3 AND shobj_description(oid,'pg_database')=$4
		  AND inet_server_addr() IS NULL AND inet_client_addr() IS NULL AND NOT pg_is_in_recovery()
		  AND current_setting('server_version_num')='180006' AND current_setting('listen_addresses')=''
		  AND (SELECT NOT (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
		       FROM pg_roles WHERE rolname=current_user)
		  FROM pg_database WHERE datname=current_database()`, role, dbName, mr, marker).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("refusing unmarked or privileged database")
		}
		return sqlDB
	}
	mig, db := open(mr), open(rr)
	var fresh bool
	if err := mig.QueryRowContext(ctx, "SELECT to_regnamespace('huetix_m0') IS NULL").Scan(&fresh); err != nil || !fresh {
		t.Fatal("fixture requires a new stock schema")
	}
	steps := EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(steps) != 17 || database.Migrate(ctx, mig, rr, steps[:16]) != nil {
		t.Fatal("stock schema 16 migration failed")
	}
	write := func(s string, args ...any) {
		t.Helper()
		r, err := db.ExecContext(ctx, s, args...)
		if err != nil {
			t.Fatal("scoped fixture write failed")
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatal("fixture write cardinality")
		}
	}
	a, b := "prj_"+strings.Repeat("1", 32), "prj_"+strings.Repeat("2", 32)
	addrA, addrB := "0x"+strings.Repeat("1", 40), "0x"+strings.Repeat("2", 40)
	const ua, ub, pw = "original-fixture-a", "original-fixture-b", "synthetic-owner-report-password"
	const dest, secret = "https://merchant.original-fixture.invalid/saved", "synthetic-original-fixture-callback-key"
	for _, p := range []struct{ id, owner, addr string }{{a, ua, addrA}, {b, ub, addrB}} {
		write("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'=fixture-secret-label')", p.id, p.owner)
		write("INSERT INTO huetix_m0.recipients(project_id,address,start_height) VALUES($1,$2,100)", p.id, p.addr)
		write("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)", p.id, dest, secret)
	}
	now := time.Now().UTC().Truncate(time.Second)
	from, to := now.Add(-10*time.Minute), now.Add(-2*time.Minute)
	insertBSC := func(id, project, addr, price, status string, at, expiry time.Time) {
		t.Helper()
		write(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,chain_id,token_contract,
		 recipient,start_height,payable_raw,payable_usdt,price_usd,rate_usd_per_usdt,amount_policy,quote_source_version,
		 quote_observed_at,payment_url,callback_version,created_at,expires_at,status)
		 VALUES($1,$2,$1,'usdt.bep20',56,$3,$4,100,110000000000000000,0.11,$5::numeric,1,'legacy-half-up18',
		    'fixture-fixed',$6,'https://buyer.original-fixture.invalid/pay',1,$6,$7,$8)`,
			id, project, orderstore.TokenContract, addr, price, at, expiry, status)
	}
	book := func(id, txHash, nominal string, included time.Time) {
		t.Helper()
		const rawAmount = "110000000000000000"
		k, err := (settlement.Key{ChainID: 56, TxHash: txHash, Ordinal: 0}).ID()
		if err != nil {
			t.Fatal("deterministic fixture receipt identity")
		}
		write(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
		  block_hash,block_height,block_time,tx_index,global_index,state)
		  VALUES(56,$1,0,$2,'[]','fixture','fixture',$3,$4::numeric,$5,101,$6,0,0,'settled')`,
			txHash, orderstore.TokenContract, addrA, rawAmount, "0x"+strings.Repeat("3", 64), included.Unix())
		write("INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id) VALUES($1,56,$2,0,$3,$4)", k, txHash, a, id)
		msg, err := delivery.Freeze(delivery.Snapshot{ProjectID: a, TradeID: id, OrderID: id, Destination: dest,
			KeyRef: "project-callback", KeyVersion: "1", USD: nominal, USDT: "0.11", Recipient: addrA}, txHash,
			delivery.SigningKey{ProjectID: a, Ref: "project-callback", Version: "1", Secret: []byte(secret)})
		if err != nil {
			t.Fatal("fixture frozen callback bytes")
		}
		write(`INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
		    VALUES($1,$2,$3,$4,'project-callback','1',$5)`, k, a, id, dest, msg.Body)
		write(`INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
		    VALUES(56,$1,0,'booked',$2,$3,$4)`, txHash, a, id, k)
	}
	id := func(mark string) string { return strings.Repeat(mark, 18) }
	old := from.Add(-30 * time.Second)
	insertBSC(id("A"), a, addrA, "23.45", "paid", old, old.Add(20*time.Minute))
	book(id("A"), "0x"+strings.Repeat("f", 64), "23.45", from)
	issued := from.Add(time.Minute)
	insertBSC(id("B"), a, addrA, "6.50", "paid", issued, issued.Add(20*time.Minute))
	book(id("B"), "0x"+strings.Repeat("a", 64), "6.50", to)
	insertBSC(id("C"), a, addrA, "0.15", "waiting", issued, issued.Add(2*time.Second))
	insertBSC(id("D"), a, addrA, "1.00", "cancelled", issued, issued.Add(20*time.Minute))
	insertBSC(id("E"), a, addrA, "3.07", "paid", issued, issued.Add(20*time.Minute))
	insertBSC(id("F"), a, addrA, "43.00", "waiting", to, to.Add(20*time.Minute)) // outside issue window
	insertBSC(id("G"), b, addrB, "9007199254740993.01", "waiting", issued, issued.Add(20*time.Minute))
	badAt := to.Add(2 * time.Second)
	insertBSC(id("I"), a, addrA, "1.001", "waiting", badAt, badAt.Add(20*time.Minute))
	rawOwner, friendly := "0:"+strings.Repeat("d", 64), "UQ"+strings.Repeat("A", 46)
	write("INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)", rawOwner, a, friendly)
	memo := "35291608"
	write(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
	    quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
	    ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,
	    ton_payment_uri,ton_start_lt,ton_start_hash)
	  VALUES($1,$2,$1,'ton.gram',2000000000,2.00,'ton-invoice-exact-v1','fixture',$3,
	    'https://buyer.original-fixture.invalid/pay',1,$3,$4,'waiting',$5,$6,$7,1,2,'ton-memo-v1',
	    'ton://transfer/'||$6||'?amount=2000000000&text='||$7,1,decode(repeat('a',64),'hex'))`,
		id("H"), a, issued, issued.Add(20*time.Minute), rawOwner, friendly, memo)
	unmatchedHash := "0x" + strings.Repeat("e", 64)
	write(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
	  block_hash,block_height,block_time,tx_index,global_index,state)
	  VALUES(56,$1,0,$2,'[]','fixture','fixture',$3,1123,$4,101,$5,0,1,'settled')`,
		unmatchedHash, orderstore.TokenContract, addrA, "0x"+strings.Repeat("3", 64), from.Unix())
	write("INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition) VALUES(56,$1,0,'unmatched')", unmatchedHash)

	const ownerHost, buyerHost = "owner.original-fixture.invalid", "buyer.original-fixture.invalid"
	const ownerURL, buyerURL = "https://" + ownerHost, "https://" + buyerHost
	type access struct {
		server *httptest.Server
		cookie *http.Cookie
		csrf   string
	}
	do := func(c access, method, host, route, accept string, body []byte, csrf bool, want int) ([]byte, http.Header, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, c.server.URL+route, bytes.NewReader(body))
		if err != nil {
			t.Fatal("invalid test request")
		}
		req.Host = host
		req.Header.Set("Origin", "https://"+host)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if c.cookie != nil {
			req.AddCookie(c.cookie)
		}
		if csrf {
			req.Header.Set("X-Huetix-CSRF", c.csrf)
		}
		res, err := c.server.Client().Do(req)
		if err != nil {
			t.Fatal("fixture owner TLS request failed")
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, 65537))
		if err != nil || len(raw) > 65536 || res.StatusCode != want {
			t.Fatalf("fixture report status=%d expected=%d", res.StatusCode, want)
		}
		for _, hidden := range []string{dest, secret, "=fixture-secret-label", unmatchedHash, addrA, addrB} {
			if bytes.Contains(raw, []byte(hidden)) {
				t.Fatal("report leaked raw or unrelated evidence")
			}
		}
		return raw, res.Header, res.Cookies()
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal("fixture authentication setup")
	}
	start := func(user string) access {
		t.Helper()
		h, err := NewHTTP(db, HTTPConfig{OwnerOrigin: ownerURL, CheckoutOrigin: buyerURL, Username: user, PasswordHash: string(hash),
			OwnerAssets: fstest.MapFS{
				"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
				"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture */")},
			}}, PaymentServices{})
		if err != nil {
			t.Fatal("stock owner router admission")
		}
		srv := httptest.NewTLSServer(h)
		t.Cleanup(srv.Close)
		c := access{server: srv}
		r, _, cs := do(c, http.MethodPost, ownerHost, "/api/auth/login", "", fmt.Appendf(nil, `{"username":%q,"password":%q}`, user, pw), false, 200)
		var reply struct {
			Data struct {
				CSRF string `json:"csrf_token"`
			} `json:"data"`
		}
		if json.Unmarshal(r, &reply) != nil || len(cs) != 1 || !cs[0].Secure || !cs[0].HttpOnly || reply.Data.CSRF == "" {
			t.Fatal("no protected owner session")
		}
		c.cookie, c.csrf = cs[0], reply.Data.CSRF
		return c
	}
	ca, cb := start(ua), start(ub)
	window := "from=" + from.Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339)
	path := func(p, query string) string { return "/api/admin/projects/" + p + "/report?" + query }
	opt := window + "&view=original_currency_v1"
	type total struct {
		Count         int
		Minor, Amount string
	}
	type report struct {
		View, Currency, Coverage string
		Scale                    int
		AsOf                     string         `json:"as_of"`
		InvoiceBasis             string         `json:"invoice_time_basis"`
		BookingBasis             string         `json:"booking_time_basis"`
		StatusBasis              string         `json:"status_time_basis"`
		Invoiced                 total          `json:"invoiced_original"`
		Booked                   total          `json:"booked_original"`
		Statuses                 map[string]int `json:"issued_order_statuses"`
	}
	snapshot := func() string {
		t.Helper()
		var digest string
		var callbackCount int
		err := db.QueryRowContext(ctx, `SELECT
		 encode(sha256(convert_to(jsonb_build_array(
		  (SELECT jsonb_agg(to_jsonb(x) ORDER BY trade_id) FROM huetix_m0.orders x),
		  (SELECT jsonb_agg(to_jsonb(x) ORDER BY trade_id) FROM huetix_m0.amount_reservations x),
		  (SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.payment_effects x),
		  (SELECT jsonb_agg(to_jsonb(x) ORDER BY chain_id,tx_hash,ordinal) FROM huetix_m0.settlement_results x),
		  (SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.callback_outbox x),
		  (SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.callback_delivery x)
		  )::text,'UTF8')),'hex'), (SELECT count(*) FROM huetix_m0.callback_delivery)`).Scan(&digest, &callbackCount)
		if err != nil || len(digest) != 64 || callbackCount != 0 {
			t.Fatal("unchanged finance setup")
		}
		return digest
	}
	before := snapshot()
	legacy, _, _ := do(ca, http.MethodGet, ownerHost, path(a, window), "", nil, true, 200)
	oldCSV, h, _ := do(ca, http.MethodGet, ownerHost, path(a, window), "text/csv", nil, true, 200)
	oldRows, err := csv.NewReader(bytes.NewReader(oldCSV)).ReadAll()
	if err != nil || len(oldRows) < 2 || len(oldRows[0]) != 18 || !bytes.Contains(legacy, []byte("\"totals\"")) ||
		bytes.Contains(legacy, []byte("invoiced_original")) ||
		h.Get("Content-Disposition") != "attachment; filename=\"huetix-project-report.csv\"" {
		t.Fatal("ordinary JSON/CSV compatibility")
	}
	jsonReport := func(c access, p, q string) report {
		t.Helper()
		r, h, _ := do(c, http.MethodGet, ownerHost, path(p, q), "", nil, true, 200)
		var out struct {
			Code int
			Data report
		}
		if json.Unmarshal(r, &out) != nil || out.Code != 200 || h.Get("Cache-Control") != "no-store" || h.Get("Vary") != "Accept" ||
			out.Data.View != "original_currency_v1" || out.Data.Currency != "USD" || out.Data.Scale != 2 ||
			out.Data.Coverage != "legacy_usd_saved_original" || out.Data.InvoiceBasis != "created_at" ||
			out.Data.BookingBasis != "verified_block_inclusion" || out.Data.StatusBasis != "current_at_snapshot" {
			t.Fatal("unexpected typed report envelope")
		}
		if _, err := time.Parse(time.RFC3339Nano, out.Data.AsOf); err != nil {
			t.Fatal("snapshot time missing")
		}
		return out.Data
	}
	isA := func(out report) {
		t.Helper()
		if out.Invoiced != (total{5, "1272", "12.72"}) || out.Booked != (total{1, "2345", "23.45"}) ||
			len(out.Statuses) != 5 || out.Statuses["waiting"] != 1 || out.Statuses["expired"] != 1 ||
			out.Statuses["cancelled"] != 1 || out.Statuses["booked_verified"] != 1 || out.Statuses["paid_without_verified_effect"] != 1 {
			t.Fatal("wrong original values, cutoff, proof or current status")
		}
	}
	isA(jsonReport(ca, a, opt))
	if x := jsonReport(cb, b, opt); x.Invoiced != (total{1, "900719925474099301", "9007199254740993.01"}) || x.Booked != (total{0, "0", "0.00"}) {
		t.Fatal("project B isolation")
	}
	following := "from=" + to.Format(time.RFC3339) + "&to=" + to.Add(time.Second).Format(time.RFC3339) + "&view=original_currency_v1"
	if x := jsonReport(ca, a, following); x.Invoiced != (total{1, "4300", "43.00"}) || x.Booked != (total{1, "650", "6.50"}) {
		t.Fatal("half-open issue and booking boundaries")
	}
	body, h, _ := do(ca, http.MethodGet, ownerHost, path(a, opt), "text/csv", nil, true, 200)
	rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil || len(rows) != 2 || len(rows[0]) != 21 || rows[1][11] != "1272" || rows[1][12] != "12.72" ||
		rows[1][14] != "2345" || rows[1][15] != "23.45" || h.Get("Content-Disposition") !=
		"attachment; filename=\"huetix-project-original-currency-v1.csv\"" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("original JSON/CSV field parity")
	}
	for _, c := range []struct {
		client               access
		host, project, query string
		body                 []byte
		csrf                 bool
		code                 int
	}{
		{ca, ownerHost, b, opt, nil, true, 404}, {ca, ownerHost, a, opt, nil, false, 403},
		{ca, buyerHost, a, opt, nil, true, 403}, {ca, ownerHost, a, opt + "&view=original_currency_v1", nil, true, 400},
		{ca, ownerHost, a, window + "&view=guess", nil, true, 400}, {ca, ownerHost, a, opt, []byte("{}"), true, 400},
		{ca, ownerHost, a, "from=" + badAt.Format(time.RFC3339) + "&to=" + badAt.Add(time.Second).Format(time.RFC3339) + "&view=original_currency_v1", nil, true, 503},
	} {
		r, h, _ := do(c.client, http.MethodGet, c.host, path(c.project, c.query), "text/csv", c.body, c.csrf, c.code)
		if h.Get("Content-Disposition") != "" || h.Get("Cache-Control") != "no-store" ||
			bytes.Contains(r, []byte("invoiced_original")) || !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
			t.Fatal("negative unexpectedly gave an export or report")
		}
	}
	newLegacy, _, _ := do(ca, http.MethodGet, ownerHost, path(a, window), "", nil, true, 200)
	newOldCSV, _, _ := do(ca, http.MethodGet, ownerHost, path(a, window), "text/csv", nil, true, 200)
	if !bytes.Equal(legacy, newLegacy) || !bytes.Equal(oldCSV, newOldCSV) || snapshot() != before {
		t.Fatal("read changed ordinary or financial facts")
	}
	if err := database.Migrate(ctx, mig, rr, steps); err != nil {
		t.Fatal("stock schema 17 migration failed")
	}
	isA(jsonReport(ca, a, opt))
	before = snapshot()
	legacy17, _, _ := do(ca, http.MethodGet, ownerHost, path(a, window), "", nil, true, 200)
	// In this disposable, already marked fixture only: a partial typed shape
	// must refuse the opt-in, never emit USD or disturb the ordinary report.
	if _, err := mig.ExecContext(ctx, "ALTER TABLE huetix_m0.orders ADD COLUMN fixed_fiat_terms_v1 jsonb"); err != nil {
		t.Fatal("partial typed layout fixture setup")
	}
	bad, h, _ := do(ca, http.MethodGet, ownerHost, path(a, opt), "text/csv", nil, true, 503)
	old17, _, _ := do(ca, http.MethodGet, ownerHost, path(a, window), "", nil, true, 200)
	if h.Get("Content-Disposition") != "" || bytes.Contains(bad, []byte("invoiced_original")) || !bytes.Equal(legacy17, old17) {
		t.Fatal("partial typed shape was rendered or broke ordinary report")
	}
	// This schema-only negative changed the record's extra NULL column and
	// thus its JSON digest; check after removing only the test-owned column.
	if _, err := mig.ExecContext(ctx, "ALTER TABLE huetix_m0.orders DROP COLUMN fixed_fiat_terms_v1"); err != nil || snapshot() != before {
		t.Fatal("partial typed probe cleanup or finance mismatch")
	}
	t.Log("PASS STOCK_ORIGINAL_CURRENCY_REPORT_PG18_6_V16_V17")
}
