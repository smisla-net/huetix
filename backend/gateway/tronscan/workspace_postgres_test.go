package tronscan

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

func TestWorkspaceTRONCadencePG(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openTRONBackoffFixture(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, args ...any) {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("failed invariant %q, %v", query, err)
		}
	}
	addr := "41" + strings.Repeat("1", 40)
	now := time.Now().UTC()
	origin := tron.Header{Number: 100, ID: hash(100), TimeMS: now.Add(-180 * time.Second).UnixMilli()}
	head := tron.Header{Number: 140, ID: hash(140), TimeMS: now.Add(-59 * time.Second).UnixMilli()}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, method := range []string{tron.USDT, tron.TRX} {
		if err := RegisterWatch(ctx, tx, method, addr, origin); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE lane<>'forward'")
	heads, pages := 0, 0
	w := NewWorkspaceWorker(db, tronHeadBackoffSource{
		head: func(context.Context) (tron.Header, error) {
			heads++
			return head, nil
		},
		page: func(m, a string, lo, hi int64, fp string) (tron.Page, error) {
			if a != addr || hi != head.TimeMS-30000 || lo >= hi || fp != "" {
				return tron.Page{}, errors.New("unexpected history range")
			}
			pages++
			return tron.Page{}, nil
		},
	})
	step := func() {
		t.Helper()
		if did, err := w.Step(ctx); err != nil || !did {
			t.Fatalf("missing forward step: %v", err)
		}
	}
	step()
	step()
	if heads != 1 || pages != 2 || !w.ObservedForward(tron.TRX, addr) || !w.ObservedForward(tron.USDT, addr) {
		t.Fatalf("expected two independent pages on one boundary, got %d / %d", pages, heads)
	}
	check(`SELECT count(*)=2 AND bool_and(next_due-last_completed BETWEEN interval '29 seconds' AND interval '49 seconds')
 FROM huetix_m0.tron_scan_tracks WHERE lane='forward'`)
	issue := func(trade string, delta int64) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, `SELECT FROM huetix_m0.tron_scan_watch WHERE method=$1 AND recipient_hex=$2 FOR UPDATE`, tron.TRX, addr); err != nil {
			return err
		}
		created := now.UnixMilli() + delta
		if err = RegisterOrderWindow(ctx, tx, tron.TRX, addr, trade, created, created+1200000); err != nil {
			return err
		}
		return tx.Commit()
	}
	const postpone = "UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()+interval '47 seconds' WHERE lane='forward'"
	exec(postpone)
	if err := issue("a", 0); err != nil {
		t.Fatal(err)
	}
	check(`SELECT bool_and(CASE method WHEN 'tron.trx' THEN next_due-clock_timestamp() BETWEEN interval '29 seconds' AND interval '30 seconds'
 ELSE next_due-clock_timestamp()>interval '40 seconds' END) FROM huetix_m0.tron_scan_tracks WHERE lane='forward'`)
	exec(postpone)
	if issue("a", 0) != nil || issue("a", 1) == nil {
		t.Fatal("replay or identity conflict")
	}
	check("SELECT min(next_due)>clock_timestamp()+interval '40 seconds' FROM huetix_m0.tron_scan_tracks WHERE lane='forward'")
	exec("UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE lane='forward' AND method=$1", tron.TRX)
	w.cacheUntil = time.Time{}
	head = tron.Header{Number: 141, ID: hash(141), TimeMS: head.TimeMS + 3000}
	step()
	check("SELECT next_due-last_completed BETWEEN interval '29 seconds' AND interval '31 seconds' FROM huetix_m0.tron_scan_tracks WHERE lane='forward' AND method=$1", tron.TRX)
	exec(`UPDATE huetix_m0.tron_scan_tracks SET last_error='history_unavailable',attempts=1,next_due='infinity'
 WHERE method=$1 AND lane='forward'`, tron.TRX)
	if err := issue("b", 2); err != nil {
		t.Fatal(err)
	}
	check("SELECT attempts=1 AND last_error='history_unavailable' AND next_due='infinity' FROM huetix_m0.tron_scan_tracks WHERE method=$1 AND lane='forward'", tron.TRX)
	exec(`UPDATE huetix_m0.tron_scan_tracks SET last_error='',attempts=0,page_lo=cursor_ms,page_hi=cursor_ms+10,
 fingerprint='partial',page_no=1 WHERE method=$1 AND lane='forward'`, tron.TRX)
	if err := issue("c", 3); err != nil {
		t.Fatal(err)
	}
	check("SELECT next_due='infinity' AND fingerprint='partial' AND page_no=1 FROM huetix_m0.tron_scan_tracks WHERE method=$1 AND lane='forward'", tron.TRX)
	check("SELECT count(*)=3 AND bool_and(until_ms-origin_ms=1200000 AND cursor_ms=origin_ms) FROM huetix_m0.tron_scan_tracks WHERE lane='invoice'")

	// The wire denial must survive a new worker and prevent any other
	// watch from using the otherwise healthy, cached head.
	exec("UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE method=$1 AND lane='forward'", tron.USDT)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	hits := 0
	http.DefaultTransport = quotaWire(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		hits++
		const body = `{"Error":"Daily CU exceeded (3000000)"}`
		return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	newWorker := func() *Worker {
		t.Helper()
		src, err := tron.NewWorkspaceClient("")
		if err != nil {
			t.Fatal(err)
		}
		return NewWorkspaceWorker(db, src)
	}
	begin := time.Now()
	var he *tron.HTTPError
	if did, err := newWorker().Step(ctx); did || !errors.As(err, &he) || he.Status != 429 {
		t.Fatal("expected quota refusal", err)
	}
	check(`SELECT last_error='provider_backoff' AND retry_at >= $1 AND retry_at <= clock_timestamp()+interval '24 hours 1 second'
 FROM huetix_m0.tron_scan_health WHERE singleton`, begin.UTC().Truncate(24*time.Hour).Add(24*time.Hour-time.Second))
	for _, worker := range []*Worker{w, newWorker()} {
		if did, err := worker.Step(ctx); did || err != nil || hits != 1 || heads != 2 || pages != 3 {
			t.Fatalf("unexpected retry after daily refusal: %v", err)
		}
		if ok, err := worker.ObservedReady(ctx, db, tron.USDT, addr, time.Now()); err != nil || ok {
			t.Fatal("issuance while quota held", err)
		}
	}
}

