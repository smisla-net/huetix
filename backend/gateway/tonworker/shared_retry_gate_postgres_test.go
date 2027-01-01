package tonworker_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
)

const retryFixtureMarker = "huetix-test:ton-pilot"

func retryFixtureDB(t *testing.T, ctx context.Context, label, role string) *sql.DB {
	t.Helper()
	s := os.Getenv("HUETIX_TON_PILOT_" + label + "_DSN")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "postgresql" || u.Host != "127.0.0.1:5432" ||
		u.Path != "/simple_joined" || u.User == nil || u.User.String() != role ||
		u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("refusing non-fixture PostgreSQL DSN")
	}
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatal("open disposable fixture", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var ok bool
	err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()='simple_joined'
		AND inet_server_addr()='127.0.0.1'::inet AND current_setting('server_version_num')='180006'
		AND shobj_description(oid,'pg_database')=$2 FROM pg_database WHERE datname=current_database()`, role, retryFixtureMarker).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("unmarked PostgreSQL fixture", err)
	}
	return db
}

type retryFixtureResponse struct {
	path   string
	status int
	after  string
}

type retryFixtureWire struct {
	mu       sync.Mutex
	calls    []string
	fault    retryFixtureResponse
	wrongPin bool
}

func (f *retryFixtureWire) set(fault retryFixtureResponse, wrongPin bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fault, f.wrongPin = fault, wrongPin
}
func (f *retryFixtureWire) starts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func retryHash(label string) string {
	sum := sha256.Sum256([]byte(label))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func (f *retryFixtureWire) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.URL.Path) // actual TLS handler entries, including rejected requests
	fault, wrongPin := f.fault, f.wrongPin
	f.mu.Unlock()
	if r.URL.Path == fault.path && fault.status != 0 {
		if fault.after != "" {
			w.Header().Set("Retry-After", fault.after)
		}
		http.Error(w, "fixture failure", fault.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	root, file := retryHash("TON retry fixture root"), retryHash("TON retry fixture file")
	var answer any
	switch r.URL.Path {
	case "/api/v3/masterchainInfo":
		answer = map[string]any{"last": map[string]any{
			"global_id": -239, "gen_utime": strconv.FormatInt(time.Now().Unix(), 10),
			"workchain": -1, "shard": "8000000000000000", "seqno": 401, "root_hash": root, "file_hash": file,
		}}
	case "/api/v3/transactions":
		answer = map[string]any{"transactions": []any{}}
	case "/api/v2/getAddressInformation":
		if r.URL.Query().Get("seqno") != "401" {
			http.Error(w, "fixture expected a pinned account request", http.StatusBadRequest)
			return
		}
		if wrongPin {
			root = retryHash("TON retry fixture other root")
		}
		answer = map[string]any{"ok": true, "result": map[string]any{
			"@type": "raw.fullAccountState", "state": "uninitialized", "balance": "0",
			"code": "", "data": "", "frozen_hash": "",
			"last_transaction_id": map[string]any{"@type": "internal.transactionId", "lt": "0",
				"hash": base64.StdEncoding.EncodeToString(make([]byte, 32))},
			"block_id": map[string]any{"@type": "ton.blockIdExt", "workchain": -1, "shard": "-9223372036854775808",
				"seqno": 401, "root_hash": root, "file_hash": file},
		}}
	default:
		http.Error(w, "fixture path not available", http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func TestTONSharedRetryGateDisposablePostgres(t *testing.T) {
	if os.Getenv("HUETIX_TON_PILOT_MIGRATION_DSN") == "" && os.Getenv("HUETIX_TON_PILOT_RUNTIME_DSN") == "" {
		t.Skip("requires marked isolated TON PostgreSQL 18.6")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	mig := retryFixtureDB(t, ctx, "MIGRATION", "ton_pilot_migration")
	db := retryFixtureDB(t, ctx, "RUNTIME", "ton_pilot_runtime")
	var virgin bool
	if err := mig.QueryRowContext(ctx, `SELECT to_regnamespace('huetix_m0') IS NULL`).Scan(&virgin); err != nil || !virgin {
		t.Fatal("requires a virgin fixture schema", err)
	}
	steps := gateway.Migrations()
	if err := database.Migrate(ctx, mig, "ton_pilot_runtime", steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(t *testing.T, db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const account = "0:1111111111111111111111111111111111111111111111111111111111111111"
	const wallet = "0:2222222222222222222222222222222222222222222222222222222222222222"
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	a, err := tonsource.ParseAddress(account)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture-owner','fixture-project')`, project)
	exec(t, db, `INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)`, account, project, a.Friendly(true))
	exec(t, db, `UPDATE huetix_m0.projects SET current_ton_owner_raw=$1 WHERE id=$2`, account, project)

	oldWire, rotationWire, otherWire := &retryFixtureWire{}, &retryFixtureWire{}, &retryFixtureWire{}
	var servers []*httptest.Server
	for _, wire := range []*retryFixtureWire{oldWire, rotationWire, otherWire} {
		s := httptest.NewTLSServer(wire)
		t.Cleanup(s.Close)
		if len(servers) > 0 && (s.URL == servers[0].URL || !bytes.Equal(s.Certificate().Raw, servers[0].Certificate().Raw)) {
			t.Fatal("expected distinct local listeners under a single fixture TLS root")
		}
		servers = append(servers, s)
	}
	cert := filepath.Join(t.TempDir(), "ton-loopback-root.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: servers[0].Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", cert)

	newWorker := func(t *testing.T, s *httptest.Server, discovery bool, scope *tonworker.FixtureTONSharedRetry) *tonworker.Worker {
		t.Helper()
		src, err := tonsource.NewClient(tonsource.Config{Endpoint: s.URL + "/api/v3", Timeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(src.Close)
		var w *tonworker.Worker
		if scope == nil {
			w, err = tonworker.New(db, src)
		} else {
			w, err = tonworker.NewFixtureTONSharedRetryWorker(db, src, scope)
		}
		if err != nil {
			t.Fatal(err)
		}
		if discovery {
			if err := w.EnableUSDTDiscovery(); err != nil {
				t.Fatal(err)
			}
		}
		return w
	}
	gate := func(i int) *tonworker.FixtureTONSharedRetry {
		return &tonworker.FixtureTONSharedRetry{DB: db, Scope: fmt.Sprintf("4900f745-0667-4573-83b3-%012x", i)}
	}
	checkRoute := func(t *testing.T, wire *retryFixtureWire, at int, want ...string) {
		t.Helper()
		starts := wire.starts()
		if !slices.Equal(starts[at:], want) {
			t.Fatalf("physical starts: %v, want %v", starts[at:], want)
		}
	}
	const boundary, head, accountInfo, getter = "/api/v3/masterchainInfo", "/api/v3/transactions", "/api/v2/getAddressInformation", "/api/v2/runGetMethod"
	// The regular constructor works before a fixture storage table even
	// exists, on both provider paths. Local backoff still applies.
	unset := newWorker(t, servers[0], true, nil)
	if n, err := unset.Step(ctx); !n || err != nil || !unset.Ready(account) {
		t.Fatal("unset worker changed native qualification", n, err)
	}
	checkRoute(t, oldWire, 0, boundary, head, accountInfo)
	t.Run("guarded refresh no-op does not publish readiness", func(t *testing.T) {
		var prior, after time.Time
		var cursor, afterCursor string
		var mc int64
		const snapshot = `SELECT checked_at, last_lt::text || ':' || coalesce(encode(last_hash,'hex'),''),
			mc_seqno FROM huetix_m0.ton_watch WHERE network='ton-mainnet' AND account_raw=$1`
		if err := db.QueryRowContext(ctx, snapshot, account).Scan(&prior, &cursor, &mc); err != nil || mc != 401 {
			t.Fatalf("fixture watch preimage: mc=%d, err=%v", mc, err)
		}
		const back = `UPDATE huetix_m0.ton_watch SET mc_seqno=401 WHERE network='ton-mainnet' AND account_raw=$1`
		defer exec(t, db, back, account)

		// The empty account proof arrives after Step read the watch, but
		// another writer has already advanced that watch beyond this pin.
		var once sync.Once
		won := make(chan error, 1)
		wire := &retryFixtureWire{}
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == accountInfo {
				once.Do(func() {
					result, err := db.ExecContext(r.Context(), `UPDATE huetix_m0.ton_watch SET mc_seqno=402
						WHERE network='ton-mainnet' AND account_raw=$1 AND mc_seqno=401`, account)
					if err == nil {
						var rows int64
						rows, err = result.RowsAffected()
						if err == nil && rows != 1 {
							err = fmt.Errorf("competing watch update matched %d rows", rows)
						}
					}
					won <- err
				})
			}
			wire.ServeHTTP(w, r)
		}))
		defer server.Close()
		worker := newWorker(t, server, false, nil)
		advanced, err := worker.Step(ctx)
		select {
		case e := <-won:
			if e != nil {
				t.Fatal("did not establish competing watch update", e)
			}
		default:
			t.Fatal("the provider did not reach the account proof")
		}
		if err != nil || advanced || worker.Ready(account) {
			t.Fatalf("a no-op refresh published readiness: advanced=%t ready=%t err=%v", advanced, worker.Ready(account), err)
		}
		if err := db.QueryRowContext(ctx, snapshot, account).Scan(&after, &afterCursor, &mc); err != nil ||
			mc != 402 || !after.Equal(prior) || afterCursor != cursor {
			t.Fatalf("a no-op refresh changed the persisted watch: mc=%d, err=%v", mc, err)
		}
		exec(t, db, back, account)
		if advanced, err := worker.Step(ctx); err != nil || advanced || !worker.Ready(account) {
			t.Fatalf("a committed refresh no longer publishes readiness: advanced=%t err=%v", advanced, err)
		}
	})
	oldWire.set(retryFixtureResponse{boundary, 503, "0"}, false)
	fault := tonworker.FixtureTONDiscoveryStep(ctx, unset)
	var typed *tonsource.HTTPError
	if !errors.As(fault, &typed) || typed.Status != 503 || unset.Ready(account) ||
		errors.Is(fault, tonworker.FixtureSharedRetryWriteUnknown) {
		t.Fatalf("unset discovery changed shared stock behavior: %v", fault)
	}
	if _, err := unset.Step(ctx); !errors.Is(err, tonsource.ErrUnavailable) {
		t.Fatalf("unset Step ignored local hold: %v", err)
	}
	checkRoute(t, oldWire, 3, boundary)
	t.Log("unset Worker: native proof and typed discovery 503 work without a storage table; local hold prevents extra I/O")

	// This relation is provisioned by the marked fixture, not a stock migration.
	exec(t, mig, `CREATE TABLE huetix_m0.ton_fixture_shared_retry(scope_id uuid PRIMARY KEY,not_before timestamptz NOT NULL);
		GRANT SELECT,INSERT,UPDATE(not_before) ON huetix_m0.ton_fixture_shared_retry TO ton_pilot_runtime`)
	shared := gate(1)
	primary := newWorker(t, servers[0], false, shared)
	oldWire.set(retryFixtureResponse{boundary, 429, "12"}, false)
	_, fault = primary.Step(ctx)
	if !errors.As(fault, &typed) || typed.Status != 429 || !typed.HasRetryAfter || typed.RetryAfter != 12*time.Second ||
		errors.Is(fault, tonworker.FixtureSharedRetryWriteUnknown) || primary.Ready(account) || shared.Reads != 1 || shared.Writes != 1 {
		t.Fatalf("stock shared 429 did not learn exact hold: %v", fault)
	}
	checkRoute(t, oldWire, 4, boundary)
	left, found, err := shared.Remaining(ctx)
	if err != nil || !found || left < 10*time.Second || left > 12*time.Second {
		t.Fatalf("saved 12 s deadline missing: %v %t %v", left, found, err)
	}
	var deadline time.Time
	if err := db.QueryRowContext(ctx, `SELECT not_before FROM huetix_m0.ton_fixture_shared_retry WHERE scope_id=$1::uuid`, shared.Scope).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	if smaller, err := shared.Extend(ctx, time.Second); err != nil || !smaller.Equal(deadline) {
		t.Fatalf("shorter attempted observation shortened known deadline: %v", err)
	}
	// A later observation may still extend this bound, tested in another
	// local scope so A keeps its original wire-derived deadline.
	otherGate := gate(30)
	first, err := otherGate.Extend(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if newer, err := otherGate.Extend(ctx, 2*time.Second); err != nil || !newer.After(first) {
		t.Fatalf("longer new observation did not extend its scope: %v", err)
	}

	readsBefore := shared.Reads
	rotated := newWorker(t, servers[1], true, shared)
	if shared.Reads != readsBefore {
		t.Fatal("constructor performed provider-gate I/O before admission")
	}
	assertRotationBlocked := func() {
		t.Helper()
		if _, e := rotated.Step(ctx); !errors.Is(e, tonsource.ErrUnavailable) || rotated.Ready(account) {
			t.Fatalf("rotated source bypassed its shared gate: %v", e)
		}
		if e := tonworker.FixtureTONDiscoveryStep(ctx, rotated); e != nil {
			t.Fatalf("held discovery did not short-circuit: %v", e)
		}
		checkRoute(t, rotationWire, 0)
	}
	assertRotationBlocked()
	left, found, err = shared.Remaining(ctx)
	if err != nil || !found || left < 9*time.Second || shared.Reads != readsBefore+1 {
		t.Fatalf("same-budget lazy restore did not load the remaining hold: %v %t %v", left, found, err)
	}
	restoredUntil := time.Now().Add(left)

	independent := gate(2)
	peer := newWorker(t, servers[2], false, independent)
	if left, found, err := independent.Remaining(ctx); err != nil || found || left != 0 {
		t.Fatalf("disjoint explicitly assigned budget inherited A: %v %t %v", left, found, err)
	}
	otherWire.set(retryFixtureResponse{}, true)
	if _, err := peer.Step(ctx); !errors.Is(err, tonsource.ErrUnfinalized) || peer.Ready(account) {
		t.Fatalf("independence bypassed stock wrong-root proof: %v", err)
	}
	checkRoute(t, otherWire, 0, boundary, head, accountInfo)
	otherWire.set(retryFixtureResponse{}, false)
	if _, err := peer.Step(ctx); err != nil || !peer.Ready(account) {
		t.Fatalf("independent mock budget did not qualify through stock Step: %v", err)
	}
	checkRoute(t, otherWire, 3, boundary, head, accountInfo)
	if independent.Reads != 2 || independent.Writes != 0 {
		t.Fatalf("independent gate did not consult only its own scope: %d/%d", independent.Reads, independent.Writes)
	}
	// The same worker had process Ready after real canonical TLS. An unknown
	// scope on its next admission must clear Ready without persisting a chain
	// error or emitting another external request.
	independent.ReadFails = true
	if _, err := peer.Step(ctx); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) ||
		peer.Ready(account) || independent.Reads != 3 {
		t.Fatalf("warm unknown scope kept process readiness or skipped authority read: %v", err)
	}
	checkRoute(t, otherWire, 6)
	var persistedReady bool
	if err := db.QueryRowContext(ctx, `SELECT receive_ready AND source_state='ready'
		FROM huetix_m0.ton_watch WHERE account_raw=$1`, account).Scan(&persistedReady); err != nil || !persistedReady {
		t.Fatalf("admission refusal rewrote durable watch readiness: %v", err)
	}
	independent.ReadFails = false
	if time.Until(restoredUntil) < 2*time.Second {
		t.Fatal("independent qualification did not occur measurably inside A's deadline")
	}
	assertRotationBlocked()

	timer := time.NewTimer(time.Until(restoredUntil.Add(100 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if left, found, err := shared.Remaining(ctx); err != nil || !found || left != 0 {
		t.Fatalf("expired record did not remain inert: %v %t %v", left, found, err)
	}
	shared.ReadFails = true
	if _, err := rotated.Step(ctx); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) || shared.Reads != readsBefore+2 {
		t.Fatalf("loaded hold expired without a new authority read: %v", err)
	}
	checkRoute(t, rotationWire, 0)
	shared.ReadFails = false
	if _, err := rotated.Step(ctx); err != nil || !rotated.Ready(account) {
		t.Fatalf("after expiry, same budget requalifies only with fresh canonical proof: %v", err)
	}
	checkRoute(t, rotationWire, 0, boundary, head, accountInfo)
	t.Log("old A one stock 429; new TLS listener sharing A: 0 physical starts before restored deadline; B canonical negative and positive during A hold; A resumes via fresh proof; monotone PG deadline")

	type failure struct {
		name, path, header string
		status             int
		discovery, stored  bool
	}
	// Only a real stock HTTP error with an exact shared timer transition
	// can reach the fixture store.
	for i, tc := range []failure{
		{"shared discovery 503 floors explicit zero", boundary, "0", 503, true, true},
		{"shared 429 without hint", boundary, "", 429, false, false},
		{"shared 503 with malformed hint", boundary, "not-a-time", 503, false, false},
		{"not a throttle despite a valid header", boundary, "8", 500, false, false},
		{"discovery getter only", getter, "8", 429, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			otherWire.set(retryFixtureResponse{tc.path, tc.status, tc.header}, false)
			off := len(otherWire.starts())
			g := gate(i + 3)
			worker := newWorker(t, servers[2], tc.discovery, g)
			var failure error
			if tc.discovery {
				failure = tonworker.FixtureTONDiscoveryStep(ctx, worker)
			} else {
				_, failure = worker.Step(ctx)
			}
			var got *tonsource.HTTPError
			if !errors.As(failure, &got) || got.Status != tc.status || errors.Is(failure, tonworker.FixtureSharedRetryWriteUnknown) {
				t.Fatalf("wrong stock HTTP result: %v", failure)
			}
			wantWrites := 0
			if tc.stored {
				wantWrites = 1
			}
			if g.Reads != 1 || g.Writes != wantWrites {
				t.Fatalf("wrong store interactions: reads=%d, writes=%d", g.Reads, g.Writes)
			}
			wantCalls := []string{boundary}
			if tc.path == getter {
				wantCalls = append(wantCalls, getter)
			}
			checkRoute(t, otherWire, off, wantCalls...)
			if left, ok, err := g.Remaining(ctx); err != nil || ok != tc.stored || tc.stored && (left < 4*time.Second || left > 5*time.Second) {
				t.Fatalf("wrong stored classification / stock five-second floor: %v %t %v", left, ok, err)
			}
		})
	}
	t.Run("unknown initial read blocks both routes then retries", func(t *testing.T) {
		g := gate(12)
		g.ReadFails = true
		otherWire.set(retryFixtureResponse{}, false)
		w := newWorker(t, servers[2], true, g)
		off := len(otherWire.starts())
		if _, err := w.Step(ctx); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) || w.Ready(account) {
			t.Fatalf("unknown initial read allowed Step or readiness: %v", err)
		}
		if err := tonworker.FixtureTONDiscoveryStep(ctx, w); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) {
			t.Fatalf("unknown initial read allowed discovery: %v", err)
		}
		checkRoute(t, otherWire, off)
		if g.Reads != 2 || g.Writes != 0 {
			t.Fatalf("unknown initial read was cached as success: %d/%d", g.Reads, g.Writes)
		}
		g.ReadFails = false
		if _, err := w.Step(ctx); err != nil || !w.Ready(account) {
			t.Fatalf("known empty read did not allow fresh canonical proof: %v", err)
		}
		checkRoute(t, otherWire, off, boundary, head, accountInfo)
	})

	t.Run("write uncertainty preserves local hold", func(t *testing.T) {
		for i, ackLost := range []bool{false, true} {
			g := gate(13 + i)
			otherWire.set(retryFixtureResponse{}, false)
			w := newWorker(t, servers[2], true, g)
			if _, err := w.Step(ctx); err != nil || !w.Ready(account) {
				t.Fatalf("did not qualify before write fault: %v", err)
			}
			g.WriteFails, g.LoseWriteAck = !ackLost, ackLost
			otherWire.set(retryFixtureResponse{boundary, 429, "0"}, false)
			off := len(otherWire.starts())
			_, err := w.Step(ctx)
			var httpErr *tonsource.HTTPError
			if !errors.As(err, &httpErr) || httpErr.Status != 429 ||
				!errors.Is(err, tonworker.FixtureSharedRetryWriteUnknown) || w.Ready(account) {
				t.Fatalf("write ambiguity should preserve and accompany the typed source fault: %v", err)
			}
			if _, err := w.Step(ctx); !errors.Is(err, tonsource.ErrUnavailable) {
				t.Fatalf("unconfirmed write erased the local hold: %v", err)
			}
			if err := tonworker.FixtureTONDiscoveryStep(ctx, w); err != nil {
				t.Fatalf("held discovery should do nothing: %v", err)
			}
			checkRoute(t, otherWire, off, boundary)
			if _, found, err := g.Remaining(ctx); err != nil || found != ackLost || g.Reads != 2 || g.Writes != 1 {
				t.Fatalf("unexpected persistence or duplicate writes: found=%t R/W=%d/%d err=%v", found, g.Reads, g.Writes, err)
			}
			if ackLost {
				fresh := newWorker(t, servers[1], true, g)
				off := len(rotationWire.starts())
				if _, err := fresh.Step(ctx); !errors.Is(err, tonsource.ErrUnavailable) ||
					tonworker.FixtureTONDiscoveryStep(ctx, fresh) != nil || fresh.Ready(account) {
					t.Fatalf("new worker did not read the actually committed deadline: %v", err)
				}
				checkRoute(t, rotationWire, off)
				continue
			}
			// A durable deadline wasn't written; nothing is promised for a
			// replacement. This still-running worker must re-read at expiry.
			timer := time.NewTimer(5100 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				t.Fatal(ctx.Err())
			}
			otherWire.set(retryFixtureResponse{}, false)
			g.ReadFails = true
			if _, err := w.Step(ctx); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) ||
				!errors.Is(tonworker.FixtureTONDiscoveryStep(ctx, w), tonworker.FixtureSharedRetryReadUnknown) {
				t.Fatalf("did not recheck unknown storage before later provider I/O: %v", err)
			}
			checkRoute(t, otherWire, off, boundary)
			g.ReadFails = false
			if _, err := w.Step(ctx); err != nil || !w.Ready(account) {
				t.Fatalf("did not qualify after confirmed empty read: %v", err)
			}
			checkRoute(t, otherWire, off, boundary, boundary, head, accountInfo)
		}
	})
	t.Run("raw bigint bounds before duration conversion", func(t *testing.T) {
		const wrap = int64(1) << 61 // multiplying this many µs by 1000 wraps to zero
		for _, raw := range []int64{-1, wrap + 1000000, (24 * time.Hour).Microseconds() + 1} {
			got, d, err := tonworker.FixtureProbeRetryMicroseconds(ctx, db, raw)
			if got != raw || d != 0 || !errors.Is(err, tonworker.FixtureInvalidRetryMicroseconds) {
				t.Fatalf("out-of-range raw bigint converted instead of being rejected: %d/%d, %v, %v", got, raw, d, err)
			}
		}
		// A plausible driver bigint goes through the same decoder.
		if got, d, err := tonworker.FixtureProbeRetryMicroseconds(ctx, db, 8); got != 8 || d != 8*time.Microsecond || err != nil {
			t.Fatalf("in-range raw bigint did not round-trip: %d, %v, %v", got, d, err)
		}

		corruptDeadline := func(ctx context.Context, g *tonworker.FixtureTONSharedRetry, tailMicros int64) error {
			_, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_fixture_shared_retry(scope_id,not_before)
				VALUES($1::uuid, clock_timestamp()+format('%s microseconds',$2::bigint)::interval)`, g.Scope, wrap+tailMicros)
			return err
		}
		// The real SELECT would see ~1 second with the old accidental
		// wrapping; do not let a scope near that deadline establish trust.
		g := gate(21)
		if err := corruptDeadline(ctx, g, 1000000); err != nil {
			t.Fatal(err)
		}
		if _, found, err := g.Remaining(ctx); !found || !errors.Is(err, tonworker.FixtureInvalidRetryMicroseconds) {
			t.Fatalf("expected a decoded out-of-range SELECT, not an SQL error: %t/%v", found, err)
		}
		otherWire.set(retryFixtureResponse{}, false)
		w := newWorker(t, servers[2], true, g)
		off := len(otherWire.starts())
		if _, err := w.Step(ctx); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) || w.Ready(account) {
			t.Fatalf("corrupt persisted deadline did not keep Step unknown: %v", err)
		}
		if err := tonworker.FixtureTONDiscoveryStep(ctx, w); !errors.Is(err, tonworker.FixtureSharedRetryReadUnknown) {
			t.Fatalf("corrupt persisted deadline did not keep discovery unknown: %v", err)
		}
		checkRoute(t, otherWire, off)

		// Inject just before Extend, after a fresh empty read and the real
		// 429, to drive the separate actual UPSERT RETURNING path. The
		// wrapped ~10 s would appear valid even against
		// the stock local five-second floor.
		g = gate(22)
		w = newWorker(t, servers[2], true, g)
		if _, err := w.Step(ctx); err != nil || !w.Ready(account) {
			t.Fatalf("cannot exercise write after native qualification: %v", err)
		}
		g.BeforeExtend = func(ctx context.Context) error { return corruptDeadline(ctx, g, 10000000) }
		otherWire.set(retryFixtureResponse{boundary, 429, "0"}, false)
		off = len(otherWire.starts())
		_, err := w.Step(ctx)
		var typed *tonsource.HTTPError
		if !errors.As(err, &typed) || typed.Status != 429 || !errors.Is(err, tonworker.FixtureSharedRetryWriteUnknown) ||
			w.Ready(account) || g.Reads != 2 || g.Writes != 1 || !errors.Is(g.ReturningErr, tonworker.FixtureInvalidRetryMicroseconds) {
			t.Fatalf("expected a decoded out-of-range RETURNING with an unconfirmed hold: %v / %v", err, g.ReturningErr)
		}
		if _, err := w.Step(ctx); !errors.Is(err, tonsource.ErrUnavailable) ||
			tonworker.FixtureTONDiscoveryStep(ctx, w) != nil {
			t.Fatalf("local hold lost after invalid RETURNING: %v", err)
		}
		checkRoute(t, otherWire, off, boundary)
	})
	t.Run("no provider work no optional authority read", func(t *testing.T) {
		g := gate(31)
		g.ReadFails = true
		w := newWorker(t, servers[2], true, g)
		off := len(otherWire.starts())
		exec(t, db, `UPDATE huetix_m0.ton_watch SET incident=true WHERE account_raw=$1`, account)
		exec(t, db, `UPDATE huetix_m0.projects SET current_ton_owner_raw=NULL WHERE id=$1`, project)
		defer exec(t, db, `UPDATE huetix_m0.ton_watch SET incident=false WHERE account_raw=$1`, account)
		defer exec(t, db, `UPDATE huetix_m0.projects SET current_ton_owner_raw=$2 WHERE id=$1`, project, account)
		if _, err := w.Step(ctx); err != nil || tonworker.FixtureTONDiscoveryStep(ctx, w) != nil ||
			g.Reads != 0 || g.Writes != 0 {
			t.Fatalf("idle Step or discovery performed optional authority I/O: %v", err)
		}
		checkRoute(t, otherWire, off)
	})
	t.Run("financial wrapped getter only", func(t *testing.T) {
		master, err := tonsource.ParseAddress(tonsource.USDTMaster)
		if err != nil {
			t.Fatal(err)
		}
		root := sha256.Sum256([]byte("fixture pinned lookup history"))
		exec(t, db, `INSERT INTO huetix_m0.ton_usdt_bindings(owner_raw,wallet_raw,master_raw,lookup_mc_seqno,lookup_root,source_profile)
			VALUES($1,$2,$3,400,$4,$5)`, account, wallet, master.Raw(), root[:], tonsource.ProfileFinalized)
		otherWire.set(retryFixtureResponse{getter, 503, "8"}, false)
		g := gate(9)
		worker := newWorker(t, servers[2], false, g)
		if _, err := worker.Step(ctx); err != nil || !worker.Ready(account) {
			t.Fatal("native stream did not qualify before the wrapped failure", err)
		}
		at := len(otherWire.starts())
		_, failure := worker.Step(ctx)
		var got *tonsource.HTTPError
		if !errors.As(failure, &got) || got.Status != 503 || !got.HasRetryAfter || !worker.Ready(account) || g.Writes != 0 {
			t.Fatalf("stock USDT proof fault shouldn't inhibit native or persist a shared hold: %v", failure)
		}
		checkRoute(t, otherWire, at, boundary, head, getter)
		if left, ok, err := g.Remaining(ctx); err != nil || ok || left != 0 {
			t.Fatalf("getter-only hold leaked to durable shared scope: %v %t %v", left, ok, err)
		}
	})
	var financial string
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects)::text||':'||
		(SELECT count(*) FROM huetix_m0.callback_outbox)::text||':'||(SELECT count(*) FROM huetix_m0.ton_inbox)::text`).Scan(&financial); err != nil || financial != "0:0:0" {
		t.Fatalf("fixture generated financial/observation rows: %s %v", financial, err)
	}
}
