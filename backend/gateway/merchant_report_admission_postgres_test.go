package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"golang.org/x/crypto/bcrypt"
)

func TestMerchantReportAdmissionKeepsStockWorkerLive(t *testing.T) {
	socket := os.Getenv("HUETIX_MERCHANT_REPORT_ADMISSION_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked disposable PostgreSQL 18.6 on Unix socket")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-report-admission-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated report database socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const name = "huetix_report_admission_fixture"
	const runner = "report_admit_fixture_runtime"
	open := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable", socket, role, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var ok bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()='huetix_report_admission_fixture'
		AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
		AND shobj_description(oid,'pg_database')='huetix-test:merchant-report-admission:isolated-v1'
		FROM pg_database WHERE datname=current_database()`, role).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("unmarked report fixture: %v", err)
		}
		return db
	}
	mig, db := open("report_admit_fixture_migrate"), open(runner)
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

	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(12)
	proj := func(k string) string { return "prj_" + strings.Repeat(k, 32) }
	addr := func(k string) string { return "0x" + strings.Repeat(k, 40) }
	for _, k := range []string{"1", "2"} {
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,$3)", proj(k), username, "isolated-"+k)
		exec("INSERT INTO huetix_m0.recipients(project_id,address) VALUES($1,$2)", proj(k), addr(k))
		exec("INSERT INTO huetix_m0.callback_versions VALUES($1,1,'https://callback.example.org','synthetic-admission-key')", proj(k))
	}
	seed := func(project, trade, raw, tx string, created string) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
		         payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
		         payment_url,start_height,callback_version,created_at,expires_at,status)
		      VALUES($1,$2,$1,56,$3,$4,$5::numeric,1,1,$5::numeric*0.000000000000000001,'legacy-half-up18','fixture',
		             $6::timestamptz,'https://pay.example.org/pay',1,1,$6::timestamptz,$6::timestamptz+interval '20 min','waiting')`,
			trade, proj(project), orderstore.TokenContract, addr(project), raw, created)
		if tx == "" {
			return
		}
		exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
		         block_hash,block_height,block_time,tx_index,global_index,state)
		      VALUES(56,$1,0,$2,'[]','fixture','fixture',$3,$4::numeric,'fixture',2,
		          extract(epoch FROM $5::timestamptz)::bigint+1,0,0,'pending')`,
			tx, orderstore.TokenContract, addr(project), raw, created)
	}
	const epoch = "2026-12-04T00:00:00Z"
	seed("1", "report-only-invoice", "1000000000000000000", "", "2026-12-07T00:00:00Z")
	idleHash, heldHash := "0x"+strings.Repeat("a", 64), "0x"+strings.Repeat("b", 64)
	seed("2", "idle-stock-payment", "1000000000000000001", idleHash, epoch)
	seed("2", "while-report-payment", "1000000000000000002", heldHash, epoch)
	worker, err := settlement.NewWorker(db, freezeCallback)
	if err != nil {
		t.Fatal(err)
	}
	book := func(hash string) time.Duration {
		t.Helper()
		start := time.Now()
		res, err := worker.Process(ctx, settlement.Key{ChainID: 56, TxHash: hash})
		if err != nil || res.Disposition != settlement.Booked || res.ProjectID != proj("2") {
			t.Fatalf("stock settlement not booked: %s %v", res.Disposition, err)
		}
		return time.Since(start)
	}
	idle := book(idleHash)
	blocker, err := mig.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	// Only the report depends on a TON fact relation when computing its
	// cross-rail snapshot. The independent BSC settlement can still work.
	if _, err = blocker.ExecContext(ctx, "LOCK TABLE huetix_m0.ton_dispositions IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	request := func(requestCtx context.Context, k string, authorized, csv bool) *httptest.ResponseRecorder {
		uri := origin + "/api/admin/projects/" + proj(k) + "/report?from=2026-12-07T00:00:00Z&to=2026-12-08T00:00:00Z"
		req := httptest.NewRequest(http.MethodGet, uri, nil).WithContext(requestCtx)
		if csv {
			req.Header.Set("Accept", "text/csv")
		}
		if authorized {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", loginReply.Data.CSRF)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	firstCtx, closeFirst := context.WithTimeout(ctx, 4*time.Second)
	defer closeFirst()
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request(firstCtx, "1", true, true) }()
	for i := 0; i < 100; i++ {
		select {
		case w := <-first:
			t.Fatalf("report did not wait on a real SQL relation: %d %s", w.Code, w.Body)
		default:
		}
		var waiting bool
		if err := mig.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks
			WHERE relation='huetix_m0.ton_dispositions'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting && db.Stats().InUse == 1 {
			break
		}
		if i == 99 {
			t.Fatal("no report checked out a connection")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if db.Stats().InUse != 1 {
		t.Fatalf("one admitted report must use one connection: %+v", db.Stats())
	}
	pinCtx, cancelPin := context.WithTimeout(ctx, time.Second)
	defer cancelPin()
	var pinned []*sql.Conn
	defer func() {
		for _, c := range pinned {
			_ = c.Close()
		}
	}()
	for i := 0; i < 11; i++ {
		c, err := db.Conn(pinCtx)
		if err != nil {
			t.Fatal(err)
		}
		pinned = append(pinned, c)
	}
	before := db.Stats()
	if before.InUse != 12 {
		t.Fatalf("fixture did not pin the shared pool: %+v", before)
	}
	// Authentication on this route must remain SQL-free before the report
	// guard. Any future SQL in RequireOwner, or any project lookup before
	// admission, would get stuck in the fully occupied pool and count waits.
	const burst = 24
	var wg sync.WaitGroup
	out := make(chan *httptest.ResponseRecorder, burst)
	start := time.Now()
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			attempt, done := context.WithTimeout(ctx, 500*time.Millisecond)
			defer done()
			k := "1"
			if i%2 == 1 {
				k = "9"
			} // non-existent; indistinguishable during overload
			out <- request(attempt, k, true, i%4 < 2)
		}(i)
	}
	wg.Wait()
	close(out)
	delay := time.Since(start)
	after := db.Stats()
	for w := range out {
		if w.Code != 503 || w.Header().Get("Retry-After") != "2" || w.Header().Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || w.Header().Get("Content-Disposition") != "" ||
			w.Body.String() != `{"code":503,"error":{"code":"owner_unavailable"}}` {
			t.Fatalf("unsafe overload response: %d %s", w.Code, w.Body)
		}
	}
	if delay >= time.Second || before.WaitCount != after.WaitCount || after.InUse != 12 ||
		before.OpenConnections != after.OpenConnections {
		t.Fatalf("rejected requests used PostgreSQL or blocked on the pool: elapsed=%s waits=%d→%d inuse=%d→%d",
			delay, before.WaitCount, after.WaitCount, before.InUse, after.InUse)
	}
	if w := request(ctx, "1", false, true); w.Code != 403 || w.Header().Get("Retry-After") != "" {
		t.Fatalf("report admission bypassed session gate: %d", w.Code)
	}
	for _, c := range pinned {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	pinned = nil
	pool := db.Stats()
	if pool.InUse != 1 {
		t.Fatalf("admitted report stopped or took more than its own connection: %+v", pool)
	}
	under := book(heldHash)
	select {
	case w := <-first:
		t.Fatalf("worker/overload unexpectedly ended held report: %d", w.Code)
	default:
	}
	var effects, outbox int
	err = db.QueryRowContext(ctx, `SELECT count(e.event_id),count(o.event_id) FROM huetix_m0.payment_effects e
		LEFT JOIN huetix_m0.callback_outbox o ON (o.project_id,o.trade_id,o.event_id)=(e.project_id,e.trade_id,e.event_id)
		WHERE e.trade_id IN ('idle-stock-payment','while-report-payment') AND e.project_id=$1`, proj("2")).Scan(&effects, &outbox)
	if err != nil || effects != 2 || outbox != 2 {
		t.Fatalf("concurrent worker did not preserve exact effects/outbox: %d/%d %v", effects, outbox, err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-first:
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/csv; charset=utf-8" ||
			!strings.Contains(w.Body.String(), "invoice_count") {
			t.Fatalf("admitted read not resumed: %d %s", w.Code, w.Body)
		}
	case <-ctx.Done():
		t.Fatal("admitted report never resumed")
	}
	if w := request(ctx, "1", true, false); w.Code != 200 {
		t.Fatalf("report slot was not released: %d %s", w.Code, w.Body)
	}

	// The earlier interrupted history benchmark did not reach this assertion.
	// A tiny stock-schema fixture is enough to check the unchanged invariant.
	oldHash := "0x" + strings.Repeat("d", 64)
	seed("1", "old-out-of-window", "1000000000000000003", oldHash, "2025-01-01T00:00:00Z")
	exec("UPDATE huetix_m0.orders SET status='paid' WHERE trade_id='old-out-of-window'")
	exec("UPDATE huetix_m0.inbox SET state='settled' WHERE tx_hash=$1", oldHash)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
		VALUES('isolated-bad',56,$1,0,$2,'old-out-of-window')`, oldHash, proj("2"))
	for _, k := range []string{"1", "2"} {
		for _, csv := range []bool{false, true} {
			r := request(ctx, k, true, csv)
			if r.Code != 503 || strings.Contains(r.Body.String(), "totals") || r.Header().Get("Retry-After") != "" ||
				!strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") || r.Header().Get("Content-Disposition") != "" {
				t.Fatalf("out-of-window corrupt effect did not fail closed: %d %s", r.Code, r.Body)
			}
		}
	}
	t.Log("old cross-project effect outside period: both reports 503 without totals")
	t.Logf("pool cap=%d before=%d after=%d wait_count_before=%d after=%d burst=%d elapsed=%s report_connections_after_unpin=%d booked_idle=%s booked_under_held_report=%s effects/outbox=%d/%d",
		after.MaxOpenConnections, before.InUse, after.InUse, before.WaitCount, after.WaitCount, burst, delay, pool.InUse, idle, under, effects, outbox)
}
