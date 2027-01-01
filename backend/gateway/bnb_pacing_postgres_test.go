package gateway_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

const localGap = 32
const localBeat = 450 * time.Millisecond
const localRTT = 300 * time.Millisecond

const localRPS = 10
const localWindow = 24 * time.Second

type localCadenceChain struct {
	rtt                         time.Duration
	rps                         int
	rpc                         *joinNativeChain
	mu                          sync.Mutex
	epoch                       time.Time
	logical                     []time.Time
	physical, peak              int
	inject429                   bool
	faultAt                     time.Time
	mainResume                  time.Time
	reserveFull, reserveReceipt int
}
type cadenceRequest struct {
	Method string          `json:"method"`
	Params []any           `json:"params"`
	ID     json.RawMessage `json:"id"`
}

func (c *localCadenceChain) serve(w http.ResponseWriter, r *http.Request, reserve bool) {
	var q cadenceRequest
	if r.Method != "POST" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&q) != nil || len(q.ID) == 0 {
		w.WriteHeader(400)
		return // JSON-RPC arrays are never accepted
	}
	for {
		c.mu.Lock()
		if c.epoch.IsZero() {
			c.mu.Unlock()
			break
		}
		now := time.Now()
		i := 0
		for i < len(c.logical) && now.Sub(c.logical[i]) >= time.Second {
			i++
		}
		rolling := len(c.logical) - i
		if rolling+1 <= c.rps {
			c.logical = append(c.logical, now)
			c.physical++
			c.peak = max(c.peak, rolling+1)
			if reserve {
				if q.Method == "eth_getBlockByNumber" && len(q.Params) == 2 && q.Params[1] == true {
					c.reserveFull++
				}
				if q.Method == "eth_getTransactionReceipt" {
					c.reserveReceipt++
				}
			} else if !c.faultAt.IsZero() && c.mainResume.IsZero() {
				c.mainResume = now
			}
			c.mu.Unlock()
			break
		}
		delay := c.logical[i].Add(time.Second).Sub(now)
		c.mu.Unlock()
		tm := time.NewTimer(delay)
		select {
		case <-tm.C:
		case <-r.Context().Done():
			tm.Stop()
			return
		}
		tm.Stop()
	}
	tm := time.NewTimer(c.rtt)
	defer tm.Stop()
	select {
	case <-tm.C:
	case <-r.Context().Done():
		return
	}
	c.mu.Lock()
	if c.inject429 && !reserve && c.faultAt.IsZero() && q.Method == "eth_getTransactionReceipt" {
		c.faultAt = time.Now()
		c.mu.Unlock()
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if !c.epoch.IsZero() {
		want := uint64(100+localGap) + uint64(time.Since(c.epoch)/localBeat)
		c.rpc.mu.Lock()
		for c.rpc.head < want {
			c.rpc.head++
			h := c.rpc.head
			c.rpc.at[h] = uint64(c.epoch.Add(time.Duration(int64(h)-100-localGap) * localBeat).Unix())
			if h == 111 {
				c.rpc.blocks[h] = []joinNativeTx{{bnbAddr("a"), "0x", 9999, "0x1"}, {bnbAddr("b"), "0x", 9999, "0x1"}}
			}
		}
		c.rpc.mu.Unlock()
	}
	c.mu.Unlock()
	result, e := c.rpc.Call(r.Context(), q.Method, q.Params)
	if e != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
}
func TestLocalBNBBacklogPacingPostgres(t *testing.T) {
	testLocalBNBBacklogPostgres(t, false, localRTT, localRPS, nil)
}

func TestLocalBNBBacklogFailoverPostgres(t *testing.T) {
	testLocalBNBBacklogPostgres(t, true, localRTT, localRPS, nil)
}

// The real server's short Dec-07 read-only preflight had ~92ms p95 and
// paced at eight starts/s. This rounded envelope is a lab scenario,
// not a guarantee that the public provider offers sustained entitlement.
func TestLocalBNBBacklogEgressEnvelopePostgres(t *testing.T) {
	testLocalBNBBacklogPostgres(t, true, 100*time.Millisecond, 8, nil)
}

type missingBNBReceipt struct {
	*joinNativeChain
}

// Hold the oldest full block until a later height has been read for the
// original roster. Register a real second watch before that prefix can land.
type changingBNBRoster struct {
	*joinNativeChain
	later    chan struct{}
	register func(context.Context) error
}

