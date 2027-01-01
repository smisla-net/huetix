package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
)

type countedTRONHead struct {
	mountedTRONSource
	reads      int
	localQuota time.Time
	history    func(string, string, int64, int64, string) (tron.Page, error)
	receipt    func(string, string, string, tron.Header) (tron.Resolution, error)
}

func (s *countedTRONHead) QuotaRetryAt() time.Time { return s.localQuota }

func (s *countedTRONHead) HistoryPage(ctx context.Context, method, recipient string, lo, hi int64, fingerprint string) (tron.Page, error) {
	if s.history != nil {
		return s.history(method, recipient, lo, hi, fingerprint)
	}
	return s.mountedTRONSource.HistoryPage(ctx, method, recipient, lo, hi, fingerprint)
}

func (s *countedTRONHead) Resolve(ctx context.Context, method, recipient, txID string, head tron.Header) (tron.Resolution, error) {
	if s.receipt != nil {
		return s.receipt(method, recipient, txID, head)
	}
	return s.mountedTRONSource.Resolve(ctx, method, recipient, txID, head)
}

func (s *countedTRONHead) Head(ctx context.Context) (tron.Header, error) {
	s.reads++
	return s.mountedTRONSource.Head(ctx)
}

func TestTRONWorkspaceProviderChecksCurrentGenerationPG(t *testing.T) {
	migrate, db := prepareWorkspaceIssuanceDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	key := make([]byte, 32)
	store, err := networksettings.New(db, key)
	if err != nil {
		t.Fatal(err)
	}
	bsc, err := bscsettings.New(db, key)
	if err != nil {
		t.Fatal(err)
	}
	const name = networksettings.TRON
	src := &countedTRONHead{mountedTRONSource: mountedTRONSource{
		head: tron.Header{Number: 120, TimeMS: time.Now().Add(-50 * time.Second).UnixMilli(),
			ID: fmt.Sprintf("%016x%s", 120, strings.Repeat("a", 48))},
	}}
	gen := func(revision int64) *chainGeneration {
		return &chainGeneration{version: revision, w: &Workers{
			tron: &tronRuntime{db: db, src: src, scanner: tronscan.NewWorker(db, src)},
		}}
	}
	chain := &workspaceChain{name: name, pause: make(chan chainPause)}
	chain.active.Store(gen(0))
	const primary, alternate, limited = "synthetic-provider-one", "synthetic-provider-two", "synthetic-provider-limited"
	const third, fourth = "synthetic-provider-three", "synthetic-provider-four"
	calls := map[string]int{}
	m := &workspaceSources{db: db, key: key, store: store, bsc: &workspaceBSC{settings: bsc},
		verifyTRON: func(_ context.Context, key string) error {
			calls[key]++
			switch key {
			case alternate, third, fourth:
				return nil
			case limited:
				return &tron.HTTPError{Status: http.StatusTooManyRequests, RetryAfter: 20 * time.Second}
			default:
				t.Fatalf("unexpected synthetic candidate key")
				return nil
			}
		},
		chains: map[string]*workspaceChain{name: chain}, checks: map[string]*providerCheck{}}
	for _, n := range []string{networksettings.BSC, networksettings.Ethereum, name, networksettings.TON} {
		m.checks[n] = newProviderCheck()
	}
	check := func(want string, reads int) {
		t.Helper()
		got, err := m.check(ctx, name)
		if err != nil || got != want || src.reads != reads {
			t.Fatalf("check = %q, %v; upstream heads = %d, want %q and %d", got, err, src.reads, want, reads)
		}
		rows, err := m.read(ctx)
		if err != nil || rows[name].Status != want || src.reads != reads {
			t.Fatalf("read after check = %+v, %v, %d; want %q and %d", rows[name], err, src.reads, want, reads)
		}
	}
	// A synthetic pause acknowledgment lets us exercise the actual prepare
	// callback with no running network observer.
	startPause := func() <-chan struct{} {
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			select {
			case req := <-chain.pause:
				chain.active.Load().paused.Store(true)
				close(req.stopped)
				select {
				case <-req.resume:
				case <-ctx.Done():
				}
				chain.active.Load().paused.Store(false)
			case <-ctx.Done():
			}
		}()
		return finished
	}
	write := func(prepared owner.PreparedNetworkSource, commit bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := prepared.Save(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if commit {
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	setup := func(revision int64, value string, commit bool) {
		t.Helper()
		finished := startPause()
		prepared, err := m.prepare(ctx, name, value, revision)
		if err != nil || prepared.Resume == nil {
			t.Fatal("credential preparation", err)
		}
		defer func() {
			prepared.Resume()
			<-finished
		}()
		write(prepared, commit)
	}
	check("missing", 0)
	if err := m.checkReserve(ctx, name, limited); !errors.Is(err, networksettings.ErrUnavailable) || calls[limited] != 1 {
		t.Fatal("known reserve key did not receive synthetic backoff", err)
	}
	m.checks[name] = newProviderCheck() // A new process has no local candidate hold.
	if prepared, err := m.prepare(ctx, name, limited, 0); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil {
		t.Fatal("known quota cooldown did not stop first setup", err)
	}
	setup(0, primary, true)
	check("pending", 0)
	chain.active.Store(gen(1))
	check("ready", 1)
	check("ready", 1)
	if err := m.checkReserve(ctx, name, primary); err != nil || src.reads != 1 {
		t.Fatal("same credential did not reuse current evidence", err, src.reads)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	addr := "41" + strings.Repeat("1", 40)
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.projects(id,owner_username,name)
		VALUES($1,'fixture','provider fixture')`, project); err != nil {
		t.Fatal(err)
	}
	if err := chain.active.Load().w.tron.setProjectTRON(ctx, tx, project, addr, false); err != nil {
		t.Fatal(err)
	}
	if err := tronscan.RegisterWatch(ctx, tx, tron.TRX, addr, src.head); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check("ready", 1)
	if _, err := migrate.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks
		SET next_due=clock_timestamp()+interval '1 hour' WHERE lane<>'forward'`); err != nil {
		t.Fatal(err)
	}
	startMS := src.head.TimeMS
	src.head = tron.Header{Number: 131, TimeMS: startMS + 35_000, ID: fmt.Sprintf("%016x%s", 131, strings.Repeat("b", 48))}
	windowEnd := src.head.TimeMS - 30_000
	refusal := &tron.HTTPError{Status: http.StatusTooManyRequests, RetryAfter: 24 * time.Hour}
	pageReads := 0
	receiptReads := 0
	txID := strings.Repeat("a", 64)
	src.history = func(method, recipient string, lo, hi int64, fingerprint string) (tron.Page, error) {
		pageReads++
		if method != tron.TRX || recipient != addr || lo != startMS || hi != windowEnd || fingerprint != "" {
			t.Fatal("retry changed the forward job's range or identity")
		}
		if pageReads == 1 {
			return tron.Page{}, refusal
		}
		return tron.Page{TxIDs: []string{txID}}, nil
	}
	src.receipt = func(method, recipient, id string, head tron.Header) (tron.Resolution, error) {
		receiptReads++
		if method != tron.TRX || recipient != addr || id != txID || head.Number != src.head.Number {
			t.Fatal("retry changed the pending receipt's identity")
		}
		if receiptReads == 1 {
			return tron.Resolution{}, refusal
		}
		return tron.Resolution{Reason: "not_a_payment"}, nil
	}
	scanQuota := func(w *tronscan.Worker) {
		t.Helper()
		var limited *tron.HTTPError
		if did, err := w.Step(ctx); !did || !errors.As(err, &limited) || limited.Status != 429 {
			t.Fatalf("expected durable scanner 429, got %v, %v", did, err)
		}
		var shared bool
		if err := db.QueryRowContext(ctx, `SELECT retry_at>clock_timestamp()+interval '23 hours'
			AND last_error='provider_backoff' FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&shared); err != nil || !shared {
			t.Fatal("provider Retry-After was shortened", err)
		}
	}
	waitDue := func(query string) {
		t.Helper()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			var due bool
			err := db.QueryRowContext(ctx, query, addr).Scan(&due)
			if err != nil {
				t.Fatal(err)
			}
			if due {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("original job did not reach its local retry")
			case <-ticker.C:
			}
		}
	}
	chain.active.Load().w.tron.scanner = tronscan.NewWorker(db, src)
	scanQuota(chain.active.Load().w.tron.scanner)
	check("unavailable", 2)
	if err := m.checkReserve(ctx, name, primary); !errors.Is(err, networksettings.ErrUnavailable) || calls[primary] != 0 {
		t.Fatal("reserve check bypassed primary cooldown", err, calls[primary])
	}
	if prepared, err := m.prepare(ctx, name, primary, 1); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil || calls[primary] != 0 {
		t.Fatal("same-key save bypassed primary cooldown", err, calls[primary])
	}
	if err := m.checkReserve(ctx, name, alternate); err != nil || calls[alternate] != 1 {
		t.Fatal("primary cooldown prevented an alternate reserve check", err, calls[alternate])
	}
	for range 2 {
		if err := m.checkReserve(ctx, name, limited); !errors.Is(err, networksettings.ErrUnavailable) || calls[limited] != 1 {
			t.Fatal("alternate key did not honor its own Retry-After", err, calls[limited])
		}
	}

	if prepared, err := m.prepare(ctx, name, limited, 1); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil || calls[limited] != 1 {
		t.Fatal("replacement probe ignored the alternate key cooldown", err, calls[limited])
	}

	setup(1, alternate, false)
	check("unavailable", 2)
	if err := m.requireTRONCandidate(ctx, primary); err != nil {
		t.Fatal("rolled-back rotation recorded old cooldown outside its transaction", err)
	}
	setup(1, alternate, true)
	if calls[alternate] != 3 {
		t.Fatal("distinct staged key did not receive isolated validation", calls[alternate])
	}
	check("pending", 2)
	if _, err := m.prepare(ctx, name, alternate, 1); !errors.Is(err, networksettings.ErrConflict) {
		t.Fatal("stale revision could prepare another write", err)
	}
	chain.active.Store(gen(2))
	check("pending", 2)
	if prepared, err := m.prepare(ctx, name, primary, 2); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil || calls[primary] != 0 {
		t.Fatal("switching back bypassed original key cooldown", err, calls[primary])
	}
	worker := chain.active.Load().w.tron.scanner
	if ready, err := worker.ObservedReady(ctx, db, tron.TRX, addr, time.Now()); err != nil || ready {
		t.Fatalf("rotation inherited old issuance readiness: %v, %v", ready, err)
	}
	var saved bool
	err = db.QueryRowContext(ctx, `SELECT last_error='history_unavailable' AND attempts=1
		AND page_lo=$2 AND page_hi=$3 AND cursor_ms=$2 AND next_due<clock_timestamp()+interval '3 seconds'
		FROM huetix_m0.tron_scan_tracks WHERE recipient_hex=$1 AND lane='forward'`, addr, startMS, windowEnd).Scan(&saved)
	if err != nil || !saved {
		t.Fatal("activation lost page failure, range, or short local retry", err)
	}
	waitDue(`SELECT next_due<=clock_timestamp() FROM huetix_m0.tron_scan_tracks WHERE recipient_hex=$1 AND lane='forward'`)
	scanQuota(worker)
	if pageReads != 2 || receiptReads != 1 {
		t.Fatalf("replacement did not finish exact page before receipt refusal: %d pages, %d receipts", pageReads, receiptReads)
	}
	setup(2, third, true)
	chain.active.Store(gen(3))
	check("pending", 3)
	if prepared, err := m.prepare(ctx, name, alternate, 3); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil {
		t.Fatal("receipt refusal did not follow outgoing key", err)
	}
	err = db.QueryRowContext(ctx, `SELECT state='pending' AND last_error='receipt_unavailable' AND attempts=1
		AND next_due<clock_timestamp()+interval '3 seconds'
		FROM huetix_m0.tron_receipt_jobs WHERE recipient_hex=$1 AND tx_id=$2`, addr, txID).Scan(&saved)
	if err != nil || !saved {
		t.Fatal("activation changed pending receipt or its local retry", err)
	}
	waitDue(`SELECT next_due<=clock_timestamp() FROM huetix_m0.tron_receipt_jobs WHERE recipient_hex=$1`)
	worker = chain.active.Load().w.tron.scanner
	if did, err := worker.Step(ctx); err != nil || !did || receiptReads != 2 || pageReads != 2 {
		t.Fatalf("replacement did not retry the exact pending receipt: %v, %v, %d pages, %d receipts", did, err, pageReads, receiptReads)
	}
	err = db.QueryRowContext(ctx, `SELECT state='ignored' AND last_error='' AND attempts=0
		FROM huetix_m0.tron_receipt_jobs WHERE recipient_hex=$1 AND tx_id=$2`, addr, txID).Scan(&saved)
	if err != nil || !saved {
		t.Fatal("fresh receipt resolution did not replace the old failure", err)
	}
	check("ready", 4)
	src.localQuota = time.Now().Add(time.Hour) // Actual preview behavior is tested in the stock client.
	check("unavailable", 4)
	if resumed, err := m.load(ctx, name, chain.active.Load()); err != nil || resumed != chain.active.Load() || resumed.w.tron.quotaRetryAt().IsZero() {
		t.Fatal("resuming unchanged credentials discarded local pacer", err)
	}
	if prepared, err := m.prepare(ctx, name, third, 3); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil {
		t.Fatal("same-key save discarded a local-only quota hold", err)
	}
	if _, err := migrate.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health
		SET last_error='regressed_or_conflicting_head',held=true,retry_at=clock_timestamp()+interval '20 seconds'
		WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	setup(3, fourth, true)
	src.localQuota = time.Time{} // New client has a different key and its own pacer.
	chain.active.Store(gen(4))
	check("unavailable", 4)
	if prepared, err := m.prepare(ctx, name, third, 4); !errors.Is(err, networksettings.ErrUnavailable) || prepared.Resume != nil {
		t.Fatal("switching back discarded the previous key's local quota hold", err)
	}
	var preserved bool
	err = db.QueryRowContext(ctx, `SELECT held AND last_error='regressed_or_conflicting_head'
		AND retry_at > clock_timestamp() AND head_id=$1 AND EXISTS(
			SELECT FROM huetix_m0.tron_scan_tracks WHERE lane='forward' AND recipient_hex=$2 AND cursor_ms=$3)
		FROM huetix_m0.tron_scan_health WHERE singleton`, src.head.ID, addr, src.head.TimeMS-30_000).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatal("credential replacement changed a non-quota hold or durable cursor", err)
	}

}

// One workspace worker can have a committed ten-second boundary from before
// a shorter quota hold recorded by an optional reader on the same database.
func TestTRONWorkspacePreviewResumePG(t *testing.T) {
	migrate, db := prepareWorkspaceIssuanceDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	a, err := tron.ParseAddress("41" + strings.Repeat("1", 40))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	header := func(n int64, age time.Duration) tron.Header {
		return tron.Header{Number: n, TimeMS: now.Add(-age).UnixMilli(), ID: fmt.Sprintf("%016x%s", n, strings.Repeat("a", 48))}
	}
	start := header(100, 160*time.Second)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','resume')`, project); err != nil {
		t.Fatal(err)
	}
	rt := &tronRuntime{db: db}
	if err := rt.setProjectTRON(ctx, tx, project, a.Hex, false); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{tron.TRX, tron.USDT} {
		if err := tronscan.RegisterWatch(ctx, tx, m, a.Hex, start); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	due := func(m string) {
		t.Helper()
		_, err := migrate.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET next_due=CASE
		WHEN lane='forward' AND method=$1 THEN clock_timestamp() ELSE 'infinity'::timestamptz END`, m)
		if err != nil {
			t.Fatal(err)
		}
	}
	src := &countedTRONHead{mountedTRONSource: mountedTRONSource{head: header(140, 40*time.Second)}}
	var pages []string
	src.history = func(method, recipient string, lo, hi int64, fp string) (tron.Page, error) {
		if recipient != a.Hex || fp != "" || lo >= hi {
			t.Fatal("invalid forward request")
		}
		pages = append(pages, method)
		return tron.Page{}, nil
	}
	worker := tronscan.NewWorkspaceWorker(db, src)
	step := func(want bool) {
		t.Helper()
		if did, e := worker.Step(ctx); e != nil || did != want {
			t.Fatalf("step=%t want=%t: %v", did, want, e)
		}
	}
	ready := func(method string, want bool) {
		t.Helper()
		if ok, e := worker.ObservedReady(ctx, db, method, a.Hex, time.Now()); e != nil || ok != want {
			t.Fatalf("%s readiness=%t want=%t: %v", method, ok, want, e)
		}
	}
	due(tron.TRX)
	before := time.Now()
	step(true)
	ready(tron.TRX, true)
	if src.reads != 1 || len(pages) != 1 || pages[0] != tron.TRX {
		t.Fatal("expected a single TRX forward page")
	}

	// Only the optional request receives a denial. Its stock client records
	// the shared cooldown without accessing the worker or its local cache.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/accounts/"+a.Base58+"/transactions/trc20" || r.URL.Query().Get("only_unconfirmed") != "true" {
			t.Error("unexpected preview request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = trxLoopbackTransport{target, server.Client().Transport}
	defer func() { http.DefaultTransport = old }()
	client, err := tron.NewWorkspaceClient("")
	if err != nil {
		t.Fatal(err)
	}
	tronscan.BindPreviewQuotaHold(db, client)
	_, starts, err := client.PreviewMeasured(ctx, tron.USDT, a.Hex, now.UnixMilli()-60_000, now.UnixMilli())
	var limited *tron.HTTPError
	if starts != 1 || !errors.As(err, &limited) || limited.Status != http.StatusTooManyRequests || limited.RetryDelay() != 5*time.Second {
		t.Fatalf("expected one optional 429, starts=%d: %v", starts, err)
	}
	var waitUntil time.Time
	if err := db.QueryRowContext(ctx, `SELECT retry_at FROM huetix_m0.tron_scan_health WHERE singleton AND NOT held
	AND last_error='provider_backoff' AND retry_at>clock_timestamp()`).Scan(&waitUntil); err != nil {
		t.Fatal(err)
	}
	due(tron.USDT)
	step(false)
	ready(tron.TRX, false)
	if src.reads != 1 || len(pages) != 1 {
		t.Fatal("scanner sent a request during backoff")
	}
	time.Sleep(time.Until(waitUntil) + 20*time.Millisecond)
	ready(tron.TRX, false)
	src.head = header(142, 34*time.Second)
	if time.Since(before) >= 10*time.Second {
		t.Fatal("missed the cached-boundary window")
	}
	step(true)
	if src.reads != 2 || len(pages) != 2 || pages[1] != tron.USDT {
		t.Fatalf("first due page after optional 429 reused a pre-quota boundary: heads=%d pages=%v", src.reads, pages)
	}
	ready(tron.TRX, true)
	ready(tron.USDT, true)
	due(tron.TRX)
	step(true)
	if src.reads != 2 || len(pages) != 3 || pages[2] != tron.TRX {
		t.Fatal("healthy adjacent scans stopped sharing a head")
	}
}
