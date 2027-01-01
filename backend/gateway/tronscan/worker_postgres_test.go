package tronscan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

type scanFixture struct {
	heads   int
	h       tron.Header
	tx, a   string
	history func(int64, int64, string) (tron.Page, error)
	resolve func() (tron.Resolution, error)
}

func (s *scanFixture) Head(context.Context) (tron.Header, error) { s.heads++; return s.h, nil }
func (s *scanFixture) HistoryPage(_ context.Context, m, a string, lo, hi int64, fp string) (tron.Page, error) {
	if m != "usdt.trc20" || a != s.a {
		return tron.Page{}, errors.New("unexpected fixture query")
	}
	return s.history(lo, hi, fp)
}
func (s *scanFixture) Resolve(_ context.Context, m, a, tx string, h tron.Header) (tron.Resolution, error) {
	if tx != s.tx || m != "usdt.trc20" || a != s.a || h != s.h {
		return tron.Resolution{}, tron.ErrPending
	}
	return s.resolve()
}
func hash(n int) string { return fmt.Sprintf("%064x", n) }

// Runs only against a dedicated marked Unix-socket test DB; no arbitrary DSN,
// TCP or DROP schema. Fail if the fixture is not new.
func TestDurableTRONScanPG(t *testing.T) {
	sock := os.Getenv("HUETIX_TRONSCAN_FIXTURE_SOCKET")
	if sock == "" {
		t.Skip("requires marked disposable Unix PG18")
	}
	connect := func(role string) *sql.DB {
		t.Helper()
		if !filepath.IsAbs(sock) || filepath.Base(sock) != "sock" {
			t.Fatal("bad socket dir")
		}
		cfg, e := pgx.ParseConfig("")
		if e != nil {
			t.Fatal(e)
		}
		cfg.Host = sock
		cfg.Port = 5432
		cfg.Database = "tron_scan_fixture"
		cfg.User = role
		cfg.Password = ""
		cfg.Fallbacks = nil
		cfg.TLSConfig = nil
		db := stdlib.OpenDB(*cfg)
		t.Cleanup(func() { db.Close() })
		return db
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin := connect("postgres")
	var fresh bool
	e := admin.QueryRowContext(ctx, `SELECT current_database()='tron_scan_fixture' AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006'
 AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:tronscan-disposable' AND to_regnamespace('huetix_m0') IS NULL`).Scan(&fresh)
	if e != nil || !fresh {
		t.Fatal("not marked empty PG18.6", e)
	}
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	assert := func(q string, args ...any) {
		t.Helper()
		var ok bool
		if e := admin.QueryRowContext(ctx, q, args...).Scan(&ok); e != nil || !ok {
			t.Fatalf("invariant failed: %s: %v", q, e)
		}
	}
	exec(admin, "CREATE SCHEMA huetix_m0; CREATE ROLE scan_runtime LOGIN; GRANT USAGE ON SCHEMA huetix_m0 TO scan_runtime")
	exec(admin, SchemaSQL)
	exec(admin, strings.ReplaceAll(GrantsSQL, "{{runtime}}", "scan_runtime"))
	db := connect("scan_runtime")
	now := time.Now().UTC().UnixMilli()
	start := now - 125000
	a := "41" + strings.Repeat("1", 40)
	id := hash(1)
	m := "usdt.trc20"
	reg := func() {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		if e = RegisterWatch(ctx, tx, m, a, tron.Header{Number: 100, ID: hash(100), TimeMS: start}); e != nil {
			t.Fatal(e)
		}
		if e = RegisterOrderWindow(ctx, tx, m, a, "order-a", start, start+1200000); e != nil {
			t.Fatal(e)
		}
		if e = tx.Commit(); e != nil {
			t.Fatal(e)
		}
	}
	reg()
	// Isolate the forward lane first; unpause the other durable lanes below.
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()+interval '1 hour' WHERE lane<>'forward'")
	s := &scanFixture{h: tron.Header{Number: 150, ID: hash(150), TimeMS: now}, tx: id, a: a}
	events := []tron.Event{}
	for _, i := range []int{2, 7} {
		events = append(events, tron.Event{Network: "tron-mainnet", Method: m, TxID: id, Index: i, Kind: "trc20_log", BlockID: hash(110), BlockNumber: 110, TimeMS: start + 10000, From: "41" + strings.Repeat("2", 40), To: a, AmountRaw: "100000"})
	}
	s.resolve = func() (tron.Resolution, error) { return tron.Resolution{}, tron.ErrPending }
	s.history = func(lo, hi int64, fp string) (tron.Page, error) {
		if lo != start || hi != now-30000 {
			t.Fatal("query drift")
		}
		switch fp {
		case "":
			return tron.Page{TxIDs: []string{id}, Next: "fp-1"}, nil
		case "fp-1":
			return tron.Page{TxIDs: []string{id}, Next: "fp-2"}, nil
		case "fp-2":
			return tron.Page{TxIDs: []string{id}, Next: "fp-1"}, nil
		}
		t.Fatal("bad cursor")
		return tron.Page{}, nil
	}
	step := func(w *Worker) {
		t.Helper()
		if _, e := w.Step(ctx); e != nil {
			t.Fatal(e)
		}
	}
	w := NewWorker(db, s)
	step(w)
	step(NewWorker(db, s))
	step(w)
	assert("SELECT frontier_ms=$1 FROM huetix_m0.tron_scan_watch", start)
	assert("SELECT last_error='fingerprint_cycle' AND page_lo=$1 AND page_hi=$2 AND fingerprint='' AND page_no=0 FROM huetix_m0.tron_scan_tracks WHERE lane='forward'", start, now-30000)
	assert("SELECT count(*)=1 AND bool_and(state='pending' AND last_error='receipt_pending') FROM huetix_m0.tron_receipt_jobs")
	// Explicit expiry after a restart also rewinds only the current window.
	due := func() { exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity' WHERE lane='forward'") }
	due()
	step(w)
	s.history = func(_, _ int64, fp string) (tron.Page, error) {
		if fp != "fp-1" {
			t.Fatal("lost cursor")
		}
		return tron.Page{}, tron.ErrFingerprintExpired
	}
	step(NewWorker(db, s))
	assert("SELECT page_lo=$1 AND page_hi=$2 AND fingerprint='' AND last_error='expired_fingerprint' FROM huetix_m0.tron_scan_tracks WHERE lane='forward'", start, now-30000)
	// More than 200 simultaneous discoveries. End-of-pages frontiers and
	// pending jobs are committed together; the unavailable receipts survive.
	s.history = func(lo, hi int64, fp string) (tron.Page, error) {
		p := tron.Page{}
		from, to := 1, 200
		if fp == "good" {
			from, to = 201, 205
		} else if fp == "" {
			p.Next = "good"
		} else {
			t.Fatal("unknown fp")
		}
		for n := from; n <= to; n++ {
			p.TxIDs = append(p.TxIDs, hash(n))
		}
		return p, nil
	}
	due()
	step(w)
	step(NewWorker(db, s))
	assert("SELECT count(*)=205 FROM huetix_m0.tron_receipt_jobs")
	assert("SELECT frontier_ms=$1 FROM huetix_m0.tron_scan_watch", now-30000)
	assert("SELECT count(*)=0 FROM huetix_m0.tron_inbox")
	// The index included a candidate from nearby time, but its receipt controls
	// membership. Re-observation with another exact interval can admit it later.
	exec(admin, "UPDATE huetix_m0.tron_receipt_jobs SET next_due=clock_timestamp()+interval '1 hour'")
	exec(admin, "UPDATE huetix_m0.tron_receipt_jobs SET next_due='-infinity' WHERE tx_id=$1", id)
	s.resolve = func() (tron.Resolution, error) { return tron.Resolution{Events: events}, nil }
	for i := range events {
		events[i].TimeMS = now - 30000
	} // U excluded
	step(w)
	assert("SELECT state='outside' FROM huetix_m0.tron_receipt_jobs WHERE tx_id=$1", id)
	assert("SELECT count(*)=0 FROM huetix_m0.tron_inbox")
	s.h = tron.Header{Number: 151, ID: hash(151), TimeMS: now + 1000}
	due()
	s.history = func(lo, hi int64, fp string) (tron.Page, error) {
		if lo != now-30000 || hi != now-29000 || fp != "" {
			t.Fatal("wrong adjacent interval")
		}
		return tron.Page{TxIDs: []string{id}}, nil
	}
	w = NewWorker(db, s)
	step(w)
	assert("SELECT state='verified' FROM huetix_m0.tron_receipt_jobs WHERE tx_id=$1", id)
	assert("SELECT count(*)=2 AND min(event_index)=2 AND max(event_index)=7 AND bool_and(amount_raw=100000) FROM huetix_m0.tron_inbox")
	// Duplicate registration after payment or expiry cannot reset watch or jobs.
	reg()
	assert("SELECT frontier_ms=$1 AND start_ms=$2 FROM huetix_m0.tron_scan_watch", now-29000, start)
	// Rescan both logs; same immutable evidence yields no extra inbox row;
	// then a conflicting provider record holds only this watch, not prior money.
	exec(admin, "UPDATE huetix_m0.tron_receipt_jobs SET state='pending',next_due='-infinity' WHERE tx_id=$1", id)
	step(w)
	assert("SELECT count(*)=2 FROM huetix_m0.tron_inbox")
	exec(admin, "UPDATE huetix_m0.tron_receipt_jobs SET state='pending',next_due='-infinity' WHERE tx_id=$1", id)
	events[1].AmountRaw = "100001"
	step(w)
	assert("SELECT held AND last_error='immutable_receipt_conflict' FROM huetix_m0.tron_scan_watch")
	assert("SELECT count(*)=2 AND bool_and(amount_raw=100000) FROM huetix_m0.tron_inbox")
	if yes, e := Ready(ctx, db, m, a, time.Now()); e != nil || yes {
		t.Fatal("held watch ready", yes, e)
	}

	// Readiness must include never-served old obligations, not just visited rows.
	b := "41" + strings.Repeat("3", 40)
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = RegisterWatch(ctx, tx, m, b, tron.Header{Number: 100, ID: hash(100), TimeMS: start}); e != nil {
		t.Fatal(e)
	}
	if e = RegisterOrderWindow(ctx, tx, m, b, "unvisited-order-b", start, start+1200000); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	exec(admin, "UPDATE huetix_m0.tron_scan_watch SET head_height=151,head_ms=$1,head_id=$2,frontier_ms=$3,checked_at=clock_timestamp() WHERE recipient_hex=$4", s.h.TimeMS, s.h.ID, now-29000, b)
	if ok, e := Ready(ctx, db, m, b, time.Now()); e != nil || !ok {
		t.Fatal("healthy B", ok, e)
	}
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()-interval '25 hours' WHERE recipient_hex=$1 AND lane='invoice'", b)
	if ok, e := Ready(ctx, db, m, b, time.Now()); e != nil || ok {
		t.Fatal("overdue never-served invoice ignored", ok, e)
	}
	// Cooldown is shared even across restart, and idle polling makes no calls.
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()+interval '1 hour' WHERE recipient_hex=$1", b)
	before := s.heads
	step(NewWorker(db, s))
	if s.heads != before {
		t.Fatal("idle provider was polled")
	}
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity' WHERE recipient_hex=$1 AND lane='forward'", b)
	s.a = b
	s.history = func(int64, int64, string) (tron.Page, error) {
		return tron.Page{}, &tron.HTTPError{Status: 429, RetryAfter: 90 * time.Second}
	}
	if _, e := NewWorker(db, s).Step(ctx); e == nil {
		t.Fatal("429 not reported")
	}
	assert("SELECT last_error='provider_backoff' AND retry_at>=clock_timestamp()+interval '85 seconds' FROM huetix_m0.tron_scan_health")
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE recipient_hex=$1", b)
	before = s.heads
	step(NewWorker(db, s))
	if before != s.heads {
		t.Fatal("retry-after ignored across restart")
	}
	// Different recipient under same absolute financial key: hold both streams
	// without overwriting the evidence or changing the original payment records.
	exec(admin, "UPDATE huetix_m0.tron_scan_watch SET held=false,last_error='' WHERE recipient_hex=$1", a)
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()+interval '1 hour'")
	exec(admin, "UPDATE huetix_m0.tron_receipt_jobs SET next_due=clock_timestamp()+interval '1 hour'")
	exec(admin, "UPDATE huetix_m0.tron_scan_health SET retry_at='-infinity'")
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE recipient_hex=$1 AND lane='forward'", b)
	s.history = func(int64, int64, string) (tron.Page, error) { return tron.Page{TxIDs: []string{id}}, nil }
	for i := range events {
		events[i].To = b
		events[i].AmountRaw = "100000"
	}
	step(NewWorker(db, s))
	assert("SELECT count(*)=2 AND bool_and(held) FROM huetix_m0.tron_scan_watch")
	assert("SELECT count(*)=2 FROM huetix_m0.tron_scan_incidents WHERE tx_id=$1 AND reason='immutable_receipt_conflict'", id)
	assert("SELECT count(*)=2 AND bool_and(recipient_hex=$1 AND amount_raw=100000) FROM huetix_m0.tron_inbox", a)

	// Simulated index behind a moving solidified head, not a claim about a
	// live provider's catch-up capacity. This old order starts already Expired.
	cAddr := "41" + strings.Repeat("4", 40)
	oldStart := now - 26*3600000
	orderLo := oldStart + 60000
	orderHi := orderLo + 1200000
	tx, e = db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = RegisterWatch(ctx, tx, m, cAddr, tron.Header{Number: 10, ID: hash(10), TimeMS: oldStart}); e != nil {
		t.Fatal(e)
	}
	if e = RegisterOrderWindow(ctx, tx, m, cAddr, "expired-original", orderLo, orderHi); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	s.a = cAddr
	s.tx = hash(500)
	s.h.Number = 2000
	s.h.ID = hash(2000)
	oldEvent := tron.Event{Network: "tron-mainnet", Method: m, TxID: s.tx, Index: 9, Kind: "trc20_log", BlockID: hash(40), BlockNumber: 40, TimeMS: orderLo + 1000, From: "41" + strings.Repeat("8", 40), To: cAddr, AmountRaw: "100000"}
	visible := false
	seenOriginal := 0
	s.resolve = func() (tron.Resolution, error) { return tron.Resolution{Events: []tron.Event{oldEvent}}, nil }
	s.history = func(lo, hi int64, fp string) (tron.Page, error) {
		if lo < oldStart || hi <= lo || hi-lo > 3600000 || fp != "" {
			t.Fatal("unbounded recovery window", lo, hi, fp)
		}
		if lo == orderLo && hi == orderHi {
			seenOriginal++
			if visible {
				return tron.Page{TxIDs: []string{s.tx}}, nil
			}
		}
		return tron.Page{}, nil
	}
	// Run until the ordinary hour windows and independent daily sweep both
	// catch the target while the head keeps advancing. Restart every step.
	for n := 0; n < 75; n++ {
		s.h.Number++
		s.h.ID = hash(int(s.h.Number))
		s.h.TimeMS += 3000
		step(NewWorker(db, s))
	}
	if seenOriginal == 0 {
		t.Fatal("old invoice was starved")
	}
	assert("SELECT start_ms=$1 AND frontier_ms>$2 FROM huetix_m0.tron_scan_watch WHERE recipient_hex=$3", oldStart, now-60000, cAddr)
	assert("SELECT last_completed IS NOT NULL AND next_due>clock_timestamp()+interval '23 hours' AND cursor_ms=origin_ms FROM huetix_m0.tron_scan_tracks WHERE recipient_hex=$1 AND lane='audit'", cAddr)
	assert("SELECT last_completed IS NOT NULL AND next_due>clock_timestamp()+interval '23 hours' FROM huetix_m0.tron_scan_tracks WHERE recipient_hex=$1 AND lane='invoice'", cAddr)
	assert("SELECT NOT EXISTS(SELECT FROM huetix_m0.tron_inbox WHERE recipient_hex=$1)", cAddr)
	// Late index appearance after empty initial pass and fully caught-up forward
	// frontier. Make the stored obligation due: query bounds must be the exact
	// original interval, not now-3h. The old finalized receipt remains admissible.
	visible = true
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE recipient_hex=$1 AND lane='invoice'", cAddr)
	for n := 0; n < 4; n++ {
		step(NewWorker(db, s))
	}
	assert("SELECT count(*)=1 AND bool_and(block_time_ms=$2 AND event_index=9) FROM huetix_m0.tron_inbox WHERE recipient_hex=$1", cAddr, oldEvent.TimeMS)

	// A wholly independent extra transfer, with no matching invoice window,
	// becomes visible on the next scheduled deep sweep (not on the frontier or
	// recent overlap). Partial sweep steps must not report a completed audit.
	var last time.Time
	if e := admin.QueryRowContext(ctx, "SELECT last_completed FROM huetix_m0.tron_scan_tracks WHERE recipient_hex=$1 AND lane='audit'", cAddr).Scan(&last); e != nil {
		t.Fatal(e)
	}
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()+interval '1 hour' WHERE recipient_hex=$1", cAddr)
	exec(admin, "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE recipient_hex=$1 AND lane='audit'", cAddr)
	s.tx = hash(501)
	extra := oldEvent
	extra.TxID = s.tx
	extra.BlockID = hash(60)
	extra.BlockNumber = 60
	extra.TimeMS = oldStart + 2*3600000 + 1000
	s.resolve = func() (tron.Resolution, error) { return tron.Resolution{Events: []tron.Event{extra}}, nil }
	s.history = func(lo, hi int64, fp string) (tron.Page, error) {
		if lo <= extra.TimeMS && extra.TimeMS < hi {
			return tron.Page{TxIDs: []string{s.tx}}, nil
		}
		return tron.Page{}, nil
	}
	for range 3 {
		step(NewWorker(db, s))
	}
	assert("SELECT last_completed=$2 AND cursor_ms=$3 AND cycle_hi IS NOT NULL FROM huetix_m0.tron_scan_tracks WHERE recipient_hex=$1 AND lane='audit'", cAddr, last, oldStart+3*3600000)
	assert("SELECT count(*)=1 AND bool_and(block_time_ms=$3) FROM huetix_m0.tron_inbox WHERE recipient_hex=$1 AND tx_id=$2", cAddr, s.tx, extra.TimeMS)
}