// Run alone against a marked, empty scanner database.
func TestWorkspaceTRONForwardPriorityPG(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	db := openTRONBackoffFixture(t, ctx)
	now := time.Now()
	addr := "41" + strings.Repeat("2", 40)
	start := tron.Header{Number: 100, ID: hash(100), TimeMS: now.Add(-2 * time.Hour).UnixMilli()}
	head := tron.Header{Number: 2470, ID: hash(2470), TimeMS: now.Add(-60 * time.Second).UnixMilli()}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, method := range []string{tron.TRX, tron.USDT} {
		if err := RegisterWatch(ctx, tx, method, addr, start); err != nil {
			t.Fatal(err)
		}
	}
	if err := RegisterOrderWindow(ctx, tx, tron.TRX, addr, "expired", start.TimeMS+1000, start.TimeMS+1201000); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	workspace := NewWorkspaceWorker(db, nil)
	reset := func(age time.Duration) {
		t.Helper()
		old := now.Add(-age).UnixMilli()
		exec(`UPDATE huetix_m0.tron_scan_watch
 SET last_lane=0, page_served=clock_timestamp()-interval '40 seconds',
 checked_at=clock_timestamp()-interval '39 seconds', lease_until='-infinity',
 head_height=2454, head_id=$1, head_ms=$2, frontier_ms=$3, held=(method=$4)`,
			hash(2454), old, old-30000, tron.USDT)
		exec(`UPDATE huetix_m0.tron_scan_tracks
 SET next_due=clock_timestamp()-interval '2 seconds',page_lo=NULL,page_hi=NULL,
 cursor_ms=CASE WHEN lane='forward' THEN $1 ELSE origin_ms END,
 attempts=0,last_error='',cycle_hi=NULL`, old-30000)
	}
	want := func(w *Worker, method, lane string) {
		t.Helper()
		c, err := w.claim(ctx, head, false)
		if err != nil || c == nil {
			t.Fatalf("missing %s claim: %v", lane, err)
		}
		if c.m != method || c.lane != lane {
			t.Fatalf("got %s %s, want %s %s", c.m, c.lane, method, lane)
		}
	}
	reset(107 * time.Second)
	want(workspace, tron.TRX, "forward")
	reset(107 * time.Second)
	want(NewWorker(db, nil), tron.TRX, "overlap")
	reset(80 * time.Second)
	want(workspace, tron.TRX, "overlap")

	// Pending work from the previous forward pass keeps its turn.
	reset(107 * time.Second)
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()-interval '41 seconds' WHERE lane='invoice'`)
	want(workspace, tron.TRX, "overlap")
	reset(107 * time.Second)
	exec(`UPDATE huetix_m0.tron_scan_watch SET last_lane=1`)
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()-interval '41 seconds' WHERE lane='invoice'`)
	want(workspace, tron.TRX, "invoice")

	// The bonus cannot change watch order, reactivate a failed or unfinished
	// request, pull future work forward or favour an hour of catch-up.
	reset(107 * time.Second)
	exec(`UPDATE huetix_m0.tron_scan_watch SET held=false,page_served='-infinity' WHERE method=$1`, tron.USDT)
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE method=$1 AND lane='forward'`, tron.USDT)
	want(workspace, tron.USDT, "overlap")
	for _, change := range []string{
		"last_error='history_unavailable',attempts=1",
		"page_lo=cursor_ms,page_hi=cursor_ms+1",
		"next_due='infinity'",
		"cursor_ms=origin_ms",
	} {
		reset(107 * time.Second)
		exec("UPDATE huetix_m0.tron_scan_tracks SET " + change + " WHERE lane='forward'")
		want(workspace, tron.TRX, "overlap")
	}
}
