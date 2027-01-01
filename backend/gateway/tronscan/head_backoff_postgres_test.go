package tronscan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

type tronHeadBackoffSource struct {
	head func(context.Context) (tron.Header, error)
	page func(string, string, int64, int64, string) (tron.Page, error)
}

func (s tronHeadBackoffSource) Head(ctx context.Context) (tron.Header, error) { return s.head(ctx) }
func (s tronHeadBackoffSource) HistoryPage(_ context.Context, m, a string, lo, hi int64, fp string) (tron.Page, error) {
	if s.page == nil {
		return tron.Page{}, errors.New("unexpected history read")
	}
	return s.page(m, a, lo, hi, fp)
}
func (tronHeadBackoffSource) Resolve(context.Context, string, string, string, tron.Header) (tron.Resolution, error) {
	return tron.Resolution{}, errors.New("unexpected receipt read")
}

// Each case owns a fresh marked PostgreSQL 18.6 or 18.7 Unix peer.
func openTRONBackoffFixture(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	socket := os.Getenv("HUETIX_TRONSCAN_HEAD_BACKOFF_SOCKET")
	if socket == "" {
		t.Skip("requires dedicated marked PostgreSQL 18.6 or 18.7 Unix peer")
	}
	resolved, resolveErr := filepath.EvalSymlinks(socket)
	fi, statErr := os.Lstat(filepath.Join(socket, ".s.PGSQL.5432"))
	if os.Geteuid() == 0 || resolveErr != nil || resolved != socket || filepath.Clean(socket) != socket ||
		!regexp.MustCompile(`^/[A-Za-z0-9._/-]+/[.]huetix-tron-head-backoff[.][A-Za-z0-9]{8,20}/sock$`).MatchString(socket) ||
		statErr != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatal("refusing non-fixture Unix peer")
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PG") {
			t.Fatal("ambient PostgreSQL configuration is not allowed")
		}
	}
	const name, migrator, runtime = "huetix_tron_head_backoff", "tron_head_migrate", "tron_head_runtime"
	connect := func(role string) *sql.DB {
		t.Helper()
		d, err := sql.Open("pgx", "host="+socket+" port=5432 dbname="+name+
			" user="+role+" sslmode=disable connect_timeout=3 passfile=/dev/null")
		if err != nil {
			t.Fatal("fixture connect")
		}
		t.Cleanup(func() { d.Close() })
		var admitted bool
		err = d.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND session_user=current_user
 AND inet_server_addr() IS NULL AND inet_client_addr() IS NULL AND NOT pg_is_in_recovery()
 AND current_setting('server_version_num') IN ('180006','180007') AND current_setting('listen_addresses')=''
 AND to_regnamespace('huetix_m0') IS NULL AND pg_get_userbyid(d.datdba)=$3
 AND shobj_description(d.oid,'pg_database')='huetix-test:tron-head-backoff:isolated-v1'
 AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
 AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE m.member=r.oid OR m.roleid=r.oid)
 FROM pg_database d JOIN pg_roles r ON r.rolname=current_user WHERE d.datname=current_database()`, name, role, migrator).Scan(&admitted)
		if err != nil || !admitted {
			t.Fatal("wrong fixture marker, owner, version or role")
		}
		return d
	}
	mig, db := connect(migrator), connect(runtime)
	if _, err := mig.ExecContext(ctx, "CREATE SCHEMA huetix_m0; GRANT USAGE ON SCHEMA huetix_m0 TO "+runtime+
		";"+SchemaSQL+strings.ReplaceAll(GrantsSQL, "{{runtime}}", runtime)); err != nil {
		t.Fatal("could not install the existing scanner schema")
	}
	return db
}

// Run alone against a fresh marked scanner-schema PostgreSQL 18.6 or 18.7 Unix peer.
// No network traffic: the stock client ends at the synthetic RoundTripper.
func TestTRONSolidifiedHead429KeepsSharedCooldownPG(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := openTRONBackoffFixture(t, ctx)
	recipient := "41" + strings.Repeat("1", 40)
	head := func(n int64, ms int64) tron.Header {
		return tron.Header{Number: n, TimeMS: ms, ID: fmt.Sprintf("%016x%s", n, strings.Repeat("a", 48))}
	}
	start := time.Now().Add(-90 * time.Second).UnixMilli()
	first, next := head(120, start+60000), head(121, start+61000)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("fixture begin")
	}
	defer tx.Rollback()
	if RegisterWatch(ctx, tx, tron.USDT, recipient, head(100, start)) != nil || tx.Commit() != nil {
		t.Fatal("fixture watch registration")
	}
	if _, err := db.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE lane<>'forward'`); err != nil {
		t.Fatal("fixture schedule isolation")
	}
	ready := func(want bool) {
		t.Helper()
		got, e := Ready(ctx, db, tron.USDT, recipient, time.Now().UTC())
		if e != nil || got != want {
			t.Fatalf("wrong durable readiness: want %t", want)
		}
	}
	step := func(w *Worker) {
		t.Helper()
		did, e := w.Step(ctx)
		if !did || e != nil {
			t.Fatal("fixture forward step did not commit")
		}
	}
	success := func(h tron.Header) func(context.Context) (tron.Header, error) {
		return func(context.Context) (tron.Header, error) { return h, nil }
	}
	step(NewWorker(db, tronHeadBackoffSource{head: success(first),
		page: func(string, string, int64, int64, string) (tron.Page, error) { return tron.Page{}, nil }}))
	ready(true)
	// Only make the real forward track due; warming and page progress are not seeded.
	if _, err := db.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE lane='forward'`); err != nil {
		t.Fatal("fixture forward schedule")
	}
	const fingerprint = "head-recovery-prefix"
	lo, hi := first.TimeMS-30000, next.TimeMS-30000
	page := func(want string, result tron.Page) func(string, string, int64, int64, string) (tron.Page, error) {
		return func(m, a string, gotLo, gotHi int64, fp string) (tron.Page, error) {
			if m != tron.USDT || a != recipient || gotLo != lo || gotHi != hi || fp != want {
				return tron.Page{}, errors.New("the forward window or fingerprint changed")
			}
			return result, nil
		}
	}
	step(NewWorker(db, tronHeadBackoffSource{head: success(next), page: page("", tron.Page{Next: fingerprint})}))
	saved := func() string {
		t.Helper()
		var row string
		if e := db.QueryRowContext(ctx, `