func (c changingBNBRoster) Call(ctx context.Context, method string, args []any) (json.RawMessage, error) {
	out, err := c.joinNativeChain.Call(ctx, method, args)
	if err != nil || method != "eth_getBlockByNumber" || args[1] != true {
		return out, err
	}
	switch args[0] {
	case bnbQty(160):
		close(c.later)
	case bnbQty(157):
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.later:
		}
		if err := c.register(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c missingBNBReceipt) Call(ctx context.Context, method string, args []any) (json.RawMessage, error) {
	if method == "eth_getTransactionReceipt" {
		return nil, bnbsource.ErrUnavailable
	}
	return c.joinNativeChain.Call(ctx, method, args)
}

func TestWorkspaceBNBWindowRecoveryPostgres(t *testing.T) {
	testLocalBNBBacklogPostgres(t, false, 0, localRPS, func(ctx context.Context, db *sql.DB, chain *joinNativeChain) {
		for h := 101; h <= 156; h++ {
			if h == 149 {
				chain.next(joinNativeTx{bnbAddr("a"), "0x", 9999, "0x1"})
			} else {
				chain.next()
			}
		}
		start := func(rpc bnbsource.RPC) *gateway.BNBObservationWorker {
			t.Helper()
			w, err := gateway.NewWorkspaceBNBObserverForTest(db, bnbsource.NewSharedGrossDirectVerifier(rpc))
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Prepare(ctx); err != nil {
				t.Fatal(err)
			}
			return w
		}
		w := start(missingBNBReceipt{chain})
		n, pause, err := w.StepAndPauseForTest(ctx)
		if n != 46 || err != nil || pause < 100*time.Millisecond || pause > time.Second {
			t.Fatalf("expected a 46-block prefix and a bounded pause, got %d %s %v", n, pause, err)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(pause):
		}
		if n, err := w.Step(ctx); n != 2 || !errors.Is(err, bnbsource.ErrUnavailable) {
			t.Fatalf("missing receipt must stop before block 149, got %d %v", n, err)
		}
		const state = `SELECT height::text || ':' || (SELECT count(*) FROM huetix_m0.bnb_observations)
			FROM huetix_m0.bnb_scan_state WHERE NOT probe_checking AND held_hash IS NULL`
		bnbJoinEqual(t, ctx, db, "148:0", state)
		if n, err := start(chain).Step(ctx); n != 8 || err != nil {
			t.Fatalf("expected restart at 149 and completion through 156, got %d %v", n, err)
		}
		bnbJoinEqual(t, ctx, db, "156:1", state)
		bnbJoinEqual(t, ctx, db, "149", "SELECT block_height::text FROM huetix_m0.bnb_observations")

		const second = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		addr := bnbAddr("b")
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,'cadence-fixture','second')`, second)
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, addr, second)
		chain.next(joinNativeTx{addr, "0x", 22001, "0x1"})
		chain.next(joinNativeTx{bnbAddr("a"), "0x", 22002, "0x1"})
		chain.next()
		chain.next()
		change := changingBNBRoster{chain, make(chan struct{}), func(ctx context.Context) error {
			_, err := (bnbstore.Store{DB: db}).Register(ctx, second, addr)
			return err
		}}
		if n, err := start(change).Step(ctx); n != 0 || !errors.Is(err, bnbstore.ErrStale) {
			t.Fatalf("old generation escaped: %d %v", n, err)
		}
		bnbJoinEqual(t, ctx, db, "156:1", state)
		bnbJoinEqual(t, ctx, db, "157", `SELECT start_height::text FROM huetix_m0.bnb_watch WHERE recipient=$1`, addr)
		if n, err := start(chain).Step(ctx); n != 4 || err != nil {
			t.Fatalf("new roster did not recover full prefix: %d %v", n, err)
		}
		bnbJoinEqual(t, ctx, db, "160:3", state)
		bnbJoinEqual(t, ctx, db, second, `SELECT project_id FROM huetix_m0.bnb_observations WHERE block_height=157`)
	})
}

func testLocalBNBBacklogPostgres(t *testing.T, failover bool, rtt time.Duration, rps int, recovery func(context.Context, *sql.DB, *joinNativeChain)) {
	socket := os.Getenv("HUETIX_BNB_CADENCE_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked network-isolated PostgreSQL 18.6 or 18.7 fixture")
	}
	clean, e := filepath.EvalSymlinks(socket)
	if e != nil || clean != socket || !filepath.IsAbs(socket) || strings.ContainsAny(socket, " \\':=\n\r\t") || filepath.Base(socket) != "socket" || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-bnb-cadence7.") {
		t.Fatal("unmarked fixture socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 85*time.Second)
	defer cancel()
	var active atomic.Pointer[localCadenceChain]
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { active.Load().serve(w, r, false) }))
	defer tls.Close()
	backupTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { active.Load().serve(w, r, true) }))
	defer backupTLS.Close()
	ca := filepath.Join(t.TempDir(), "fixture.pem")
	pins := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate().Raw})
	pins = append(pins, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: backupTLS.Certificate().Raw})...)
	if e = os.WriteFile(ca, pins, 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("SSL_CERT_FILE", ca)
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const cb = "https://synthetic-cadence.example.org/callback"
	const key = "synthetic-cadence-signing-key"
	open := func(name, role string) *sql.DB {
		db, e := database.Open(ctx, fmt.Sprintf("host=%s port=5432 dbname=%s user=%s sslmode=disable", socket, name, role))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Close() })
		bnbJoinEqual(t, ctx, db, fmt.Sprintf("%s:%s:huetix-test:bnb-cadence7:true:true", role, name),
			`SELECT current_user||':'||current_database()||':'||shobj_description(oid,'pg_database')||':'||(current_setting('server_version_num') IN ('180006','180007'))::text||':'||(inet_server_addr() IS NULL)::text FROM pg_database WHERE datname=current_database()`)
		return db
	}
	run := func(name string, adaptive bool) uint64 {
		const width = 8
		const fixturePause = time.Second
		mig := open(name, "cadence_migrate")
		db := open(name, "cadence_runtime")
		bnbJoinEqual(t, ctx, mig, "true", `SELECT (to_regnamespace('huetix_m0') IS NULL)::text`)
		ms := gateway.RuntimeMigrations(true, true)
		if e := database.Migrate(ctx, mig, "cadence_runtime", ms); e != nil {
			t.Fatal(e)
		}
		if e := database.CheckRuntime(ctx, db, ms); e != nil {
			t.Fatal(e)
		}
		addr := bnbAddr("a")
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,'cadence-fixture','synthetic only')`, project)
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, addr, project)
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,1,$2,$3)`, project, cb, key)
		bnbJoinExec(t, ctx, db, `UPDATE huetix_m0.projects SET current_address=$1,callback_version=1 WHERE id=$2`, addr, project)
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES ($1,100,$2,true)`, addr, bnbWorkerHash(100))
		chain := &localCadenceChain{rtt: rtt, rps: rps, rpc: &joinNativeChain{head: 100, at: map[uint64]uint64{100: uint64(time.Now().Add(-16 * time.Second).Unix())}, blocks: map[uint64][]joinNativeTx{}}}
		chain.inject429 = failover
		active.Store(chain)
		src, e := bnbsource.NewPacedGrossDirectClient(tls.URL, addr, rps)
		if e != nil {
			t.Fatal(e)
		}
		h, e := src.Bound(ctx)
		if e != nil {
			t.Fatal("stock TLS boundary", e)
		}
		proof, e := src.CheckGrossDirectRecipient(ctx, h, addr)
		if e != nil {
			t.Fatal("stock TLS recipient", e)
		}
		st := bnbstore.Store{DB: db}
		p := bnbstore.GrossPilot{Project: project, Recipient: addr, Destination: cb, CallbackVersion: 1, KeyDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(key))), SourceDigest: strings.Repeat("7", 64)}
		if e = st.AdmitGrossPilot(ctx, p, src, proof); e != nil {
			t.Fatal("gross admission", e)
		}
		if recovery != nil {
			recovery(ctx, db, chain.rpc)
			return 0
		}
		options := gateway.BNBObservationConfig{Enabled: true, MaxBlocks: width, MinPoll: fixturePause, ParallelCatchup: true}
		if failover {
			options.Reserve, e = bnbsource.NewPacedGrossDirectClient(backupTLS.URL, addr, rps)
			if e != nil {
				t.Fatal(e)
			}
		}
		worker, e := gateway.NewBNBObservationWorker(db, src, options)
		if e != nil {
			t.Fatal(e)
		}
		if e = worker.Prepare(ctx); e != nil {
			t.Fatal(e)
		}
		chain.mu.Lock()
		chain.epoch = time.Now()
		epoch := chain.epoch
		chain.mu.Unlock()
		duration := localWindow
		if failover {
			duration = 36 * time.Second
		}
		window, stop := context.WithDeadline(ctx, epoch.Add(duration))
		defer stop()
		var done uint64
		polls, faults := 0, 0
		var reserveCommitted, primaryCommitted uint64
		var reserveTipStart, reserveTipEnd time.Time
		for window.Err() == nil {
			polls++
			chain.mu.Lock()
			fullBefore := chain.reserveFull
			chain.mu.Unlock()
			n, nextPause, e := worker.StepAndPauseForTest(window)
			done += n
			chain.mu.Lock()
			fullAfter, resume := chain.reserveFull, chain.mainResume
			chain.mu.Unlock()
			if fullAfter > fullBefore && n > 0 {
				reserveCommitted += n
				if reserveTipStart.IsZero() {
					reserveTipStart = time.Now()
				}
				reserveTipEnd = time.Now()
			} else if !resume.IsZero() && n > 0 {
				primaryCommitted += n
			}
			if e != nil && window.Err() == nil {
				if faults == 0 && failover && errors.Is(e, bnbsource.ErrRateLimited) {
					faults++
				} else {
					t.Fatal("unexpected observation failure", e)
				}
			}
			if window.Err() != nil {
				break
			}
			if _, e := st.Snapshot(ctx); e != nil {
				t.Fatal(e)
			}
			if !adaptive {
				nextPause = fixturePause
			}
			wait := time.NewTimer(nextPause)
			select {
			case <-wait.C:
			case <-window.Done():
			}
			wait.Stop()
		}
		s, e := st.Snapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if s.Anchor.Height != 100+done || s.Anchor.Hash != bnbWorkerHash(s.Anchor.Height) || s.Held || len(s.Watches) != 1 {
			t.Fatal("durable frontier not canonical contiguous")
		}
		bnbJoinEqual(t, ctx, db, "1:1:0:0", `SELECT (SELECT count(*) FROM huetix_m0.bnb_observations WHERE project_id=$1 AND recipient=$2 AND tx_hash=$3)||':'||
		 (SELECT count(*) FROM huetix_m0.bnb_observations)||':'||(SELECT count(*) FROM huetix_m0.payment_effects)||':'||(SELECT count(*) FROM huetix_m0.callback_outbox)`, project, addr, bnbTx(111, 0))
		chain.mu.Lock()
		physical, logical, peak := chain.physical, len(chain.logical), chain.peak
		chain.mu.Unlock()
		if peak > rps || physical != logical {
			t.Fatalf("stock cap/transport mis-accounting: physical=%d logical=%d peak=%d", physical, logical, peak)
		}
		tipAdvance := uint64(duration / localBeat)
		t.Logf("adaptive=%v width=%d base_pause=%s RTT=%s capped_rps=%d window=%s polls=%d contiguous=%d tip_advanced=%d lag_start=%d lag_end=%d physical=%d logical=%d max_weighted_rolling1s=%d observations=1 settlement=NOT_RUN", adaptive, width, fixturePause, rtt, rps, duration, polls, done, tipAdvance, localGap, uint64(localGap)+tipAdvance-done, physical, logical, peak)
		if failover {
			chain.mu.Lock()
			fault, resume, receipts := chain.faultAt, chain.mainResume, chain.reserveReceipt
			chain.mu.Unlock()
			if faults != 1 || receipts != 1 || fault.IsZero() || resume.IsZero() || resume.Sub(fault) < 12*time.Second ||
				reserveCommitted == 0 || primaryCommitted == 0 || reserveTipEnd.IsZero() {
				t.Fatalf("no verified failover/failback: faults=%d receipts=%d reserve=%d primary=%d cooldown=%v", faults, receipts, reserveCommitted, primaryCommitted, resume.Sub(fault))
			}
			t.Logf("actual HTTP429 only once; reserve committed=%d, primary same-process failback committed=%d; reserve span between first/last successful passes=%v; first primary wire after 429=%v; verified reserve receipts=%d", reserveCommitted, primaryCommitted, reserveTipEnd.Sub(reserveTipStart).Round(time.Millisecond), resume.Sub(fault).Round(time.Millisecond), receipts)
		}
		return done
	}
	if failover || recovery != nil {
		run("cadence8", true)
		return
	}
	a := run("cadence4", false)
	b := run("cadence8", true)
	if a == 0 || b <= a {
		t.Fatalf("fixed/adaptive pacing baseline did not improve: fixed=%d adaptive=%d", a, b)
	}
}
