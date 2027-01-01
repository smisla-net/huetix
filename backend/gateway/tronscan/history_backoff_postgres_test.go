package tronscan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// Run alone on the same fresh marked scanner fixture as the head backoff case.
func TestTRONHistoryRetryKeepsPerWatchBudgetPG(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := openTRONBackoffFixture(t, ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal("fixture schedule could not be prepared")
		}
	}
	assert := func(q string, args ...any) {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, q, args...).Scan(&ok); err != nil || !ok {
			t.Fatal("scanner retry invariant failed:", q)
		}
	}
	clock := func() time.Time {
		t.Helper()
		var now time.Time
		if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			t.Fatal("fixture clock unavailable")
		}
		return now
	}
	header := func(n, ms int64) tron.Header {
		return tron.Header{Number: n, TimeMS: ms, ID: fmt.Sprintf("%016x%s", n, strings.Repeat("a", 48))}
	}
	a, b := "41"+strings.Repeat("1", 40), "41"+strings.Repeat("2", 40)
	start := clock().Add(-90 * time.Second).UnixMilli()
	h0, h1, h2 := header(100, start), header(120, start+60000), header(121, start+61000)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("fixture transaction")
	}
	defer tx.Rollback()
	if RegisterWatch(ctx, tx, tron.USDT, a, h0) != nil ||
		RegisterWatch(ctx, tx, tron.TRX, b, h0) != nil || tx.Commit() != nil {
		t.Fatal("fixture watch registration")
	}
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity'`)
	due := func(m, a string) {
		t.Helper()
		exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()
			WHERE method=$1 AND recipient_hex=$2 AND lane='forward'`, m, a)
	}
	step := func(w *Worker) {
		t.Helper()
		if did, err := w.Step(ctx); !did || err != nil {
			t.Fatal("expected a completed scanner step")
		}
	}
	readyB := func(want bool) {
		t.Helper()
		if got, err := Ready(ctx, db, tron.TRX, b, clock()); err != nil || got != want {
			t.Fatalf("B durable readiness, want %t", want)
		}
	}
	h1Read := func(context.Context) (tron.Header, error) { return h1, nil }
	firstRange := h1.TimeMS - 30000
	bPage := func(wantLo, wantHi int64) func(string, string, int64, int64, string) (tron.Page, error) {
		return func(m, a string, lo, hi int64, fp string) (tron.Page, error) {
			if m != tron.TRX || a != b || lo != wantLo || hi != wantHi || fp != "" {
				return tron.Page{}, errors.New("unexpected B query")
			}
			return tron.Page{}, nil
		}
	}
	due(tron.TRX, b)
	step(NewWorker(db, tronHeadBackoffSource{head: h1Read, page: bPage(start, firstRange)}))
	readyB(true)
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE method=$1`, tron.TRX)
	const fp = "local-attempts-prefix"
	due(tron.USDT, a)
	step(NewWorker(db, tronHeadBackoffSource{head: h1Read, page: func(m, recipient string, lo, hi int64, f string) (tron.Page, error) {
		if m != tron.USDT || recipient != a || lo != start || hi != firstRange || f != "" {
			return tron.Page{}, errors.New("unexpected first A page")
		}
		return tron.Page{Next: fp}, nil
	}}))
	// Represent six prior retries without sleeping or rewriting the saved prefix.
	exec(`UPDATE huetix_m0.tron_scan_tracks SET attempts=6 WHERE method=$1 AND recipient_hex=$2 AND lane='forward'`, tron.USDT, a)

	address, err := tron.ParseAddress(a)
	if err != nil {
		t.Fatal("fixture address")
	}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	genesis, pages := 0, 0
	http.DefaultTransport = quotaWire(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.trongrid.io" || r.Header.Get("TRON-PRO-API-KEY") != "" {
			return nil, errors.New("unexpected stock route; never forward")
		}
		if r.Method == http.MethodPost && r.URL.Path == "/walletsolidity/getblock" && r.URL.RawQuery == "" {
			defer r.Body.Close()
			body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
			if err != nil || string(body) != `{"detail":false,"id_or_num":"0"}` || genesis != 0 {
				return nil, errors.New("unexpected genesis verifier")
			}
			genesis++
			const block = `{"blockID":"00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc","block_header":{"raw_data":{"number":0,"timestamp":1}}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(block)), Request: r}, nil
		}
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/accounts/"+address.Base58+"/transactions/trc20" ||
			q.Get("min_timestamp") != fmt.Sprint(start-1) || q.Get("max_timestamp") != fmt.Sprint(firstRange) ||
			q.Get("fingerprint") != fp || q.Get("only_confirmed") != "true" || q.Get("only_to") != "true" ||
			q.Get("contract_address") != tron.USDTContract {
			return nil, errors.New("unexpected A continuation; never forward")
		}
		pages++
		switch pages {
		case 1:
			return nil, errors.New("synthetic transport failure")
		case 2:
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"1"}},
				Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
		default:
			return nil, errors.New("extra A retry")
		}
	})
	client, err := tron.NewClient("")
	if err != nil {
		t.Fatal("stock source unavailable")
	}
	worker := NewWorker(db, tronHeadBackoffSource{head: h1Read,
		page: func(m, a string, lo, hi int64, f string) (tron.Page, error) {
			return client.HistoryPage(ctx, m, a, lo, hi, f)
		}})
	before := clock()
	did, rejected := worker.Step(ctx)
	after := clock()
	// Non-typed provider failure is a committed local retry, not a
	// propagated provider quota error.
	if !did || rejected != nil || pages != 1 {
		t.Fatal("transport failure did not stay watch-local")
	}
	assert("SELECT last_error='' AND NOT held AND retry_at<=clock_timestamp() FROM huetix_m0.tron_scan_health WHERE singleton")
	const track = `SELECT attempts=$5 AND last_error='history_unavailable' AND
		origin_ms=$3 AND cursor_ms=$3 AND page_lo=$3 AND page_hi=$4 AND page_no=1 AND fingerprint=$6
		AND next_due BETWEEN $7::timestamptz AND $8::timestamptz
		FROM huetix_m0.tron_scan_tracks WHERE method=$1 AND recipient_hex=$2 AND lane='forward'`
	assert(track, tron.USDT, a, start, firstRange, 7, fp, before.Add(128*time.Second), after.Add(160*time.Second))
	readyB(true)
	due(tron.USDT, a) // only the fixture clock/schedule; the saved range stays intact
	before = clock()
	did, rejected = worker.Step(ctx)
	after = clock()
	var typed *tron.HTTPError
	const floor = 5 * time.Second
	if !did || !errors.As(rejected, &typed) || typed.Status != 429 || typed.RetryDelay() != floor ||
		genesis != 1 || pages != 2 {
		t.Fatal("stock 429 floor was not observed")
	}
	var shared time.Time
	var providerBackoff bool
	err = db.QueryRowContext(ctx, `SELECT retry_at,last_error='provider_backoff' AND NOT held
		FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&shared, &providerBackoff)
	if err != nil || !providerBackoff || shared.Before(before.Add(floor)) || shared.After(after.Add(floor)) {
		t.Fatal("one watch's retry budget leaked into the shared provider floor")
	}
	earliest, latest := before.Add(256*time.Second), after.Add(320*time.Second)
	assert(track, tron.USDT, a, start, firstRange, 8, fp, earliest, latest)
	due(tron.TRX, b)
	heads := 0
	healthy, err := NewWorkerWithForwardPoll(db, tronHeadBackoffSource{head: func(context.Context) (tron.Header, error) {
		heads++
		return h2, nil
	}, page: func(m, recipient string, lo, hi int64, token string) (tron.Page, error) {
		if m == tron.TRX {
			return bPage(firstRange, h2.TimeMS-30000)(m, recipient, lo, hi, token)
		}
		if m == tron.USDT && recipient == a &&
			((lo == start && hi == firstRange && token == fp) ||
				(lo == firstRange && hi == h2.TimeMS-30000 && token == "")) {
			return tron.Page{}, nil
		}
		return tron.Page{}, errors.New("unexpected retry window")
	}}, 30)
	if err != nil {
		t.Fatal(err)
	}
	readyB(false)
	if worked, err := healthy.Step(ctx); worked || err != nil || heads != 0 || healthy.ObservedForward(tron.TRX, b) {
		t.Fatal("B was admitted before the provider clock floor")
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for clock().Before(shared) {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("shared provider floor did not expire")
		}
	}
	readyB(false)
	step(healthy)
	readyB(true)
	if heads != 1 || !healthy.ObservedForward(tron.TRX, b) || pages != 2 {
		t.Fatal("B did not prove its own fresh range while A remained parked")
	}
	assert(track, tron.USDT, a, start, firstRange, 8, fp, earliest, latest)
	// Resume the exact saved continuation after restart. It may advance
	// history, but cannot prove the new process has read a whole window.
	due(tron.USDT, a)
	step(healthy)
	if healthy.ObservedForward(tron.USDT, a) {
		t.Fatal("inherited prefix authorized issuance on a new worker")
	}
	assert(`SELECT cursor_ms=$2 AND fingerprint='' AND attempts=0 AND next_due<=clock_timestamp()
		FROM huetix_m0.tron_scan_tracks WHERE method=$1 AND lane='forward'`, tron.USDT, firstRange)
	step(healthy)
	if !healthy.ObservedForward(tron.USDT, a) || !healthy.ObservedForward(tron.TRX, b) {
		t.Fatal("both current windows must be witnessed")
	}
	assert(`SELECT count(*)=2 FROM huetix_m0.tron_scan_tracks WHERE lane='forward'
		AND cursor_ms=$1 AND next_due-last_completed BETWEEN interval '29.9 seconds' AND interval '30.1 seconds'`,
		h2.TimeMS-30000)
	assert("SELECT NOT EXISTS (SELECT FROM huetix_m0.tron_inbox)")
}
