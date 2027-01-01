package gateway_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

func TestTONCycleReadinessScheduleDisposable(t *testing.T) {
	socket := os.Getenv("HUETIX_TON_CYCLE_SOCKET")
	if socket == "" {
		t.Skip("marked network-none PG18.6 fixture required")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-ton-cycle-") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing unverified socket")
	}
	profile := os.Getenv("HUETIX_TON_CYCLE_PROFILE")
	if profile != "baseline" && profile != "metered-sweep" {
		t.Fatal("explicitly select one isolated TON fixture profile")
	}
	candidate := profile == "metered-sweep"
	sizes := []int{2, 4, 12}
	if candidate {
		sizes = []int{12}
	}
	for _, q := range sizes {
		t.Run(fmt.Sprintf("quiet_%02d", q), func(t *testing.T) {
			t.Parallel()
			ctx, end := context.WithTimeout(t.Context(), 88*time.Second)
			defer end()
			nam := fmt.Sprintf("huetix_ton_cycle_q%02d", q)
			open := func(role string) *sql.DB {
				t.Helper()
				db, e := database.Open(ctx, fmt.Sprintf("host=%s user=%s dbname=%s sslmode=disable", socket, role, nam))
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { _ = db.Close() })
				var ok bool
				e = db.QueryRowContext(ctx,
					"SELECT current_user=$1 AND current_database()=$2 AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006' AND to_regnamespace('huetix_m0') IS NULL AND shobj_description(oid,'pg_database')='huetix-ton-cycle-network-none-v1' FROM pg_database WHERE datname=current_database()", role, nam).Scan(&ok)
				if e != nil || !ok {
					t.Fatalf("unmarked fixture: %v", e)
				}
				return db
			}
			r := "ton_cycle_runtime"
			mg, db := open("ton_cycle_migrate"), open(r)
			steps := gateway.Migrations()
			if e := database.Migrate(ctx, mg, r, steps); e != nil {
				t.Fatal(e)
			}
			if e := database.CheckRuntime(ctx, db, steps); e != nil {
				t.Fatal(e)
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, e := db.ExecContext(ctx, q, args...); e != nil {
					t.Fatal(e)
				}
			}
			owner := func(i int) string { return fmt.Sprintf("0:%064x", i+1) }
			proj := func(i int) string { return fmt.Sprintf("prj_%032x", i+1) }
			for i := 0; i <= q; i++ {
				a, e := tonsource.ParseAddress(owner(i))
				if e != nil {
					t.Fatal(e)
				}
				exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture-owner','fixture-project')", proj(i))
				exec("INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)", owner(i), proj(i), a.Friendly(true))
				exec("UPDATE huetix_m0.projects SET current_ton_owner_raw=$1 WHERE id=$2", owner(i), proj(i))
			}
			b64 := func(n byte) string { var a [32]byte; a[31] = n; return base64.StdEncoding.EncodeToString(a[:]) }
			blockHash := func(seq int64, typ string) string {
				a := sha256.Sum256([]byte(fmt.Sprintf("%s/%d", typ, seq)))
				return base64.StdEncoding.EncodeToString(a[:])
			}
			const memo = "48391726"
			const raw = "1000000000"
			body := cell.BeginCell().MustStoreUInt(0, 32).MustStoreSlice([]byte(memo), uint(len(memo))*8).EndCell()
			bodyDetails := map[string]any{"body": base64.StdEncoding.EncodeToString(body.ToBOC()), "hash": base64.StdEncoding.EncodeToString(body.Hash())}
			// Active account is the last lexical turn, not a special fast path.
			active := owner(q)
			epoch := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Second)
			seq := func(now time.Time) int64 { return 322 + int64(now.Sub(epoch)/time.Second) }
			var arrived atomic.Int64
			var counts [3]atomic.Int64
			var unsupported, rejectBoundary atomic.Int64
			var mu sync.Mutex
			timeByQuiet := make(map[string][]time.Time, q)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				wait := time.NewTimer(25 * time.Millisecond)
				defer wait.Stop()
				select {
				case <-req.Context().Done():
					return
				case <-wait.C:
				}
				query := req.URL.Query()
				now := time.Now()
				out := func(a any) { _ = json.NewEncoder(w).Encode(a) }
				switch req.URL.Path {
				case "/api/v3/masterchainInfo":
					counts[0].Add(1)
					if code := rejectBoundary.Swap(0); code != 0 {
						w.Header().Set("Retry-After", "1")
						http.Error(w, "fixture throttle", int(code))
						return
					}
					n := seq(now)
					out(map[string]any{"last": map[string]any{"global_id": -239, "gen_utime": strconv.FormatInt(epoch.Unix()+n-322, 10), "workchain": -1, "shard": "8000000000000000", "seqno": n, "root_hash": blockHash(n, "root"), "file_hash": blockHash(n, "file")}})
				case "/api/v3/transactions":
					counts[1].Add(1)
					var rows []any = make([]any, 0, 1)
					if ts := arrived.Load(); ts > 0 && query.Get("account") == active {
						rows = append(rows, map[string]any{"account": active, "hash": b64(44), "lt": "1", "prev_trans_lt": "0", "prev_trans_hash": b64(0), "now": ts,
							"mc_block_seqno": seq(time.Unix(ts, 0)), "block_ref": map[string]any{"workchain": 0, "shard": "8000000000000000", "seqno": 1100},
							"emulated": false, "finality": "finalized", "orig_status": "nonexist", "end_status": "uninit",
							"description": map[string]any{"type": "ord", "aborted": true, "destroyed": false, "credit_ph": map[string]any{"credit": "999999000"}, "compute_ph": map[string]any{"skipped": true, "reason": "no_state"}},
							"in_msg":      map[string]any{"hash": b64(74), "source": "-1:" + strings.Repeat("03", 32), "destination": active, "value": raw, "bounce": false, "bounced": false, "message_content": bodyDetails},
							"out_msgs":    []any{}})
					}
					out(map[string]any{"transactions": rows})
				case "/api/v2/getAddressInformation":
					counts[2].Add(1)
					n, e := strconv.ParseInt(query.Get("seqno"), 10, 64)
					if e != nil {
						unsupported.Add(1)
						http.Error(w, "fixture pin", 400)
						return
					}
					acc := query.Get("address")
					if acc != "" && acc != active {
						mu.Lock()
						timeByQuiet[acc] = append(timeByQuiet[acc], time.Now())
						mu.Unlock()
					}
					out(map[string]any{"ok": true, "result": map[string]any{"@type": "raw.fullAccountState", "state": "uninitialized", "balance": "0", "code": "", "data": "", "frozen_hash": "",
						"last_transaction_id": map[string]any{"@type": "internal.transactionId", "lt": "0", "hash": b64(0)},
						"block_id":            map[string]any{"@type": "ton.blockIdExt", "workchain": -1, "shard": "-9223372036854775808", "seqno": n, "root_hash": blockHash(n, "root"), "file_hash": blockHash(n, "file")}}})
				default:
					unsupported.Add(1)
					http.Error(w, "unknown fixture path", 404)
				}
			}))
			defer srv.Close()
			src, e := tonsource.NewClient(tonsource.Config{Endpoint: srv.URL + "/api/v3"})
			if e != nil {
				t.Fatal(e)
			}
			defer src.Close()
			pacer := &tonCyclePacedNative{stock: src}
			var source tonworker.Source = src
			if candidate {
				source = pacer
			}
			scan, e := tonworker.New(db, source)
			if e != nil {
				t.Fatal(e)
			}
			for i := 0; i <= q; i++ {
				if progress, e := scan.Step(ctx); e != nil || !progress || !scan.Ready(owner(i)) {
					t.Fatalf("seed watch %d: %v %v", i, progress, e)
				}
			}
			// Only A has the arriving native transfer; an equal amount cross-project
			// order has its own memo and must stay waiting. Seal at original watch 0.
			issue := func(i int, id, m string) {
				a, e := tonsource.ParseAddress(owner(i))
				if e != nil {
					t.Fatal(e)
				}
				friendly := a.Friendly(true)
				ts := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
				exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile) VALUES($1,1,'https://fixture.example.invalid/receiver','isolated-cycle-signing-key','epusdt-ton-memo-v1')", proj(i))
				exec("INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,ton_payment_uri,ton_start_lt,ton_start_hash) VALUES($1,$2,$1,'ton.gram',1000000000,1,'ton-invoice-exact-v1','fixture',$3,'https://pay.example.invalid/fixture',1,$3,$3::timestamptz+interval '1200 seconds','waiting',$4,$5,$6,1,1,'ton-memo-v1',$7,0,NULL)", id, proj(i), ts, owner(i), friendly, m, "ton://transfer/"+friendly+"?amount="+raw+"&text="+m)
			}
			issue(q, "cycle-active", memo)
			issue(0, "cycle-quiet", "51728436")
			var base [3]int64
			for i := range counts {
				base[i] = counts[i].Load()
			}
			cr, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			sweepError := make(chan error, 1)
			if candidate {
				pacer.enabled = true
			}
			go func() {
				defer close(done)
				if !candidate {
					scan.Run(cr)
					return
				}
				// Test harness only: fixed address set, one stock Step writer. The
				// first turn after one complete (round-robin) sweep becomes due again at
				// 45 seconds. Stop this hypothetical path on any unexpected scan error;
				// handling retries is not a new production scheduler implementation.
				for cr.Err() == nil {
					began := time.Now()
					for i := 0; i <= q; i++ {
						pass, cancel := context.WithTimeout(cr, 12*time.Second)
						_, e := scan.Step(pass)
						cancel()
						if e != nil {
							if cr.Err() == nil {
								sweepError <- e
							}
							return
						}
					}
					sleeper := time.NewTimer(time.Until(began.Add(45 * time.Second)))
					select {
					case <-cr.Done():
						sleeper.Stop()
						return
					case <-sleeper.C:
					}
				}
			}()
			defer func() { stop(); <-done }()
			start := time.Now()
			var released, booked time.Time
			maxStale, maxDurableStale, repeat := 0, 0, 0
			var firstStale time.Duration
			// Ends after the first post-arrival quiet revisit for each cohort rather
			// than extrapolating one short sample from profile names.
			for ticker := time.NewTicker(100 * time.Millisecond); ; {
				var total int
				select {
				case e := <-sweepError:
					ticker.Stop()
					t.Fatal("synthetic metered sweep stopped before next due turn", e)
				case <-ctx.Done():
					ticker.Stop()
					t.Fatal("fixture deadline, no final result")
				case <-ticker.C:
				}
				elapsed := time.Since(start)
				if released.IsZero() && elapsed >= 500*time.Millisecond {
					released = time.Now()
					arrived.Store(released.Unix())
				}
				for i := 0; i < q; i++ {
					if !scan.Ready(owner(i)) {
						total++
					}
				}
				if total > 0 && firstStale == 0 {
					firstStale = elapsed
				}
				maxStale = max(maxStale, total)
				var gap, lt int
				e := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM huetix_m0.ton_watch WHERE account_raw<>$1 AND checked_at < clock_timestamp()-interval '60 seconds' AND receive_ready AND source_state='ready' AND NOT incident),(SELECT last_lt::integer FROM huetix_m0.ton_watch WHERE account_raw=$1)", active).Scan(&gap, &lt)
				if e != nil {
					ticker.Stop()
					t.Fatal(e)
				}
				maxDurableStale = max(maxDurableStale, gap)
				if lt == 1 && booked.IsZero() {
					p, e := settlement.SettleTONNext(ctx, db)
					if e != nil || !p {
						ticker.Stop()
						t.Fatalf("stock settlement: %v %v", p, e)
					}
					booked = time.Now()
				}
				mu.Lock()
				repeat = 0
				for _, visits := range timeByQuiet {
					if len(visits) >= 3 {
						repeat++
					}
				}
				mu.Unlock()
				if !booked.IsZero() && repeat >= min(q, 3) {
					ticker.Stop()
					break
				}
			}
			stop()
			<-done
			if p, e := settlement.SettleTONNext(ctx, db); e != nil || p {
				t.Fatalf("replay charged again: %v %v", p, e)
			}
			var own, foreign string
			var n, out, obs int
			var got []byte
			e = db.QueryRowContext(ctx, "SELECT (SELECT status FROM huetix_m0.orders WHERE trade_id='cycle-active'),(SELECT status FROM huetix_m0.orders WHERE trade_id='cycle-quiet'),(SELECT count(*) FROM huetix_m0.payment_effects),(SELECT count(*) FROM huetix_m0.callback_outbox),(SELECT count(*) FROM huetix_m0.ton_inbox),(SELECT signed_body FROM huetix_m0.callback_outbox)").Scan(&own, &foreign, &n, &out, &obs, &got)
			if e != nil || own != "paid" || foreign != "waiting" || n != 1 || out != 1 || obs != 1 || unsupported.Load() != 0 {
				t.Fatalf("stock booking scoped %s %s %d %d %d unexpected=%d error=%v", own, foreign, n, out, obs, unsupported.Load(), e)
			}
			var wire map[string]any
			if json.Unmarshal(got, &wire) != nil || wire["actual_amount_raw"] != raw || wire["memo"] != memo || wire["signature"] == nil {
				t.Fatal("frozen bytes mismatch")
			}
			maxLoop := time.Duration(0)
			minLoop := time.Hour
			mu.Lock()
			for _, visits := range timeByQuiet {
				if len(visits) < 3 {
					continue
				}
				delta := visits[2].Sub(visits[1])
				maxLoop = max(maxLoop, delta)
				minLoop = min(minLoop, delta)
			}
			mu.Unlock()
			t.Logf("quiet=%d active=1 elapsed=%.3fs quiet_revisit_n=%d min/max=%.3f/%.3fs max_volatile_stale=%d max_durable_stale=%d first_stale=%.3fs release_to_booked=%.3fs source_calls boundary/history/v2=%d/%d/%d observation/effect/frozen=%d/%d/%d foreign=%s",
				q, time.Since(start).Seconds(), repeat, minLoop.Seconds(), maxLoop.Seconds(), maxStale, maxDurableStale, firstStale.Seconds(), booked.Sub(released).Seconds(),
				counts[0].Load()-base[0], counts[1].Load()-base[1], counts[2].Load()-base[2], obs, n, out, foreign)
			if !candidate && q == 12 && (maxStale == 0 || maxDurableStale == 0 || minLoop <= time.Minute) {
				t.Fatal("expected measured scheduling lapse at twelve quiet addresses")
			}
			if (candidate || q < 12) && (maxStale != 0 || maxDurableStale != 0 || maxLoop >= time.Minute) {
				t.Fatal("unexpected stale readiness in successful metered/smaller cohort")
			}
			if candidate {
				for i := 1; i < len(pacer.starts); i++ {
					if dt := pacer.starts[i].Sub(pacer.starts[i-1]); dt < time.Second {
						t.Fatalf("synthetic request ceiling breached: %v", dt)
					}
				}
				calls := int64(0)
				for i := range counts {
					calls += counts[i].Load() - base[i]
				}
				// When the main loop was canceled there may be one held prefix
				// permit not reaching its handler; no request may bypass the gate.
				if calls > int64(len(pacer.starts)) || int64(len(pacer.starts))-calls > 1 {
					t.Fatalf("HTTP wire / pace count mismatch %d/%d", calls, len(pacer.starts))
				}
				for j, code := range []int{429, 503} {
					rejectBoundary.Store(int64(code))
					_, e := scan.Step(ctx)
					var status *tonsource.HTTPError
					if !errors.As(e, &status) || status.Status != code || !status.HasRetryAfter || status.RetryAfter != time.Second {
						t.Fatalf("failed typed throttle: %v", e)
					}
					starts := len(pacer.starts)
					for i := 0; i < 2; i++ {
						_, e = scan.Step(ctx)
						if !errors.Is(e, tonsource.ErrUnavailable) || len(pacer.starts) != starts {
							t.Fatal("new provider start during stock shared throttle")
						}
					}
					for i := 0; i <= q; i++ {
						if scan.Ready(owner(i)) {
							t.Fatal("provider throttle kept stale readiness")
						}
					}
					if j == 0 {
						wait := time.NewTimer(5100 * time.Millisecond)
						select {
						case <-ctx.Done():
							wait.Stop()
							t.Fatal("fixture expired before lawful retry")
						case <-wait.C:
						}
						if _, e = scan.Step(ctx); e != nil || len(pacer.starts) <= starts {
							t.Fatal("no exact fresh retry after real stock cooldown", e)
						}
					}
				}
				if p, e := settlement.SettleTONNext(ctx, db); e != nil || p {
					t.Fatal("throttle/recovery duplicated settlement", e)
				}
				t.Log("measured one-start/s synthetic ceiling; no extra provider wire on shared 429/503; 429 Retry-After floor recovered only through fresh stock proof; two injected faults excluded from earlier healthy statistics")
			}
		})
	}
}

