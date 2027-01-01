package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"golang.org/x/crypto/bcrypt"
)

func TestMerchantReportStockSchemaPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_MERCHANT_REPORT_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked disposable PostgreSQL 18.6 on Unix socket")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-report-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated report database socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const name = "huetix_report_fixture"
	const runner = "report_fixture_runtime"
	open := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable", socket, role, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var ok bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()='huetix_report_fixture'
		AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
		AND shobj_description(oid,'pg_database')='huetix-test:merchant-report:isolated-v1'
		FROM pg_database WHERE datname=current_database()`, role).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("unmarked report fixture: %v", err)
		}
		return db
	}
	mig, db := open("report_fixture_migrate"), open(runner)
	// Pin the runtime pool to one backend so the report cannot hide a
	// connection-wide JIT change by releasing a different pooled connection.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	poolSetting := func() (int, string) {
		t.Helper()
		var pid int
		var jit string
		if err := db.QueryRowContext(ctx, `SELECT pg_backend_pid(), current_setting('jit')`).Scan(&pid, &jit); err != nil {
			t.Fatal(err)
		}
		return pid, jit
	}
	expectedPID, expectedJIT := poolSetting()
	if expectedJIT != "on" {
		t.Fatal("report fixture requires its default JIT on")
	}
	steps := EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(steps) != 17 {
		t.Fatalf("unexpected schema length %d", len(steps))
	}
	if err := database.Migrate(ctx, mig, runner, steps[:16]); err != nil {
		t.Fatal(err)
	}
	const username, password, origin = "fixture-owner", "fixture-owner-password", "https://owner.example.org"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := owner.New(db, owner.Config{Origin: origin, Username: username, PasswordHash: string(hash)})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	auth.Mount(router)
	login := httptest.NewRequest(http.MethodPost, origin+"/api/auth/login", strings.NewReader(`{"username":"fixture-owner","password":"fixture-owner-password"}`))
	login.Header.Set("Origin", origin)
	login.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, login)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login setup: %d %s", w.Code, w.Body)
	}
	cookie := w.Result().Cookies()[0]
	var loginReply struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &loginReply); err != nil || loginReply.Data.CSRF == "" {
		t.Fatalf("fixture login omitted CSRF: %v", err)
	}
	exec := func(sqlText string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sqlText, args...); err != nil {
			t.Fatal(err)
		}
	}
	var signedA []byte
	pair := func(mark, id, amount string) {
		t.Helper()
		p, a, h := "prj_"+strings.Repeat(mark, 32), "0x"+strings.Repeat(mark, 40), "0x"+strings.Repeat(mark, 64)
		exec("INSERT INTO huetix_m0.projects (id,owner_username,name) VALUES($1,$2,$3)", p, username, "=fixture-project-"+id)
		exec("INSERT INTO huetix_m0.recipients (project_id,address) VALUES($1,$2)", p, a)
		exec("INSERT INTO huetix_m0.callback_versions VALUES($1,1,'https://callback.example.org','synthetic-key-for-fixture')", p)
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
		payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
		payment_url,start_height,callback_version,created_at,expires_at,status)
		VALUES($1,$2,$1,56,$3,$4,$5::numeric,1,1,$5::numeric*0.000000000000000001,
		'legacy-half-up18','fixture','2026-12-06 23:59:45Z','https://pay.example.org/pay',0,1,
		'2026-12-06 23:59:50Z','2026-12-07 00:19:50Z','paid')`, id, p, orderstore.TokenContract, a, amount)
		exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
		  block_hash,block_height,block_time,tx_index,global_index,state,incident)
		  VALUES(56,$1,0,$2,'[]','fixture','fixture',$3,$4::numeric,'fixture',2,
		  extract(epoch FROM '2026-12-07 00:00:00Z'::timestamptz)::bigint,0,0,'settled',true)`, h, orderstore.TokenContract, a, amount)
		exec(`INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
		    VALUES($1,56,$2,0,$3,$1)`, id, h, p)
		wireAmount := "0.000000000000000999"
		if id == "A" {
			wireAmount = "184467440737095516.160000000000000001"
		}
		frozen, err := delivery.Freeze(delivery.Snapshot{ProjectID: p, TradeID: id, OrderID: id, Destination: "https://callback.example.org", KeyRef: "project-callback", KeyVersion: "1", USD: "1", USDT: wireAmount, Recipient: a}, h, delivery.SigningKey{ProjectID: p, Ref: "project-callback", Version: "1", Secret: []byte("synthetic-key-for-fixture")})
		if err != nil {
			t.Fatal(err)
		}
		if id == "A" {
			signedA = append([]byte{}, frozen.Body...)
		}
		exec(`INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
		    VALUES($1,$2,$1,'https://callback.example.org','project-callback','1',$3)`, id, p, frozen.Body)
		exec(`INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
		    VALUES(56,$1,0,'booked',$2,$3,$3)`, h, p, id)
	}
	const big = "184467440737095516160000000000000001"
	const decimal = "184467440737095516.160000000000000001"
	pair("1", "A", big)
	pair("2", "B", "999")
	exec("INSERT INTO huetix_m0.projects (id,owner_username,name) VALUES($1,'fixture-foreign-owner','foreign')", "prj_"+strings.Repeat("3", 32))
	request := func(mark, window, accept string, withCookie, withCSRF bool) *httptest.ResponseRecorder {
		t.Helper()
		uri := origin + "/api/admin/projects/prj_" + strings.Repeat(mark, 32) + "/report?" + window
		req := httptest.NewRequest(http.MethodGet, uri, nil)
		if withCookie {
			req.AddCookie(cookie)
		}
		if withCSRF {
			req.Header.Set("X-Huetix-CSRF", loginReply.Data.CSRF)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if pid, jit := poolSetting(); pid != expectedPID || jit != expectedJIT {
			t.Fatalf("report changed the existing pooled backend or its JIT setting: pid=%d jit=%q", pid, jit)
		}
		return response
	}
	read := func(mark, amount, window string, delegated bool, want int) {
		t.Helper()
		response := request(mark, window, "", true, true)
		if response.Code != want || response.Header().Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") ||
			response.Header().Get("Content-Disposition") != "" || !slices.Contains(response.Header().Values("Vary"), "Accept") {
			t.Fatalf("stock report: %d %s", response.Code, response.Body)
		}
		if want != 200 {
			if strings.Contains(response.Body.String(), "totals") {
				t.Fatalf("failed report leaked totals: %s", response.Body)
			}
			return
		}
		var out struct {
			Data struct {
				Delegated bool `json:"delegated_ethereum_evidence"`
				Totals    []struct {
					Method       string
					PaidAtomic   string `json:"paid_atomic"`
					InvoiceCount int    `json:"invoice_count"`
				}
			}
		}
		if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if amount == "" {
			if out.Data.Delegated != delegated || out.Data.Totals == nil || len(out.Data.Totals) != 0 {
				t.Fatalf("unexpected result for empty period: %s", response.Body)
			}
			return
		}
		if out.Data.Delegated != delegated || len(out.Data.Totals) != 1 || out.Data.Totals[0].Method != "usdt.bep20" ||
			out.Data.Totals[0].PaidAtomic != amount || out.Data.Totals[0].InvoiceCount != 0 {
			t.Fatalf("stock portion: %s", response.Body)
		}
	}
	const from = "2026-12-07T00:00:00Z"
	const to = "2026-12-08T00:00:00Z"
	const later = "2026-12-09T00:00:00Z"
	const window = "from=" + from + "&to=" + to
	const next = "from=" + to + "&to=" + later
	parseCSV := func(mark, window, a, b string, delegated bool) []string {
		t.Helper()
		response := request(mark, window, "TeXt/CsV", true, true)
		h := response.Header()
		if response.Code != 200 || h.Get("Content-Type") != "text/csv; charset=utf-8" ||
			h.Get("Content-Disposition") != `attachment; filename="huetix-project-report.csv"` || h.Get("Cache-Control") != "no-store" ||
			h.Get("X-Content-Type-Options") != "nosniff" || !slices.Contains(h.Values("Vary"), "Accept") {
			t.Fatalf("invalid CSV response: %d %v %s", response.Code, h, response.Body)
		}
		body := response.Body.String()
		if strings.Contains(body, "fixture-project") || strings.Contains(body, "callback.example.org") {
			t.Fatalf("CSV included user-controlled text: %s", body)
		}
		rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
		if err != nil || len(rows) != 2 || len(rows[1]) != 18 {
			t.Fatalf("invalid CSV rows: %v %s", err, body)
		}
		if !slices.Equal(rows[1][1:8], []string{a, b, "created_at", "verified_block_inclusion", "simple_m0_linked_finalized_effects",
			"legacy_installations;manual_marks_without_payment_effect;unmatched_transfers", strconv.FormatBool(delegated)}) {
			t.Fatalf("wrong CSV metadata: %v", rows[1])
		}
		return rows[1]
	}
	requireCSVError := func(mark, window string, cookie, csrf bool, want int) {
		t.Helper()
		r := request(mark, window, "text/csv", cookie, csrf)
		var payload struct {
			Code  int            `json:"code"`
			Error map[string]any `json:"error"`
		}
		if e := json.Unmarshal(r.Body.Bytes(), &payload); e != nil || payload.Code != want || payload.Error == nil ||
			r.Code != want || !strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") || r.Header().Get("Content-Disposition") != "" ||
			r.Header().Get("Cache-Control") != "no-store" || strings.Contains(r.Body.String(), "totals") || strings.Contains(r.Body.String(), "row_kind") {
			t.Fatalf("error looked like an export: %d %v %s", r.Code, r.Header(), r.Body)
		}
	}
	csvAmount := func(mark, raw, value string, delegated bool) {
		t.Helper()
		row := parseCSV(mark, window, from, to, delegated)
		if row[0] != "total" || !slices.Equal(row[8:], []string{"usdt.bep20", "bsc", "USDT", "18", "0", "0", "0", "1", raw, value}) {
			t.Fatalf("wrong CSV total: %v", row)
		}
	}

	const first = "2026-12-06T00:00:00Z"
	const d1 = "from=" + first + "&to=" + from
	snapshot := func() []string {
		var out []string
		for _, m := range []string{"1", "2"} {
			raw, amount := big, decimal
			if m == "2" {
				raw, amount = "999", "0.000000000000000999"
			}
			for i, w := range []string{d1, window} {
				x := request(m, w, "", true, true)
				var v struct {
					Data struct {
						Totals []struct {
							Inv int    `json:"invoice_count"`
							Pay int    `json:"payment_count"`
							IR  string `json:"invoiced_atomic"`
							PR  string `json:"paid_atomic"`
						}
					}
				}
				if x.Code != 200 || json.Unmarshal(x.Body.Bytes(), &v) != nil || len(v.Data.Totals) != 1 {
					t.Fatal(x.Code, x.Body)
				}
				got := v.Data.Totals[0]
				if i == 0 && (got.Inv != 1 || got.Pay != 0 || got.IR != raw || got.PR != "0") || i == 1 && (got.Inv != 0 || got.Pay != 1 || got.IR != "0" || got.PR != raw) {
					t.Fatal("incorrect period JSON:", got)
				}
				a, b := first, from
				expected := []string{"1", raw, amount, "0", "0", "0"}
				if i == 1 {
					a, b = from, to
					expected = []string{"0", "0", "0", "1", raw, amount}
				}
				row := parseCSV(m, w, a, b, false)
				if !slices.Equal(row[12:], expected) {
					t.Fatal("incorrect period CSV", row[12:], expected)
				}
				out = append(out, x.Body.String(), strings.Join(row, "|"))
			}
		}
		return out
	}
	exec("INSERT INTO huetix_m0.callback_delivery(event_id,due_at) VALUES ('A',clock_timestamp()-interval '2 minutes'),('B',clock_timestamp()+interval '1 day')")
	verify := func(state string, n int) {
		var ok bool
		err := db.QueryRowContext(ctx, `SELECT d.state=$1 AND d.attempts=$2 AND ((d.delivered_at IS NOT NULL)=($1='delivered')) AND o.signed_body=$3 AND (SELECT count(*) FROM huetix_m0.payment_effects WHERE project_id=o.project_id)=1 AND (SELECT state='pending' AND attempts=0 FROM huetix_m0.callback_delivery WHERE event_id='B') FROM huetix_m0.callback_delivery d JOIN huetix_m0.callback_outbox o USING(event_id) WHERE d.event_id='A'`, state, n, signedA).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("incorrect outbox or effect", state, err)
		}
	}
	verify("pending", 0)
	before := snapshot()
	q := delivery.PGQueue{DB: db}
	l, claimed, err := q.ClaimDue(ctx, 30*time.Second)
	if err != nil || !claimed || l.EventID != "A" || l.Attempt != 1 || !bytes.Equal(l.Message.Body, signedA) {
		t.Fatal("claim", err, claimed)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(io.LimitReader(r.Body, 4097))
		fields := map[string]any{}
		j := json.NewDecoder(bytes.NewReader(b))
		j.UseNumber()
		if err != nil || !bytes.Equal(b, signedA) || j.Decode(&fields) != nil || r.Method != "POST" {
			w.WriteHeader(400)
			return
		}
		sig, _ := fields["signature"].(string)
		delete(fields, "signature")
		if !merchanttest.VerifyFlatSignature(fields, "synthetic-key-for-fixture", sig) || fields["trade_id"] != "A" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	reply, err := srv.Client().Post(srv.URL, "application/json", bytes.NewReader(l.Message.Body))
	if err != nil {
		t.Fatal(err)
	}
	reply.Body.Close()
	if reply.StatusCode != 200 {
		t.Fatal("isolated merchant rejected frozen A bytes", reply.StatusCode)
	}
	if err = q.Finish(ctx, l, delivery.ACK, 0); err != nil {
		t.Fatal(err)
	}
	verify("delivered", 1)
	after := snapshot()
	if !slices.Equal(before, after) {
		t.Fatal("ACK changed report")
	}
	t.Log("PASS: A and B, D1 invoices and D2 payments, JSON/CSV exact to one atomic unit, 8 report observations unchanged after verified signed A callback via isolated TLS and stock PGQueue ACK; one A effect/B callback pending.")

	requireCSVError("1", window, false, false, 403)
	requireCSVError("1", window, true, false, 403)
	requireCSVError("3", window, true, true, 404)
	requireCSVError("4", window, true, true, 404)
	requireCSVError("1", "from="+from, true, true, 400)
	for _, accept := range []string{"", "*/*", "text/csv;q=1", "text/csv;q=0", "application/json, text/csv"} {
		r := request("1", window, accept, true, true)
		if r.Code != 200 || !strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") ||
			r.Header().Get("Content-Disposition") != "" || !slices.Contains(r.Header().Values("Vary"), "Accept") {
			t.Fatalf("JSON compatibility changed for Accept %q: %d %v", accept, r.Code, r.Header())
		}
	}
	read("1", big, window, false, 200)
	csvAmount("1", big, decimal, false)
	csvAmount("2", "999", "0.000000000000000999", false)
	read("2", "999", window, false, 200)
	if err := database.Migrate(ctx, mig, runner, steps); err != nil {
		t.Fatal(err)
	}
	read("1", big, window, true, 200)
	csvAmount("1", big, decimal, true)
	read("1", "", next, true, 200)
	read("2", "999", window, true, 200)
	empty := parseCSV("1", next, to, later, true)
	if empty[0] != "empty" || !slices.Equal(empty[8:], make([]string, 10)) {
		t.Fatalf("empty CSV invented totals: %v", empty)
	}
	// A pending row plus a matching published effect is not a payment.
	exec("UPDATE huetix_m0.inbox SET state='pending' WHERE tx_hash=$1", "0x"+strings.Repeat("1", 64))
	read("1", "", window, true, 503)
	read("1", "", next, true, 503)
	requireCSVError("1", window, true, true, 503)
	requireCSVError("1", next, true, true, 503)
	csvAmount("2", "999", "0.000000000000000999", true)
	read("2", "", next, true, 200)
	read("2", "999", window, true, 200)
}
