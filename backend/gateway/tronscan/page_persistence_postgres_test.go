package tronscan

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// This tracer counts actual driver command invocations, not SQL strings in
// app logs, elapsed time, or HTTP starts. Use exec mode without prepare/cache
// traffic. It never retains or prints query arguments or connection settings.
type pagePersistTrace struct{ writes, commands int }

func (p *pagePersistTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	s := strings.TrimSpace(d.SQL)
	if s != "begin" && s != "commit" && s != "rollback" {
		p.commands++
	}
	if strings.HasPrefix(s, "INSERT INTO huetix_m0.tron_receipt_jobs AS j") {
		p.writes++
	}
	return ctx
}

func (*pagePersistTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type pagePersistSource struct {
	method, account, fingerprint string
	lo, hi                       int64
	page                         tron.Page
	historyErr                   error
	history, other               int
}

func (p *pagePersistSource) Head(context.Context) (tron.Header, error) {
	p.other++
	return tron.Header{}, errors.New("unexpected fixture head request")
}

func (p *pagePersistSource) Resolve(context.Context, string, string, string, tron.Header) (tron.Resolution, error) {
	p.other++
	return tron.Resolution{}, errors.New("unexpected fixture receipt request")
}

func (p *pagePersistSource) HistoryPage(_ context.Context, method, account string, lo, hi int64, fingerprint string) (tron.Page, error) {
	p.history++
	if method != p.method || account != p.account || lo != p.lo || hi != p.hi || fingerprint != p.fingerprint {
		return tron.Page{}, errors.New("fixture page window changed")
	}
	return p.page, p.historyErr
}

// Run unchanged with the stock worker (loop) or a disposable Go overlay of
// just the persistence loop (bulk). Each run requires a fresh marked PG18.6
// with ordinary separated roles; no network, provider, funds, or live DSN.
func TestTRONPagePersistenceParityPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_TRON_PAGE_BATCH_SOCKET")
	if socket == "" {
		t.Skip("requires disposable marked PG18.6 peer Unix socket")
	}
	mode := os.Getenv("HUETIX_TRON_PAGE_ALGORITHM")
	if mode != "loop" && mode != "bulk" {
		t.Fatal("choose the baseline loop or transient bulk test arm")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || filepath.Clean(socket) != socket ||
		!regexp.MustCompile(`^/[A-Za-z0-9_./-]*/[.]huetix-tron-page-batch[.][A-Za-z0-9]+/socket$`).MatchString(socket) {
		t.Fatal("not the isolated fixture socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const name, migrator, runtime = "huetix_tron_page_batch", "tron_page_migrate", "tron_page_runtime"
	trace := &pagePersistTrace{}
	open := func(role string) *sql.DB {
		t.Helper()
		cfg, err := pgx.ParseConfig(fmt.Sprintf("host=%s port=5432 dbname=%s user=%s sslmode=disable connect_timeout=5", socket, name, role))
		if err != nil || cfg.Host != socket || cfg.Password != "" || len(cfg.Fallbacks) != 0 {
			t.Fatal("refusing unexpected PostgreSQL configuration")
		}
		cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
		if role == runtime {
			cfg.Tracer = trace
		}
		db := stdlib.OpenDB(*cfg)
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db.Close() })
		var ok bool
		err = db.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND inet_server_addr() IS NULL
			AND current_setting('server_version_num')='180006' AND current_setting('listen_addresses')=''
			AND to_regnamespace('huetix_m0') IS NULL
			AND pg_get_userbyid(datdba)=$3 AND shobj_description(oid,'pg_database')='huetix-test:tron-page-batch:isolated-v1'
			AND NOT (SELECT rolsuper OR rolcreatedb OR rolcreaterole OR rolbypassrls OR rolreplication
			  FROM pg_roles WHERE rolname=current_user)
			FROM pg_database WHERE datname=current_database()`, name, role, migrator).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("wrong fixture marker, version or role")
		}
		return db
	}
	mig, db := open(migrator), open(runtime)
	exec := func(label, q string, args ...any) {
		t.Helper()
		if _, err := mig.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("fixture setup failed: %s", label)
		}
	}
	assert := func(label, q string, args ...any) {
		t.Helper()
		var ok bool
		if err := mig.QueryRowContext(ctx, q, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("fixture invariant failed: %s", label)
		}
	}
	assert("ordinary runtime privileges", `SELECT NOT has_database_privilege($1::name,current_database(),'CREATE')
		AND NOT has_schema_privilege($1::name,'public','CREATE') AND NOT pg_has_role($1::name,$2::name,'MEMBER')`, runtime, migrator)
	exec("stock TRON scanner schema", "CREATE SCHEMA huetix_m0; GRANT USAGE ON SCHEMA huetix_m0 TO "+runtime+";"+SchemaSQL+strings.ReplaceAll(GrantsSQL, "{{runtime}}", runtime))

	method, a, b := tron.USDT, "41"+strings.Repeat("a", 40), "41"+strings.Repeat("b", 40)
	id := func(n int) string { return fmt.Sprintf("%064x", n) }
	lo := time.Now().UnixMilli() - 90_000
	hi := lo + 60_000
	h := tron.Header{Number: 101, ID: id(101), TimeMS: hi + 30_000}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("cannot begin fixture watch setup")
	}
	defer tx.Rollback()
	for _, account := range []string{a, b} {
		if err := RegisterWatch(ctx, tx, method, account, tron.Header{Number: 100, ID: id(100), TimeMS: lo}); err != nil {
			t.Fatal("cannot register fixture watch")
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal("cannot save fixture watches")
	}
	exec("only A audit due", `UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE NOT (recipient_hex=$1 AND lane='audit')`, a)
	exec("previous exact continuation", `UPDATE huetix_m0.tron_scan_tracks SET page_lo=$2,page_hi=$3,cycle_hi=$3,
		fingerprint='first-fingerprint',page_no=1,attempts=3,last_error='history_unavailable' WHERE recipient_hex=$1 AND lane='audit'`, a, lo, hi)
	token := sha256.Sum256([]byte("first-fingerprint"))
	exec("earlier token", `INSERT INTO huetix_m0.tron_scan_tokens(method,recipient_hex,lane,job_key,token_hash) VALUES($1,$2,'audit','',$3)`, method, a, token[:])
	// All seeds exist before the page; the prior disjoint window must not
	// be merged into a convex hull. NULL remains SQL NULL in both cases.
	exec("mixed existing jobs", `INSERT INTO huetix_m0.tron_receipt_jobs
		(method,recipient_hex,tx_id,windows,state,checked_at,check_time_ms,next_due,attempts,last_error,reason,result_hash)
		SELECT $1,$2,x.id,int8multirange(int8range($3::bigint-20000,$3::bigint-10000,'[)')),
			x.state,x.checked,x.check_time,'2099-01-01T00:00:00Z',3,'receipt_pending','fixture',decode(repeat('01',32),'hex')
		FROM (VALUES ($4,'pending',NULL::timestamptz,NULL::bigint),
			($5,'outside',NULL::timestamptz,$3::bigint+1),($6,'outside',NULL::timestamptz,NULL::bigint),
			($7,'verified',to_timestamp(($3::bigint-75600000)::double precision/1000),NULL::bigint),
			($8,'verified',to_timestamp(($3::bigint-68400000)::double precision/1000),NULL::bigint),
			($9,'ignored',NULL::timestamptz,NULL::bigint)) x(id,state,checked,check_time)`,
		method, a, lo, id(1), id(2), id(3), id(4), id(5), id(6))
	exec("independent B receipt job", `INSERT INTO huetix_m0.tron_receipt_jobs(method,recipient_hex,tx_id,windows)
		VALUES($1,$2,$3,int8multirange(int8range($4::bigint-60,$4::bigint-50,'[)')))`, method, b, id(1), lo)
	source := &pagePersistSource{method: method, account: a, lo: lo, hi: hi}
	w := NewWorker(db, source)
	arm := func(fingerprint string) *claim {
		t.Helper()
		c, err := w.claim(ctx, h, false)
		if err != nil || c == nil || c.lane != "audit" || c.m != method || c.a != a || c.lo != lo || c.hi != hi || c.fp != fingerprint {
			t.Fatal("reopened claim did not retain the exact audit page window")
		}
		return c
	}
	run := func(c *claim, page tron.Page) (pagePersistTrace, error) {
		t.Helper()
		source.fingerprint, source.page = c.fp, page
		*trace = pagePersistTrace{}
		before := source.history
		err := w.processPage(ctx, c, h)
		if source.history != before+1 || source.other != 0 {
			t.Fatal("page persistence changed source calls")
		}
		return *trace, err
	}
	wantWrites := func(n int) int {
		if mode == "bulk" && n > 0 {
			return 1
		}
		return n
	}
	ids := make([]string, 0, 200)
	for n := 200; n >= 1; n-- {
		ids = append(ids, id(n))
	}
	dense, err := run(arm("first-fingerprint"), tron.Page{TxIDs: ids, Next: "second-fingerprint"})
	if err != nil || dense.writes != wantWrites(200) || dense.commands != wantWrites(200)+4 {
		t.Fatalf("dense page persistence: commands=%d jobs=%d", dense.commands, dense.writes)
	}
	const mixed = `SELECT count(*)=6 AND bool_and((
		j.state=expected.state AND j.windows=int8multirange(int8range($3::bigint-20000,$3::bigint-10000,'[)'),int8range($3,$4,'[)'))
		AND j.attempts=3 AND j.last_error='receipt_pending' AND j.reason='fixture'
		AND j.result_hash IS NOT DISTINCT FROM decode(repeat('01',32),'hex')
		AND (CASE WHEN j.tx_id=$5 THEN j.next_due='2099-01-01T00:00:00Z' ELSE j.next_due='-infinity' END)
		AND j.check_time_ms IS NOT DISTINCT FROM (CASE WHEN j.tx_id=$6 THEN $3+1 ELSE NULL::bigint END)
		AND j.checked_at IS NOT DISTINCT FROM (CASE j.tx_id
			WHEN $8 THEN to_timestamp(($3::bigint-75600000)::double precision/1000)
			WHEN $9 THEN to_timestamp(($3::bigint-68400000)::double precision/1000)
			ELSE NULL::timestamptz END)) IS TRUE)
		FROM huetix_m0.tron_receipt_jobs j JOIN
			(VALUES ($5,'pending'),($6,'pending'),($7,'outside'),($8,'pending'),($9,'verified'),($10,'ignored')) expected(id,state)
		ON expected.id=j.tx_id WHERE (j.method,j.recipient_hex)=($1,$2)`
	mixedArgs := []any{method, a, lo, hi, id(1), id(2), id(3), id(4), id(5), id(6)}
	const newJobs = `WITH scoped AS (
		SELECT tx_id,windows,first_seen,lead(first_seen) OVER (ORDER BY tx_id DESC) AS later
		FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex)=($1,$2) AND tx_id>$5
	), wanted AS (SELECT lpad(to_hex(n),64,'0') AS tx_id FROM generate_series(7,200) AS ids(n))
	SELECT (SELECT count(*) FROM scoped)=194 AND count(*)=194 AND bool_and((
		j.tx_id IS NOT NULL AND j.windows=int8multirange(int8range($3,$4,'[)'))
		AND (j.later IS NULL OR j.first_seen<=j.later)) IS TRUE)
	FROM wanted LEFT JOIN scoped j USING(tx_id)`
	newJobsArgs := []any{method, a, lo, hi, id(6)}
	assert("exact pending backoff, audit age, nullable receipt fields and disjoint windows", mixed, mixedArgs...)
	assert("all 194 new identities, exact windows and input order before timestamp ties", newJobs, newJobsArgs...)

	// A SQL NULL must not be swallowed by bool_and. Try each substitution
	// in an isolated transaction that is always rolled back, never as a
	// second worker or a privileged application change.
	for _, fault := range []struct {
		label, change, invariant string
		id                       int
		args                     []any
	}{
		{"lost result hash", "result_hash=NULL", mixed, 1, mixedArgs},
		{"lost membership time", "check_time_ms=NULL", mixed, 2, mixedArgs},
		{"lost receipt check date", "checked_at=NULL", mixed, 4, mixedArgs},
		{"substituted dense identity", "tx_id=repeat('f',64)", newJobs, 199, newJobsArgs},
		{"substituted dense window", "windows=int8multirange(int8range(1,2,'[)'))", newJobs, 199, newJobsArgs},
	} {
		func() {
			probe, err := mig.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("negative fixture setup: %s", fault.label)
			}
			defer probe.Rollback()
			result, err := probe.ExecContext(ctx, "UPDATE huetix_m0.tron_receipt_jobs SET "+fault.change+
				" WHERE (method,recipient_hex,tx_id)=($1,$2,$3)", method, a, id(fault.id))
			if err != nil {
				t.Fatalf("negative fixture mutation failed: %s", fault.label)
			}
			n, err := result.RowsAffected()
			if err != nil || n != 1 {
				t.Fatalf("negative fixture did not select one job: %s", fault.label)
			}
			var ok bool
			if err := probe.QueryRowContext(ctx, fault.invariant, fault.args...).Scan(&ok); err != nil || ok {
				t.Fatalf("parity must reject: %s", fault.label)
			}
		}()
	}
	assert("negative probes did not persist their fixture mutations", mixed, mixedArgs...)
	assert("negative probes retained all dense jobs", newJobs, newJobsArgs...)
	saved := func(tokens, jobs, page int, fingerprint string) {
		t.Helper()
		assert("bounded durable page and tokens", `SELECT page_lo=$3 AND page_hi=$4 AND cursor_ms=$3 AND cycle_hi=$4
			AND fingerprint=$5 AND page_no=$6 AND (SELECT count(*) FROM huetix_m0.tron_scan_tokens)=$7
			AND (SELECT count(*) FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex)=($1,$2))=$8
			FROM huetix_m0.tron_scan_tracks WHERE (method,recipient_hex,lane,job_key)=($1,$2,'audit','')`,
			method, a, lo, hi, fingerprint, page, tokens, jobs)
	}
	saved(2, 200, 2, "second-fingerprint")
	assert("ordinary healthy prefix clears an unrelated error", `SELECT attempts=0 AND last_error=''
		FROM huetix_m0.tron_scan_tracks WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a)
	// Invalid TxID is deliberately injected after a good candidate, below
	// the stock wire decoder. No live source would emit it. This exercises
	// rollback of the earlier good job and newly inserted token together.
	failed, err := run(arm("second-fingerprint"), tron.Page{TxIDs: []string{id(201), "invalid-tx-id"}, Next: "rolled-back-fingerprint"})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || failed.writes != wantWrites(2) {
		t.Fatal("mid-page constraint did not roll back the real PostgreSQL transaction")
	}
	saved(2, 200, 2, "second-fingerprint")
	// The claim was previously committed. Expire only its test lease,
	// exactly as a later worker would after the ordinary fencing delay.
	exec("simulate lease expiry", `UPDATE huetix_m0.tron_scan_watch SET lease_until='-infinity' WHERE (method,recipient_hex)=($1,$2)`, method, a)
	w = NewWorker(db, source)
	cycle, err := run(arm("second-fingerprint"), tron.Page{TxIDs: []string{id(202)}, Next: "first-fingerprint"})
	if err != nil || cycle.writes != 0 {
		t.Fatal("old continuation token reached receipt writes")
	}
	saved(0, 200, 0, "")
	assert("fingerprint cycle resumes the same fixed window", `SELECT attempts=1 AND last_error='fingerprint_cycle'
		FROM huetix_m0.tron_scan_tracks WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a)
	exec("simulate retry delay", `UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity'
		WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a)
	const replayed = "replayed-fingerprint"
	prefix, err := run(arm(""), tron.Page{Next: replayed})
	if err != nil || prefix.writes != 0 {
		t.Fatal("valid replay prefix changed receipt jobs")
	}
	saved(1, 200, 1, replayed)
	assert("an unfinished replay stays in attention, only for this track", `SELECT attempts=0 AND last_error='fingerprint_cycle'
		AND NOT EXISTS(SELECT FROM huetix_m0.tron_scan_tracks
			WHERE (method,recipient_hex,lane,job_key)<>($1,$2,'audit','') AND last_error<>'')
		FROM huetix_m0.tron_scan_tracks WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a)

	source.historyErr = errors.New("transient fixture history failure")
	retry, err := run(arm(replayed), tron.Page{})
	source.historyErr = nil
	if err != nil || retry.writes != 0 {
		t.Fatal("transient replay failure changed receipt jobs")
	}
	saved(1, 200, 1, replayed)
	assert("transient error preserves the unresolved cycle with ordinary retry", `SELECT attempts=1 AND last_error='fingerprint_cycle'
		AND next_due>=last_served+interval '2 seconds' FROM huetix_m0.tron_scan_tracks
		WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a)
	exec("simulate retry after transient failure", `UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity'
		WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a)
	// A Source may emit repeated candidates; default wire parsing already
	// deduplicates them. Both arms must retain one composite-key job and not
	// reset a pending retry, even if the same ID occurred on an earlier page.
	final, err := run(arm(replayed), tron.Page{TxIDs: []string{id(1), id(1), id(203), id(203)}})
	if err != nil || final.writes != wantWrites(4) || source.history != 6 {
		t.Fatalf("duplicate/final page persistence: jobs=%d history=%d", final.writes, source.history)
	}
	assert("completion clears nullable bounds and does not advance forward state", `SELECT page_lo IS NULL AND page_hi IS NULL
		AND cycle_hi IS NULL AND cursor_ms=origin_ms AND fingerprint='' AND page_no=0 AND last_completed IS NOT NULL
		AND attempts=0 AND last_error='' AND (SELECT count(*) FROM huetix_m0.tron_scan_tokens)=0
		AND (SELECT frontier_ms FROM huetix_m0.tron_scan_watch WHERE (method,recipient_hex)=($1,$2))=$3
		FROM huetix_m0.tron_scan_tracks WHERE (method,recipient_hex,lane)=($1,$2,'audit')`, method, a, lo)
	assert("one new key, no rollback/cycle leakage, original retry and B unchanged", `SELECT
		(SELECT count(*) FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex)=($1,$2))=201
		AND NOT EXISTS(SELECT FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex)=($1,$2) AND tx_id IN ($6,$7))
		AND EXISTS(SELECT FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex,tx_id)=($1,$2,$5)
			AND state='pending' AND next_due='2099-01-01T00:00:00Z' AND attempts=3 AND last_error='receipt_pending')
		AND EXISTS(SELECT FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex,tx_id)=($1,$8,$5)
			AND state='pending' AND windows=int8multirange(int8range($3::bigint-60,$3::bigint-50,'[)')))
		AND EXISTS(SELECT FROM huetix_m0.tron_receipt_jobs WHERE (method,recipient_hex,tx_id)=($1,$2,$9)
			AND state='pending' AND check_time_ms IS NULL AND windows=int8multirange(int8range($3,$4,'[)')))
		AND NOT EXISTS(SELECT FROM huetix_m0.tron_inbox)`, method, a, lo, hi, id(1), id(201), id(202), b, id(203))
	t.Logf("PASS: TRON page persistence arm=%s history_calls=%d receipt_invocations=%d fenced_invocations=%d; exact rollback and resume",
		mode, source.history, dense.writes, dense.commands)
}