SELECT ROW(h.head_height,h.head_ms,h.head_id,h.checked_at,t.origin_ms,t.cursor_ms,
 t.page_lo,t.page_hi,t.page_no,t.fingerprint,t.attempts)::text
FROM huetix_m0.tron_scan_health h CROSS JOIN huetix_m0.tron_scan_tracks t
WHERE h.singleton AND t.method=$1 AND t.recipient_hex=$2 AND t.lane='forward'`, tron.USDT, recipient).Scan(&row); e != nil {
			t.Fatal("fixture read of saved head and range")
		}
		return row
	}
	progress := saved()
	ready(true)

	// An untyped failure and a typed provider delay may already be in flight
	// when a separate worker records the initial head quota pause.
	lateErr := errors.New("synthetic late head response error")
	entered, release := make(chan struct{}), make(chan struct{})
	lateResult := make(chan bool, 1)
	late := NewWorker(db, tronHeadBackoffSource{head: func(ctx context.Context) (tron.Header, error) {
		close(entered)
		select {
		case <-release:
			return tron.Header{}, lateErr
		case <-ctx.Done():
			return tron.Header{}, ctx.Err()
		}
	}})
	go func() {
		did, err := late.Step(ctx)
		lateResult <- !did && errors.Is(err, lateErr)
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("late head was not in flight")
	}
	clock := func() time.Time {
		t.Helper()
		var now time.Time
		if e := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			t.Fatal("fixture clock")
		}
		return now
	}
	const quotaDelay, serviceDelay = 6 * time.Second, 9 * time.Second
	serviceEntered, serviceRelease := make(chan struct{}), make(chan struct{})
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	var genesis, heads atomic.Int32
	http.DefaultTransport = quotaWire(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Scheme != "https" || r.URL.Host != "api.trongrid.io" ||
			r.URL.Path != "/walletsolidity/getblock" || r.URL.RawQuery != "" || r.Header.Get("TRON-PRO-API-KEY") != "" {
			return nil, errors.New("unexpected test request; no forwarding")
		}
		defer r.Body.Close()
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			return nil, errors.New("unexpected test request body")
		}
		switch body["id_or_num"] {
		case "0":
			genesis.Add(1)
			const block = `{"blockID":"00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc","block_header":{"raw_data":{"number":0,"timestamp":1}}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(block)), Request: r}, nil
		case nil:
			switch heads.Add(1) {
			case 1:
				close(serviceEntered)
				select {
				case <-serviceRelease:
					return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"9"}},
						Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			case 2:
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"6"}},
					Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
			default:
				return nil, errors.New("unexpected provider attempt")
			}
		default:
			return nil, errors.New("unexpected test block selector")
		}
	})
	client := func() *tron.Client {
		t.Helper()
		c, err := tron.NewClient("")
		if err != nil {
			t.Fatal("fixture client")
		}
		return c
	}
	service := NewWorker(db, client())
	serviceResult := make(chan bool, 1)
	go func() {
		did, err := service.Step(ctx)
		var denied *tron.HTTPError
		serviceResult <- !did && errors.As(err, &denied) &&
			denied.Status == http.StatusServiceUnavailable && denied.RetryDelay() == serviceDelay
	}()
	select {
	case <-serviceEntered:
	case <-ctx.Done():
		t.Fatal("service reply was not in flight before the 429")
	}
	throttled := NewWorker(db, client())
	before := clock()
	did, err := throttled.Step(ctx)
	after := clock()
	var denied *tron.HTTPError
	if did || !errors.As(err, &denied) || denied.Status != http.StatusTooManyRequests ||
		denied.RetryDelay() != quotaDelay || genesis.Load() != 2 || heads.Load() != 2 {
		t.Fatal("typed head refusal lost")
	}
	cooldown := func() time.Time {
		t.Helper()
		var retry time.Time
		var ok bool
		e := db.QueryRowContext(ctx, `SELECT retry_at,last_error='provider_backoff' AND NOT held
 FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&retry, &ok)
		if e != nil || !ok {
			t.Fatal("head quota was not retained as shared provider backoff")
		}
		return retry
	}
	initialRetry := cooldown()
	if initialRetry.Before(before.Add(quotaDelay)) || initialRetry.After(after.Add(quotaDelay)) {
		t.Fatal("durable head 429 did not honor exact Retry-After")
	}
	ready(false)
	before = clock()
	close(serviceRelease)
	select {
	case ok := <-serviceResult:
		if !ok {
			t.Fatal("late typed head 503 did not finish")
		}
	case <-ctx.Done():
		t.Fatal("late typed head 503 timed out")
	}
	after = clock()
	retry := cooldown()
	if !retry.After(initialRetry) || retry.Before(before.Add(serviceDelay)) || retry.After(after.Add(serviceDelay)) {
		t.Fatal("late typed head 503 did not extend the shared retry floor")
	}
	close(release)
	select {
	case ok := <-lateResult:
		if !ok {
			t.Fatal("late generic failure did not finish")
		}
	case <-ctx.Done():
		t.Fatal("late generic failure timed out")
	}
	if !cooldown().Equal(retry) || saved() != progress {
		t.Fatal("late head changed cooldown, accepted head or saved cursor")
	}
	ready(false)
	calls := 0
	recovery := NewWorker(db, tronHeadBackoffSource{head: func(context.Context) (tron.Header, error) {
		calls++
		return next, nil
	}, page: page(fingerprint, tron.Page{})})
	blocked := func() {
		t.Helper()
		ready(false)
		if did, err := recovery.Step(ctx); did || err != nil || calls != 0 {
			t.Fatal("a new worker polled before the shared deadline")
		}
	}
	waitUntil := func(deadline time.Time) {
		t.Helper()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for clock().Before(deadline) {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatal("provider cooldown did not expire")
			}
		}
	}
	blocked()
	waitUntil(initialRetry)
	blocked() // past the 429 floor, the later 503 still fences every worker
	waitUntil(retry)
	ready(false) // elapsed time alone cannot make this source ready
	step(recovery)
	var continued bool
	err = db.QueryRowContext(ctx, `SELECT h.last_error='' AND NOT h.held
 AND t.cursor_ms=$3 AND t.page_no=0 AND t.fingerprint=''
 FROM huetix_m0.tron_scan_health h CROSS JOIN huetix_m0.tron_scan_tracks t
 WHERE h.singleton AND t.method=$1 AND t.recipient_hex=$2 AND t.lane='forward'`, tron.USDT, recipient, hi).Scan(&continued)
	if err != nil || !continued || calls != 1 {
		t.Fatal("confirmed head did not resume the exact persisted forward window")
	}
}

// Run on its own fresh marked fixture. This is the normal scanner's admission
// sequence split at the persisted-health commit, without provider traffic.
func TestTRONClaimsRecheckSharedGatePG(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	db := openTRONBackoffFixture(t, ctx)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatalf("fixture update: %v", err)
		}
	}
	var now time.Time
	if err := db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("fixture clock: %v", err)
	}
	header := func(n, ms int64) tron.Header {
		return tron.Header{Number: n, TimeMS: ms, ID: fmt.Sprintf("%016x%s", n, strings.Repeat("a", 48))}
	}
	a, b := "41"+strings.Repeat("1", 40), "41"+strings.Repeat("2", 40)
	lo := now.Add(-2 * time.Minute).UnixMilli()
	head := header(120, now.Add(-time.Second).UnixMilli())
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("fixture watch transaction: %v", err)
	}
	defer tx.Rollback()
	for _, watch := range []struct{ method, recipient string }{{tron.USDT, a}, {tron.TRX, b}} {
		if err = RegisterWatch(ctx, tx, watch.method, watch.recipient, header(100, lo)); err != nil {
			t.Fatalf("fixture watch: %v", err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatalf("fixture commit: %v", err)
	}
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity'
 WHERE NOT(method=$1 AND recipient_hex=$2 AND lane='forward')`, tron.USDT, a)
	id := strings.Repeat("c", 64)
	exec(`INSERT INTO huetix_m0.tron_receipt_jobs(method,recipient_hex,tx_id,windows)
 VALUES($1,$2,$3,int8multirange(int8range($4::bigint,$5::bigint,'[]')))`, tron.TRX, b, id, lo, head.TimeMS-30000)
	reads := 0
	w := NewWorkspaceWorker(db, tronHeadBackoffSource{head: func(context.Context) (tron.Header, error) { reads++; return head, nil }})
	if due, err := w.hasWork(ctx); err != nil || !due {
		t.Fatalf("precondition: page and receipt were due: %t, %v", due, err)
	}
	pinned, err := w.boundary(ctx)
	if err != nil || pinned != head {
		t.Fatalf("precondition: fresh head was accepted: %v", err)
	}
	snapshot := func() string {
		t.Helper()
		var got string
		if err := db.QueryRowContext(ctx, `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(w) ORDER BY method,recipient_hex) FROM huetix_m0.tron_scan_watch w),
 (SELECT jsonb_agg(to_jsonb(t) ORDER BY method,recipient_hex,lane,job_key) FROM huetix_m0.tron_scan_tracks t),
 (SELECT jsonb_agg(to_jsonb(j) ORDER BY method,recipient_hex,tx_id) FROM huetix_m0.tron_receipt_jobs j),
 (SELECT count(*) FROM huetix_m0.tron_inbox))::text`).Scan(&got); err != nil {
			t.Fatalf("fixture progress read: %v", err)
		}
		return got
	}
	before := snapshot()
	assertNoClaims := func(label string) {
		t.Helper()
		for _, receipt := range []bool{false, true} {
			if c, err := w.claim(ctx, pinned, receipt); err != nil || c != nil {
				t.Fatalf("%s: receipt=%t claimed=%t error=%v", label, receipt, c != nil, err)
			}
		}
		if snapshot() != before {
			t.Fatalf("%s: refused claims changed saved work", label)
		}
	}
	// A preview's 429 can be recorded after this worker checked work and
	// accepted a head, including a head that is still in this worker's cache.
	if err := rememberPreviewQuotaHold(ctx, db, time.Minute); err != nil {
		t.Fatalf("fixture preview cooldown: %v", err)
	}
	assertNoClaims("late shared cooldown")
	exec(`UPDATE huetix_m0.tron_scan_health SET retry_at=clock_timestamp() WHERE singleton`)
	assertNoClaims("elapsed cooldown without a new head")

	// A response already in flight when a second hold was recorded may
	// arrive at the database only after that hold has elapsed.
	late := NewWorkspaceWorker(db, tronHeadBackoffSource{head: func(context.Context) (tron.Header, error) {
		exec(`UPDATE huetix_m0.tron_scan_health SET last_error='provider_backoff',retry_at=clock_timestamp() WHERE singleton`)
		return head, nil
	}})
	if _, err := late.boundary(ctx); err == nil {
		t.Fatal("pre-cooldown response cleared a later hold")
	}
	var stillBlocked bool
	if err := db.QueryRowContext(ctx, `SELECT last_error='provider_backoff' FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&stillBlocked); err != nil || !stillBlocked {
		t.Fatal("late response changed the durable error", err)
	}
	peer := NewWorkspaceWorker(db, w.Source)
	if got, err := peer.boundary(ctx); err != nil || got != head || reads != 2 {
		t.Fatal("peer could not confirm the same head after cooldown", err)
	}
	assertNoClaims("old cached head after another worker recovered")
	if got, err := w.boundary(ctx); err != nil || got != head || reads != 3 {
		t.Fatal("old worker reused a pre-cooldown observation", err)
	}
	if _, err := w.boundary(ctx); err != nil || reads != 3 {
		t.Fatal("fresh confirmation not shared", err)
	}
	exec(`UPDATE huetix_m0.tron_scan_health SET held=true,retry_at='-infinity' WHERE singleton`)
	assertNoClaims("shared hold without retry deadline")
	exec(`UPDATE huetix_m0.tron_scan_health SET held=false,last_error='',retry_at='-infinity' WHERE singleton`)
	page, err := w.claim(ctx, pinned, false)
	if err != nil || page == nil || page.m != tron.USDT || page.a != a || page.lane != "forward" ||
		page.cursor != lo || page.lo != lo || page.hi != head.TimeMS-30000 || page.gen != 1 {
		t.Fatalf("saved forward work was not resumed once: %v", err)
	}
	job, err := w.claim(ctx, pinned, true)
	if err != nil || job == nil || job.m != tron.TRX || job.a != b || job.tx != id || job.gen != 1 {
		t.Fatalf("saved receipt was not resumed once: %v", err)
	}
}
