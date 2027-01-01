package gateway

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"mime"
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

func TestMerchantReportAndStockSettlementOverlap(t *testing.T) {
	socket := os.Getenv("HUETIX_MERCHANT_REPORT_LOAD_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked disposable PostgreSQL 18.6 on Unix socket")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), "huetix-report-load-pg-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated report database socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	const name = "huetix_report_load_fixture"
	const runner = "report_load_runtime"
	open := func(role, application string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable application_name=%s", socket, role, name, application))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var ok bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()='huetix_report_load_fixture'
		AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
		AND shobj_description(oid,'pg_database')='huetix-test:merchant-report-overlap:isolated-v1'
		FROM pg_database WHERE datname=current_database()`, role).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("unmarked report fixture: %v", err)
		}
		return db
	}
	mig, db := open("report_load_migrate", "huetix_report_load_migrator"), open(runner, "huetix_report_load_app")
	// This separate read-only observation connection isn't in the app's 12-slot pool.
	watcher := open(runner, "huetix_report_load_observer")
	var virgin bool
	if err := mig.QueryRowContext(ctx, "SELECT to_regnamespace('huetix_m0') IS NULL").Scan(&virgin); err != nil || !virgin {
		t.Fatal("expected fresh marked disposable database")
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
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	auth.Mount(router)
	server := httptest.NewUnstartedServer(router)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	host := strings.TrimPrefix(origin, "https://")
	login, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/auth/login",
		strings.NewReader(`{"username":"fixture-owner","password":"fixture-owner-password"}`))
	if err != nil {
		t.Fatal(err)
	}
	login.Host = host
	login.Header.Set("Origin", origin)
	login.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(login)
	if err != nil {
		t.Fatal(err)
	}
	var loginReply struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		} `json:"data"`
	}
	err = json.NewDecoder(resp.Body).Decode(&loginReply)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || len(resp.Cookies()) != 1 || loginReply.Data.CSRF == "" || resp.ProtoMajor != 2 {
		t.Fatalf("absent fixture TLS/HTTP2 owner session: %v", err)
	}
	cookie := resp.Cookies()[0]
	exec := func(sqlText string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sqlText, args...); err != nil {
			t.Fatal(err)
		}
	}

	// No enlarged test pool. Use the same default as the application.
	if got := db.Stats().MaxOpenConnections; got != 12 {
		t.Fatalf("stock pool capacity %d, want 12", got)
	}
	proj := func(k string) string { return "prj_" + strings.Repeat(k, 32) }
	addr := func(k string) string { return "0x" + strings.Repeat(k, 40) }
	for _, k := range []string{"1", "2"} {
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,$3)", proj(k), username, "fixture-"+k)
		exec("INSERT INTO huetix_m0.recipients(project_id,address) VALUES($1,$2)", proj(k), addr(k))
		exec("INSERT INTO huetix_m0.callback_versions VALUES($1,1,'https://callback.example.org','synthetic-workload-key')", proj(k))
	}
	// Half paid with actual effect, immutable disposition and promoted delivery
	// evidence. All amounts and source times are deterministic, no RPC calls.
	seed := func(mark, first, last int, stamp string, step int, counted bool) {
		t.Helper()
		k := fmt.Sprint(mark)
		if !counted {
			exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
			 payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
			 payment_url,start_height,callback_version,created_at,expires_at,status)
			 SELECT 's'||g,$1,'s'||g,56,$2,$3,(1000000000000000000+g::bigint),1,1,
			 (1000000000000000000+g::bigint)*0.000000000000000001,
			 'legacy-half-up18','fixture', $6::timestamptz,
			 'https://pay.example.org/pay',0,1,$6::timestamptz+g*$7*interval '1 second',
			 $6::timestamptz+(g*$7+1200)*interval '1 second',
			 CASE WHEN g%2=0 THEN 'paid' ELSE 'expired' END
			 FROM generate_series($4::integer,$5::integer) g`, proj(k), orderstore.TokenContract, addr(k), first, last, stamp, step)
		} else {
			exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
			 payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
			 payment_url,start_height,callback_version,created_at,expires_at,status)
			 SELECT 's'||g,$1,'s'||g,56,$2,$3,(1000000000000000000+g::bigint),1,1,
			 (1000000000000000000+g::bigint)*0.000000000000000001,
			 'legacy-half-up18','fixture', $6::timestamptz, 'https://pay.example.org/pay',0,1,
			 $6::timestamptz+ (g-$4::integer)*$7*interval '1 second',
			 $6::timestamptz+((g-$4::integer)*$7+1200)*interval '1 second',
			 CASE WHEN g%2=0 THEN 'paid' ELSE 'expired' END
			 FROM generate_series($4::integer,$5::integer) g`, proj(k), orderstore.TokenContract, addr(k), first, last, stamp, step)
		}
		exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
			 block_hash,block_height,block_time,tx_index,global_index,state)
			SELECT 56,'0x'||lpad(to_hex(g::bigint),64,'0'),0,o.token_contract,'[]','fixture','fixture',o.recipient,o.payable_raw,
			   'fixture',g+1,extract(epoch FROM o.created_at)::bigint+1,0,0,'settled'
			FROM generate_series($1::integer,$2::integer) g JOIN huetix_m0.orders o ON o.trade_id='s'||g WHERE g%2=0`, first, last)
		exec(`INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
			SELECT o.trade_id,56,'0x'||lpad(to_hex(g::bigint),64,'0'),0,o.project_id,o.trade_id
			FROM generate_series($1::integer,$2::integer) g JOIN huetix_m0.orders o ON o.trade_id='s'||g WHERE g%2=0`, first, last)
		exec(`INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
			SELECT e.event_id,e.project_id,e.trade_id,'https://callback.example.org','project-callback','1',decode('ab','hex')
			FROM generate_series($1::integer,$2::integer) g JOIN huetix_m0.payment_effects e ON e.event_id='s'||g WHERE g%2=0`, first, last)
		exec(`INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
			SELECT e.chain_id,e.tx_hash,e.ordinal,'booked',e.project_id,e.trade_id,e.event_id
			FROM generate_series($1::integer,$2::integer) g JOIN huetix_m0.payment_effects e ON e.event_id='s'||g WHERE g%2=0`, first, last)
	}
	seed(1, 100001, 100064, "2026-12-07T00:00:00Z", 120, true)
	seed(1, 102001, 102128, "2026-11-08T00:00:00Z", 7200, true)
	seed(2, 110001, 110016, "2026-12-07T00:00:00Z", 120, true)
	seed(2, 112001, 112048, "2026-11-20T00:00:00Z", 14400, true)
	seed(1, 1, 20480, "2025-01-01T00:00:00Z", 300, false)
	worker, err := settlement.NewWorker(db, freezeCallback)
	if err != nil {
		t.Fatal(err)
	}
	// Six preseeded B invoices outside the queried period. Each arm uses a
	// distinct invoice/receipt and calls the unmodified worker exactly once.
	type booking struct{ id, hash string }
	var payments []booking
	for i := 0; i < 6; i++ {
		one := booking{fmt.Sprintf("overlap-workload-%d", i), fmt.Sprintf("0x%064x", 900000+i)}
		raw := fmt.Sprint(int64(2000000000000000000) + int64(i))
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,
			price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,payment_url,start_height,
			callback_version,created_at,expires_at,status)
			VALUES($1,$2,$1,56,$3,$4,$5::numeric,2,1,$5::numeric*0.000000000000000001,'legacy-half-up18','fixture',
			'2026-10-02 00:00:00Z','https://pay.example.org/pay',1,1,'2026-10-02 00:00:00Z','2026-10-02 00:20:00Z','waiting')`,
			one.id, proj("2"), orderstore.TokenContract, addr("2"), raw)
		exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,
			block_height,block_time,tx_index,global_index,state)
			VALUES(56,$1,0,$2,'[]','fixture','fixture',$3,$4::numeric,'fixture',900001,
			extract(epoch FROM '2026-10-02 00:00:01Z'::timestamptz)::bigint,0,0,'pending')`,
			one.hash, orderstore.TokenContract, addr("2"), raw)
		payments = append(payments, one)
	}
	if _, err = mig.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	readFingerprint := func(mark string) string {
		t.Helper()
		const sqlText = `SELECT string_agg(x,':' ORDER BY label) FROM (
		  SELECT 'orders' label,count(*)||':'||md5(string_agg(o.trade_id||'/'||o.status||'/'||o.payable_raw::text||'/'||o.recipient,',' ORDER BY o.trade_id)) x
		  FROM huetix_m0.orders o WHERE o.project_id=$1 AND o.trade_id LIKE 's%'
		  UNION ALL SELECT 'evidence', count(*)||':'||md5(string_agg(e.trade_id||'/'||e.tx_hash||'/'||encode(f.signed_body,'hex'),',' ORDER BY e.trade_id))
		  FROM huetix_m0.payment_effects e JOIN huetix_m0.callback_outbox f USING(event_id)
		  WHERE e.project_id=$1 AND e.trade_id LIKE 's%') facts`
		var fingerprint string
		if e := watcher.QueryRowContext(ctx, sqlText, proj(mark)).Scan(&fingerprint); e != nil {
			t.Fatal(e)
		}
		return fingerprint
	}
	baselineA, baselineB := readFingerprint("1"), readFingerprint("2")
	if !strings.Contains(baselineA, "10336:") || !strings.Contains(baselineA, "20672:") ||
		!strings.Contains(baselineB, "32:") || !strings.Contains(baselineB, "64:") {
		t.Fatal("incomplete fixed historical fixture")
	}

	type answer struct {
		status  int
		body    []byte
		headers http.Header
		elapsed time.Duration
		err     error
	}
	report := func(ctx context.Context, k, accept string) answer {
		uri := server.URL + "/api/admin/projects/" + proj(k) + "/report?from=2026-11-07T00:00:00Z&to=2026-12-08T00:00:00Z"
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
		if e != nil {
			return answer{err: e}
		}
		req.Host = host
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Huetix-CSRF", loginReply.Data.CSRF)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		req.AddCookie(cookie)
		start := time.Now()
		res, e := client.Do(req)
		if e != nil {
			return answer{err: e, elapsed: time.Since(start)}
		}
		body, e := io.ReadAll(io.LimitReader(res.Body, 16384))
		_ = res.Body.Close()
		return answer{res.StatusCode, body, res.Header, time.Since(start), e}
	}
	validCSV := func(q answer) {
		t.Helper()
		if q.err != nil || q.status != 200 || !(q.headers.Get("Content-Type") == "text/csv; charset=utf-8") {
			t.Fatalf("not actual CSV: %v / %d / %s", q.err, q.status, q.body)
		}
		matrix, e := csv.NewReader(strings.NewReader(string(q.body))).ReadAll()
		if e != nil || len(matrix) != 2 || len(matrix[1]) != 18 || matrix[1][8] != "usdt.bep20" ||
			matrix[1][12] != "192" || matrix[1][15] != "96" {
			t.Fatalf("A incomplete report %v %v", e, matrix)
		}
	}
	warmA := report(ctx, "1", "text/csv")
	validCSV(warmA)
	warmB := report(ctx, "2", "")
	if warmB.err != nil || warmB.status != 200 || !strings.Contains(string(warmB.body), `"invoice_count":64`) ||
		!strings.Contains(string(warmB.body), `"payment_count":32`) {
		t.Fatalf("B baseline not exact: %d/%v/%s", warmB.status, warmB.err, warmB.body)
	}

	type activeQuery struct {
		pid   int
		began time.Time
		wait  string
	}
	readActive := func() (activeQuery, error) {
		var active activeQuery
		// Actual active shared PostgreSQL query, not a fixture barrier/lock
		// or an opaque long-lived HTTP request. Pin both PID and query_start.
		e := watcher.QueryRowContext(ctx, `SELECT pid,query_start,coalesce(wait_event_type,'')
		 FROM pg_stat_activity WHERE datname=current_database()
		 AND application_name='huetix_report_load_app' AND state='active'
		 AND position('Read-only merchant reporting snapshot' in query)>0 ORDER BY query_start LIMIT 1`).Scan(&active.pid, &active.began, &active.wait)
		return active, e
	}
	book := func(p booking) time.Duration {
		t.Helper()
		start := time.Now()
		r, e := worker.Process(ctx, settlement.Key{ChainID: 56, TxHash: p.hash})
		elapsed := time.Since(start)
		if e != nil || r.Disposition != settlement.Booked || r.ProjectID != proj("2") {
			t.Fatalf("stock B booking did not complete: %s %v", r.Disposition, e)
		}
		return elapsed
	}
	type armMetrics struct {
		booking, csv, refused time.Duration
		wait                  uint64
		refusedCount          int
		proof, budget         bool
		inUse, open           int
	}
	sample := func(repeat int, heavy bool, p booking) armMetrics {
		t.Helper()
		before := db.Stats()
		if before.InUse != 0 {
			t.Fatal("previous arm retained a runtime connection")
		}
		if !heavy {
			d := book(p)
			after := db.Stats()
			if after.WaitCount != before.WaitCount || after.InUse != 0 {
				t.Fatal("unexpected idle pool waits")
			}
			t.Logf("arm=%d idle booked=%s DBWaitCount=%d→%d open=%d→%d", repeat, d, before.WaitCount, after.WaitCount, before.OpenConnections, after.OpenConnections)
			return armMetrics{booking: d}
		}
		main := make(chan answer, 1)
		startCSV := time.Now()
		go func() { main <- report(ctx, "1", "text/csv") }()
		var seen activeQuery
		deadline := time.Now().Add(2 * time.Second)
		for {
			if time.Now().After(deadline) {
				t.Fatal("no actual active report SQL in bounded fixture")
			}
			q, e := readActive()
			if e == nil && q.wait != "Lock" {
				// pgx can first expose the Parse/Describe phase as an
				// active query too. Observe stable execution across samples.
				time.Sleep(15 * time.Millisecond)
				now, e := readActive()
				if e != nil && e != sql.ErrNoRows {
					t.Fatal(e)
				}
				if e == nil && now.pid == q.pid && now.began.Equal(q.began) && now.wait != "Lock" {
					seen = now
					break
				}
			}
			if e != nil && e != sql.ErrNoRows {
				t.Fatal(e)
			}
			select {
			case r := <-main:
				t.Fatalf("report finished before active SQL proof: %d %v", r.status, r.err)
			default:
			}
			time.Sleep(2 * time.Millisecond)
		}
		const burst = 24
		ready := make(chan struct{})
		out := make(chan answer, burst)
		var wg sync.WaitGroup
		wg.Add(burst)
		for i := 0; i < burst; i++ {
			go func(i int) {
				defer wg.Done()
				<-ready
				k, accept := "1", ""
				if i%2 == 1 {
					k = "9"
				} // same overload response for missing id.
				if i%4 < 2 {
					accept = "text/csv"
				}
				out <- report(ctx, k, accept)
			}(i)
		}
		atBurst := time.Now()
		close(ready)
		d := book(p)
		afterBook := time.Now()
		afterQuery, e := readActive()
		proof := e == nil && afterQuery.pid == seen.pid && afterQuery.began.Equal(seen.began) && afterQuery.wait != "Lock"
		t.Logf("SQL probe arm=%d before_pid=%d query_start=%s wait=%q after_pid=%d query_start=%s wait=%q read_err=%v",
			repeat, seen.pid, seen.began.UTC().Format(time.RFC3339Nano), seen.wait,
			afterQuery.pid, afterQuery.began.UTC().Format(time.RFC3339Nano), afterQuery.wait, e)
		if e != nil && e != sql.ErrNoRows {
			t.Fatal(e)
		}
		overlapPool := db.Stats()
		wg.Wait()
		close(out)
		refused := 0
		var refusalMax time.Duration
		for q := range out {
			if q.err != nil || q.status != 503 || q.headers.Get("Retry-After") != "2" ||
				q.headers.Get("Content-Disposition") != "" || !strings.HasPrefix(q.headers.Get("Content-Type"), "application/json") ||
				string(q.body) != `{"code":503,"error":{"code":"owner_unavailable"}}` {
				t.Fatalf("burst request not a safe early refusal: %d %v %s", q.status, q.err, q.body)
			}
			refused++
			refusalMax = max(refusalMax, q.elapsed)
		}
		complete := <-main
		validCSV(complete)
		if string(complete.body) != string(warmA.body) {
			t.Fatal("A report changed during booking B")
		}
		after := db.Stats()
		if refused != burst || before.WaitCount != after.WaitCount || before.WaitDuration != after.WaitDuration || after.InUse != 0 ||
			(proof && overlapPool.InUse != 1) {
			t.Fatalf("unexpected report pool/admission evidence: refused=%d overlap=%+v before=%+v after=%+v", refused, overlapPool, before, after)
		}
		t.Logf("arm=%d loaded booked=%s CSV=%s SQL_seen=%s worker_started=%s worker_finished=%s full_overlap=%t refusals=%d max_HTTP_refusal=%s DBWaitCount=%d→%d inuse_after_worker=%d app_open=%d→%d",
			repeat, d, complete.elapsed, seen.began.UTC().Format(time.RFC3339Nano), atBurst.Sub(startCSV), afterBook.Sub(startCSV),
			proof, refused, refusalMax, before.WaitCount, after.WaitCount, overlapPool.InUse, before.OpenConnections, after.OpenConnections)
		return armMetrics{booking: d, csv: complete.elapsed, refused: refusalMax, wait: uint64(after.WaitCount - before.WaitCount),
			refusedCount: refused, proof: proof, budget: true, inUse: overlapPool.InUse, open: after.OpenConnections}
	}
	overlapped := 0
	for repeat := 0; repeat < 3; repeat++ {
		var idle, load armMetrics
		if repeat%2 == 0 {
			idle = sample(repeat+1, false, payments[2*repeat])
			load = sample(repeat+1, true, payments[2*repeat+1])
		} else {
			load = sample(repeat+1, true, payments[2*repeat])
			idle = sample(repeat+1, false, payments[2*repeat+1])
		}
		if load.proof {
			overlapped++
		}
		t.Logf("PAIR %d idle=%s loaded=%s delta=%s exact_overlap=%t", repeat+1, idle.booking, load.booking, load.booking-idle.booking, load.proof)
	}
	afterB := report(ctx, "2", "")
	if afterB.err != nil || afterB.status != 200 || string(afterB.body) != string(warmB.body) || readFingerprint("1") != baselineA ||
		readFingerprint("2") != baselineB {
		t.Fatal("preceding controlled histories or reported B totals changed")
	}
	var booked, distinctInvoices, outbox, payloads, delivered int
	e := watcher.QueryRowContext(ctx, `SELECT count(*), count(DISTINCT e.trade_id),count(f.event_id),count(DISTINCT f.signed_body),
	   (SELECT count(*) FROM huetix_m0.callback_delivery d JOIN huetix_m0.callback_outbox o USING(event_id) WHERE o.trade_id LIKE 'overlap-workload-%')
	  FROM huetix_m0.payment_effects e JOIN huetix_m0.orders o USING(trade_id)
	  LEFT JOIN huetix_m0.callback_outbox f USING(event_id)
	  WHERE e.trade_id LIKE 'overlap-workload-%' AND o.status='paid' AND e.project_id=$1 AND o.project_id=$1`, proj("2")).
		Scan(&booked, &distinctInvoices, &outbox, &payloads, &delivered)
	if e != nil || booked != 6 || distinctInvoices != 6 || outbox != 6 || payloads != 6 || delivered != 0 || overlapped == 0 {
		t.Fatalf("invalid bounded qualification %d/%d/%d/%d delivered=%d full-overlaps=%d %v", booked, distinctInvoices, outbox, payloads, delivered, overlapped, e)
	}
	if ct, _, _ := mime.ParseMediaType(warmA.headers.Get("Content-Type")); ct != "text/csv" {
		t.Fatal("expected CSV baseline")
	}
	t.Logf("PASS 20,480 old A, small B; earlier histories + A and B period reports unchanged; 6/6 B invoices produced exactly one effect and frozen signed body each, no deliveries; %d/3 exact before/after active PostgreSQL overlaps", overlapped)
}
