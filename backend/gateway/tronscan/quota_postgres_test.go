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
	"reflect"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// Test-only terminal transport: no listener, DNS, external keys or network.
// Count HTTP attempts after the real client's cache/pacer, not Source calls.
// Run alone in the offline container via tests/tron-pilot/quota.sh.
type quotaWire func(*http.Request) (*http.Response, error)

func (f quotaWire) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTRONQuotaFourWatchesPG(t *testing.T) {
	if os.Getenv("HUETIX_QUOTA_FIXTURE") != "isolated-container" {
		t.Skip("requires isolated PostgreSQL 18.6")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	connect := func(role string) *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", "postgres://"+role+"@127.0.0.1:5432/huetix_tron_quota_fixture?sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	admin := connect("postgres")
	assert := func(q string, args ...any) {
		t.Helper()
		var ok bool
		if err := admin.QueryRowContext(ctx, q, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v, ok=%v", q, err, ok)
		}
	}
	assert(`SELECT current_database()='huetix_tron_quota_fixture' AND current_setting('server_version_num')='180006' AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:quota-disposable' AND to_regnamespace('huetix_m0') IS NULL`)
	if _, err := admin.ExecContext(ctx, `CREATE ROLE quota_runtime LOGIN; CREATE SCHEMA huetix_m0; GRANT USAGE ON SCHEMA huetix_m0 TO quota_runtime;`+SchemaSQL+strings.ReplaceAll(GrantsSQL, "{{runtime}}", "quota_runtime")); err != nil {
		t.Fatal(err)
	}
	db := connect("quota_runtime")
	headMS := time.Now().UnixMilli()
	headNum := 100
	fixtureTransfer := true
	startMS := headMS - 120_000
	eventMS := startMS + 10_000
	id := strings.Repeat("3", 64)
	blockID := func(n int) string { return fmt.Sprintf("%016x%048x", n, n) }
	address := func(chr string) tron.Address {
		a, err := tron.ParseAddress("41" + strings.Repeat(chr, 40))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a, b := address("1"), address("2")
	for _, owner := range []tron.Address{a, b} {
		for _, method := range []string{tron.TRX, tron.USDT} {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = RegisterWatch(ctx, tx, method, owner.Hex, tron.Header{Number: 10, TimeMS: startMS, ID: blockID(10)}); err == nil {
				err = RegisterOrderWindow(ctx, tx, method, owner.Hex, "order-"+method+"-"+owner.Hex, startMS, startMS+1_200_000)
			}
			if err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	type obj = map[string]any
	counts := map[string]int{}
	last := time.Time{}
	var starts, denials, resumes, previewStatus int
	var previewHTTPStarted, previewHTTPEnded, firstFinancialHTTP time.Time
	previewEntered := make(chan struct{})
	previewCompetitors := 32
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = quotaWire(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.trongrid.io" || r.Header.Get("TRON-PRO-API-KEY") != "" {
			t.Fatal("unexpected provider origin or key")
		}
		now := time.Now()
		// Count inside RoundTrip; tolerate scheduler jitter between pacer admission and this observer.
		if !last.IsZero() && now.Sub(last) < 450*time.Millisecond {
			t.Fatalf("wire burst: %v", now.Sub(last))
		}
		last = now
		starts++
		if r.URL.Query().Get("only_unconfirmed") == "true" {
			if previewStatus != 0 {
				return &http.Response{StatusCode: previewStatus, Header: http.Header{"Retry-After": {"30"}},
					Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
			}
			counts["preview"]++
			if counts["preview"] != 1 {
				return nil, errors.New("optional contender reached the provider")
			}
			previewHTTPStarted = now
			close(previewEntered)
			<-r.Context().Done() // exercise the real request's 2-second deadline
			previewHTTPEnded = time.Now()
			return nil, r.Context().Err()
		}
		if firstFinancialHTTP.IsZero() {
			firstFinancialHTTP = now
		}
		status := 200
		h := make(http.Header)
		var req, doc obj
		if r.Body != nil {
			defer r.Body.Close()
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
		}
		switch path := r.URL.Path; path {
		case "/walletsolidity/getblock":
			n, ts := headNum, headMS
			hdrID := blockID(n)
			switch req["id_or_num"] {
			case nil:
				counts["head"]++
			case "0":
				counts["genesis"]++
				n, ts = 0, 1
				hdrID = "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc"
			case "20":
				counts["historical"]++
				n, ts = 20, eventMS
				hdrID = blockID(n)
			default:
				t.Fatal("unexpected header")
			}
			doc = obj{"blockID": hdrID, "block_header": obj{"raw_data": obj{"number": n, "timestamp": ts}}}
		case "/walletsolidity/gettransactionbyid":
			counts["body"]++
			if req["value"] != id {
				t.Fatal("unexpected tx")
			}
			doc = obj{"txID": id, "raw_data": obj{"contract": []obj{{"type": "TriggerSmartContract"}}}}
		case "/walletsolidity/gettransactioninfobyid":
			counts["receipt"]++
			if req["value"] != id {
				t.Fatal("unexpected receipt")
			}
			doc = obj{"id": id, "blockNumber": 20, "blockTimeStamp": eventMS, "receipt": obj{"result": "SUCCESS"},
				"log": []obj{{"address": "a614f803b6fd780986a42c78ec9c7f77e6ded13c", "topics": []string{"ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef", strings.Repeat("0", 24) + strings.Repeat("4", 40), strings.Repeat("0", 24) + a.Hex[2:]}, "data": fmt.Sprintf("%064x", 110000)}}}
		default:
			p := strings.Split(path, "/")
			if (len(p) != 5 && len(p) != 6) || p[1] != "v1" || p[2] != "accounts" || p[4] != "transactions" {
				t.Fatal("unknown request", path)
			}
			owner, err := tron.ParseAddress(p[3])
			if err != nil || (owner != a && owner != b) {
				t.Fatal("unknown recipient")
			}
			method := tron.TRX
			q := r.URL.Query()
			if len(p) == 6 {
				if p[5] != "trc20" || q.Get("contract_address") != tron.USDTContract {
					t.Fatal("wrong token filter")
				}
				method = tron.USDT
			}
			var lane string
			// The worker commits its claim (including lane) before sending a page.
			if err = db.QueryRowContext(ctx, `SELECT (ARRAY['forward','overlap','invoice','audit'])[1+last_lane] FROM huetix_m0.tron_scan_watch WHERE recipient_hex=$1 AND method=$2 AND lease_until>clock_timestamp()`, owner.Hex, method).Scan(&lane); err != nil {
				t.Fatal(err)
			}
			counts[method+"/"+lane]++
			rows := []obj{}
			meta := obj{"at": headMS}
			fp := q.Get("fingerprint")
			if fixtureTransfer && owner == a && method == tron.USDT {
				rows = []obj{{"type": "Transfer", "transaction_id": id, "block_timestamp": eventMS, "to": a.Base58, "token_info": obj{"address": tron.USDTContract}}}
				if lane == "forward" {
					if fp == "" {
						meta["fingerprint"] = "next-page"
					} else if fp != "next-page" {
						t.Fatal("wrong continuation")
					} else if denials == 0 {
						denials++
						status = 429
						h.Set("Retry-After", "6")
					} else {
						resumes++
					}
				} else if fp != "" {
					t.Fatal("unexpected pagination")
				}
			} else if fp != "" {
				t.Fatal("unexpected pagination")
			}
			meta["page_size"] = len(rows)
			doc = obj{"data": rows, "success": true, "meta": meta}
		}
		buf, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(string(buf))), Request: r}, nil
	})
	client := func() *tron.Client {
		c, err := tron.NewClient("")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	stock := client()
	worker := NewWorker(db, stock)
	previewResult := make(chan error, 1)
	go func() {
		_, e := stock.Preview(ctx, tron.USDT, a.Hex, headMS-60_000, headMS)
		previewResult <- e
	}()
	select {
	case <-ctx.Done():
		t.Fatal("optional HTTP never started")
	case <-previewEntered:
	}
	// A real scanner step competes for the same client. A single
	// admitted preview can wait on HTTP, but no new optional contender
	// may get a provider request while it still holds the gate.
	firstStep := make(chan error, 1)
	go func() {
		did, e := worker.Step(ctx)
		if e == nil && !did {
			e = errors.New("initial scanner step did not run")
		}
		firstStep <- e
	}()
	for range previewCompetitors {
		if events, e := stock.Preview(ctx, tron.TRX, b.Hex, headMS-60_000, headMS); e == nil || len(events) != 0 {
			t.Fatalf("optional contender got a result: %v %v", events, e)
		}
	}
	if e := <-previewResult; e == nil {
		t.Fatal("stalled optional request did not time out")
	}
	if e := <-firstStep; e != nil {
		t.Fatal(e)
	}
	previewHeld := previewHTTPEnded.Sub(previewHTTPStarted)
	payableFirst := firstFinancialHTTP.Sub(previewHTTPEnded)
	if previewHeld < 1900*time.Millisecond || previewHeld > 3*time.Second ||
		payableFirst < 0 || payableFirst > time.Second {
		t.Fatalf("unexpected shared-client timing: preview %s, scanner after release %s", previewHeld, payableFirst)
	}
	t.Logf("one hung preview admitted (%s); %d competing optional calls; first financial HTTP after release %s",
		previewHeld, previewCompetitors, payableFirst)

	for n := 1; n < 35; n++ {
		did, err := worker.Step(ctx)
		var he *tron.HTTPError
		if errors.As(err, &he) && he.Status == 429 {
			assert(`SELECT last_error='provider_backoff' AND retry_at>clock_timestamp()+interval '5 seconds' FROM huetix_m0.tron_scan_health`)
			assert(`SELECT fingerprint='next-page' AND page_no=1 AND cursor_ms=$1 AND page_lo=$1 AND page_hi=$2 FROM huetix_m0.tron_scan_tracks WHERE method='usdt.trc20' AND lane='forward' AND recipient_hex=$3`, startMS, headMS-30_000, a.Hex)
			assert(`SELECT frontier_ms=$1 FROM huetix_m0.tron_scan_watch WHERE method='usdt.trc20' AND recipient_hex=$2`, startMS, a.Hex)
			before := starts
			for _, owner := range []tron.Address{a, b} {
				for _, method := range []string{tron.USDT, tron.TRX} {
					if ready, err := Ready(ctx, db, method, owner.Hex, time.Now()); err != nil || ready {
						t.Fatalf("issuance during cooldown: %v %v", ready, err)
					}
				}
			}
			// Process-local cooldown blocks a concurrent caller; a *new* client/worker
			// still sees the persisted PG cooldown without making even a genesis request.
			if _, err = stock.Head(ctx); !errors.As(err, &he) || he.Status != 429 {
				t.Fatalf("client cooldown: %v", err)
			}
			for range 2 {
				if did, err := NewWorker(db, client()).Step(ctx); err != nil || did {
					t.Fatalf("restarted during cooldown: %v %v", did, err)
				}
			}
			if starts != before {
				t.Fatal("cooldown issued HTTP")
			}
			time.Sleep(6100 * time.Millisecond)
			stock = client()
			worker = NewWorker(db, stock)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !did {
			break
		}
	}
	if denials != 1 || resumes != 1 {
		t.Fatal("missing continuation failure/retry", denials, resumes)
	}
	assert(`SELECT count(*)=16 AND bool_and(last_completed IS NOT NULL AND fingerprint='' AND page_no=0) FROM huetix_m0.tron_scan_tracks`)
	assert(`SELECT count(*)=4 AND bool_and(frontier_ms=$1 AND NOT held) FROM huetix_m0.tron_scan_watch`, headMS-30_000)
	assert(`SELECT count(*)=1 AND bool_and(state='verified') FROM huetix_m0.tron_receipt_jobs`)
	assert(`SELECT count(*)=1 AND bool_and(method='usdt.trc20' AND tx_id=$1 AND event_index=0 AND amount_raw=110000 AND recipient_hex=$2) FROM huetix_m0.tron_inbox`, id, a.Hex)
	requireFourReady := func() {
		// Eligibility for the four scanner watches recovers after the same
		// continuation succeeds (this is not an HTTP invoice issuance test).
		for _, owner := range []tron.Address{a, b} {
			for _, method := range []string{tron.USDT, tron.TRX} {
				if ready, err := Ready(ctx, db, method, owner.Hex, time.Now()); err != nil || !ready {
					t.Fatalf("one of the four watches is not ready: %v %v", ready, err)
				}
			}
		}
	}
	requireFourReady()

	expected := map[string]int{"preview": 1, "genesis": 2, "head": counts["head"], "historical": 1, "body": 1, "receipt": 1}
	for _, method := range []string{tron.TRX, tron.USDT} {
		for _, lane := range []string{"forward", "overlap", "invoice", "audit"} {
			expected[method+"/"+lane] = 2
		}
	}
	expected["usdt.trc20/forward"] += 2 // two A continuation attempts, including one 429
	if !reflect.DeepEqual(counts, expected) || counts["head"] < 2 {
		t.Fatalf("wire counts: got %v, want %v", counts, expected)
	}
	t.Logf("wire requests=%d, by class=%v; 429=%d, successful continuation retries=%d; A/B x TRX/USDT; one synthetic verified inbox, zero external calls", starts, counts, denials, resumes)
	// Compare the stock profile with an opt-in, using the same real worker,
	// transport and recipient history. PostgreSQL time alone decides due work.
	// Advance only the isolated fixture's due timestamps to model passing 20s;
	// measure actual HTTP starts rather than extrapolating provider quotas.
	fixtureTransfer = false
	execFixture := func(query string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	newHead := func() {
		headNum++
		headMS = time.Now().UnixMilli()
	}
	stepBothAssets := func(w *Worker) {
		t.Helper()
		for range 2 {
			if did, err := w.Step(ctx); !did || err != nil {
				t.Fatalf("expected scheduled forward page: did=%v err=%v", did, err)
			}
		}
	}
	newHead()
	// Both profiles share the same worker queue. Isolate the initial A and
	// B seeding rounds, then leave both normally schedulable for comparison.
	execFixture(`UPDATE huetix_m0.tron_scan_tracks SET next_due='infinity' WHERE lane='forward'`)
	execFixture(`UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity' WHERE lane='forward' AND recipient_hex=$1`, a.Hex)
	worker.cacheUntil = time.Time{}
	stepBothAssets(worker)
	slower, err := NewWorkerWithForwardPoll(db, stock, 30)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(`UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity' WHERE lane='forward' AND recipient_hex=$1`, b.Hex)
	stepBothAssets(slower)
	rows, err := admin.QueryContext(ctx, `SELECT recipient_hex, method, COALESCE(EXTRACT(EPOCH FROM next_due-last_completed)::text, ''), cursor_ms
        FROM huetix_m0.tron_scan_tracks WHERE lane='forward' ORDER BY recipient_hex,method`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var owner, method, delay string
		var cursor int64
		if err = rows.Scan(&owner, &method, &delay, &cursor); err != nil {
			t.Fatal(err)
		}
		t.Logf("forward watch %s %s: delay=%s, cursor=%d (safe=%d)", owner[2:3], method, delay, cursor, headMS-30000)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	assert(`SELECT count(*)=4 AND bool_and(EXTRACT(EPOCH FROM next_due-last_completed)
        BETWEEN CASE WHEN recipient_hex=$1 THEN 9.9 ELSE 29.9 END
        AND CASE WHEN recipient_hex=$1 THEN 10.1 ELSE 30.1 END)
        FROM huetix_m0.tron_scan_tracks WHERE lane='forward'`, a.Hex)
	requireFourReady()
	execFixture(`UPDATE huetix_m0.tron_scan_tracks SET next_due=next_due-interval '20 seconds' WHERE lane='forward'`)
	usdtBefore, trxBefore, headsBefore := counts[tron.USDT+"/forward"], counts[tron.TRX+"/forward"], counts["head"]
	newHead()
	worker.cacheUntil = time.Time{}
	stepBothAssets(worker)
	if did, err := worker.Step(ctx); err != nil || did {
		t.Fatalf("B unexpectedly due: did=%v err=%v", did, err)
	}
	if counts[tron.USDT+"/forward"] != usdtBefore+1 || counts[tron.TRX+"/forward"] != trxBefore+1 ||
		counts["head"] != headsBefore+1 {
		t.Fatalf("wrong 20s window delta: %v", counts)
	}
	assert(`SELECT count(*)=4 AND bool_and(CASE WHEN recipient_hex=$1 THEN head_height=$2 ELSE head_height=$2-1 END)
            FROM huetix_m0.tron_scan_watch`, a.Hex, headNum)
	requireFourReady()
	assert(`SELECT count(*)=1 FROM huetix_m0.tron_inbox`)
	t.Log("paced forward window: elapsed=20s model; stock A 2 history starts (1 USDT + 1 TRX), opt-in B 0; shared head +1; Ready A/B x USDT/TRX; no new verified payment")

	// No financial step can learn this fault. A genuine shared-client preview
	// 429 must durably block a freshly constructed financial client on its
	// first step, with due work present and the existing four watches intact.
	BindPreviewQuotaHold(db, stock)
	execFixture(`UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()-interval '1 second' WHERE lane='forward'`)
	before := starts
	previewStatus = http.StatusForbidden
	var limited *tron.HTTPError
	if _, err := stock.Preview(ctx, tron.USDT, a.Hex, headMS-60_000, headMS); !errors.As(err, &limited) || limited.Status != previewStatus {
		t.Fatal("isolated preview 403 was not observed")
	}
	if starts != before+1 {
		t.Fatal("no physical preview 403 attempt")
	}
	requireFourReady()

	previewStatus = http.StatusTooManyRequests
	if _, err := stock.Preview(ctx, tron.USDT, a.Hex, headMS-60_000, headMS); !errors.As(err, &limited) ||
		limited.Status != previewStatus || limited.RetryDelay() != 30*time.Second {
		t.Fatal("isolated shared preview 429 was not observed")
	}
	if starts != before+2 {
		t.Fatal("no physical preview 429 attempt")
	}
	var heldUntil time.Time
	if err := db.QueryRowContext(ctx, `SELECT retry_at FROM huetix_m0.tron_scan_health WHERE last_error='provider_backoff'
		AND retry_at BETWEEN clock_timestamp()+interval '25 seconds' AND clock_timestamp()+interval '31 seconds'`).Scan(&heldUntil); err != nil {
		t.Fatal("preview 429 did not leave the measured durable hold")
	}
	if err := rememberPreviewQuotaHold(ctx, db, 5*time.Second); err != nil {
		t.Fatal("cannot check monotone preview quota hold")
	}
	assert(`SELECT retry_at=$1 AND last_error='provider_backoff' AND NOT held FROM huetix_m0.tron_scan_health`, heldUntil)
	if did, err := NewWorker(db, client()).Step(ctx); did || err != nil || starts != before+2 {
		t.Fatal("fresh financial worker accessed provider during preview-origin durable hold")
	}
	for _, owner := range []tron.Address{a, b} {
		for _, method := range []string{tron.USDT, tron.TRX} {
			if ready, err := Ready(ctx, db, method, owner.Hex, time.Now()); ready || err != nil {
				t.Fatal("TRON issuance was not closed during the shared quota hold")
			}
		}
	}
	assert(`SELECT count(*)=4 AND bool_and(CASE WHEN recipient_hex=$1 THEN head_height=$2 ELSE head_height=$2-1 END)
            FROM huetix_m0.tron_scan_watch`, a.Hex, headNum)
	assert(`SELECT count(*)=1 AND bool_and(tx_id=$1 AND recipient_hex=$2) FROM huetix_m0.tron_inbox`, id, a.Hex)
	t.Log("shared stock preview 429 persisted before financial work; fresh client zero wire attempts; four watches and one verified inbox unchanged")
}