// test-only synthetic provider budget. Exact stock transport/receipt methods
// still run; these chosen native wire fixtures use one HTTP call per method.
type tonCyclePacedNative struct {
	stock   *tonsource.Client
	enabled bool
	next    time.Time
	starts  []time.Time
}

func (p *tonCyclePacedNative) enter(ctx context.Context) error {
	if !p.enabled {
		return nil
	}
	if now := time.Now(); now.Before(p.next) {
		t := time.NewTimer(time.Until(p.next))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	p.starts = append(p.starts, now)
	p.next = now.Add(time.Second)
	return nil
}
func (p *tonCyclePacedNative) Boundary(ctx context.Context) (tonsource.Boundary, error) {
	if e := p.enter(ctx); e != nil {
		return tonsource.Boundary{}, e
	}
	return p.stock.Boundary(ctx)
}
func (p *tonCyclePacedNative) Head(ctx context.Context, a tonsource.Address, b tonsource.Boundary) (tonsource.Transaction, bool, error) {
	if e := p.enter(ctx); e != nil {
		return tonsource.Transaction{}, false, e
	}
	return p.stock.Head(ctx, a, b)
}
func (p *tonCyclePacedNative) Page(ctx context.Context, a tonsource.Address, b tonsource.Boundary, from, to tonsource.Cursor) (tonsource.Page, error) {
	if e := p.enter(ctx); e != nil {
		return tonsource.Page{}, e
	}
	return p.stock.Page(ctx, a, b, from, to)
}
func (p *tonCyclePacedNative) Exact(ctx context.Context, a tonsource.Address, b tonsource.Boundary, at tonsource.Cursor) (tonsource.Transaction, error) {
	if e := p.enter(ctx); e != nil {
		return tonsource.Transaction{}, e
	}
	return p.stock.Exact(ctx, a, b, at)
}
func (p *tonCyclePacedNative) VerifyUninitialized(ctx context.Context, a tonsource.Address, b tonsource.Boundary) (bool, error) {
	if e := p.enter(ctx); e != nil {
		return false, e
	}
	return p.stock.VerifyUninitialized(ctx, a, b)
}

// Counterfactual after the healthy native boundary only. Both policies use
// exactly the same 1 start/s synthetic permit and 25ms call service; no
// native activity, callback, discovery or throughput forecast is modeled here.
func TestTONCycleScheduleSameSyntheticCeiling(t *testing.T) {
	estimate := func(quiet int, sweep bool) (cycle time.Duration, calls int) {
		var now, next time.Duration
		for i := 0; i <= quiet; i++ {
			cost := 3 // boundary, head, verified virgin account
			if i == quiet {
				cost = 2
			} // unchanged active head
			for j := 0; j < cost; j++ {
				now = max(now, next)
				next = now + time.Second
				now += 25 * time.Millisecond
				calls++
			}
			if !sweep {
				now += 5 * time.Second
			} // stock serial no-progress sleep
		}
		if sweep {
			return max(now, 45*time.Second), calls
		}
		return now, calls
	}
	for _, n := range []int{2, 4, 12, 16} {
		old, a := estimate(n, false)
		candidate, b := estimate(n, true)
		if a != n*3+2 || a != b {
			t.Fatal("changed exact native evidence count")
		}
		t.Logf("quiet=%d active=1 same synthetic permitted 1/s, calls/sweep=%d, stock model=%v bounded sweep model=%v", n, a, old, candidate)
		if n == 12 && !(old > time.Minute && candidate < time.Minute) {
			t.Fatal("synthetic comparison has no 12+1 headroom")
		}
	}
	// At 30 synthetic permits per minute, even the ideal zero-I/O sweep
	// could not obtain 38 independent proofs. A real scheduler must not
	// manufacture Ready by stretching the freshness window in that case.
	if _, n := estimate(12, true); n <= 30 {
		t.Fatal("asserted false low-quota readiness")
	}
}
