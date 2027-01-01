package tronscan

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

func TestTRONProviderStateUsesActiveWorkerPG(t *testing.T) {
	ctx := t.Context()
	db := openTRONBackoffFixture(t, ctx)
	now := time.Now()
	makeHead := func(n int64, age time.Duration) tron.Header {
		return tron.Header{Number: n, TimeMS: now.Add(-age).UnixMilli(), ID: fmt.Sprintf("%016x%s", n, strings.Repeat("a", 48))}
	}
	head := makeHead(100, 50*time.Second)
	reads, pages := 0, 0
	var headErr error
	worker, err := NewWorkerWithForwardPoll(db, tronHeadBackoffSource{
		head: func(context.Context) (tron.Header, error) {
			reads++
			return head, headErr
		},
		page: func(m, a string, lo, hi int64, f string) (tron.Page, error) {
			pages++
			return tron.Page{}, nil
		},
	}, 30)
	if err != nil {
		t.Fatal(err)
	}
	provider := func(w *Worker, refresh bool, want string, wantReads int) {
		t.Helper()
		got, err := w.ProviderState(ctx, refresh)
		if err != nil || got != want || reads != wantReads {
			t.Fatalf("provider state = %q, %v, %d reads; want %q and %d reads", got, err, reads, want, wantReads)
		}
	}
	provider(worker, false, "pending", 0)
	provider(worker, true, "ready", 1)
	provider(worker, true, "ready", 1)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	recipient := "41" + strings.Repeat("1", 40)
	if err := RegisterWatch(ctx, tx, tron.USDT, recipient, makeHead(99, 60*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE lane<>'forward'")
	fresh := NewWorker(db, worker.Source)
	provider(fresh, true, "pending", 1) // Other generation's durable head is insufficient.
	step := func(w *Worker, want bool) {
		t.Helper()
		ok, err := w.Step(ctx)
		if err != nil || ok != want {
			t.Fatalf("Step = %v, %v; want %v", ok, err, want)
		}
	}
	step(fresh, false)
	if at := fresh.headObserved.Load(); at == nil || !fresh.cacheUntil.Equal(at.Add(10*time.Second)) {
		t.Fatal("no-claim pass did not defer repeated boundary queries")
	}
	provider(fresh, true, "ready", 2)
	for range 4 {
		step(fresh, false)
	}
	if reads != 2 || pages != 0 || fresh.ObservedForward(tron.USDT, recipient) {
		t.Fatal("repeated idle reads, history beyond cutoff, or false issuance readiness")
	}

	// Move beyond the bounded cache, then advance the solidified head.
	fresh.cacheUntil = time.Time{}
	head = makeHead(101, 25*time.Second)
	step(fresh, true)
	if reads != 3 || pages != 1 || !fresh.ObservedForward(tron.USDT, recipient) {
		t.Fatal("due history did not catch up")
	}
	if at := fresh.headObserved.Load(); at == nil || !fresh.cacheUntil.Equal(at.Add(3*time.Second)) {
		t.Fatal("a successful work pass was unexpectedly classified as idle")
	}
	provider(fresh, true, "ready", 3)

	exec("UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity' WHERE lane='forward'")
	fresh.cacheUntil = time.Time{}
	headErr = &tron.HTTPError{Status: http.StatusTooManyRequests, RetryAfter: 20 * time.Second}
	if ok, err := fresh.Step(ctx); ok || err == nil {
		t.Fatalf("Step under quota refusal = %v, %v", ok, err)
	}
	provider(fresh, true, "unavailable", 4)
	provider(worker, true, "unavailable", 4)
	if fresh.ObservedForward(tron.USDT, recipient) {
		t.Fatal("provider backoff retained issuance authority")
	}
	exec("UPDATE huetix_m0.tron_scan_health SET retry_at='-infinity' WHERE singleton")
	provider(fresh, true, "unavailable", 4) // Only normal scan recovery clears evidence of failure.
	headErr = nil
	head = makeHead(102, 20*time.Second)
	step(fresh, true)
	provider(fresh, true, "ready", 5)
	stale := now.Add(-2 * time.Minute)
	fresh.headObserved.Store(&stale)
	fresh.cacheUntil = time.Time{}
	provider(fresh, true, "unavailable", 5)

	exec("UPDATE huetix_m0.tron_scan_watch SET held=true WHERE method='usdt.trc20'")
	provider(fresh, false, "unavailable", 5)
	provider(fresh, true, "ready", 6)
	if ready, err := fresh.ObservedReady(ctx, db, tron.USDT, recipient, time.Now()); err != nil || ready {
		t.Fatalf("provider health qualified a held watch: readiness = %v, %v", ready, err)
	}
}
