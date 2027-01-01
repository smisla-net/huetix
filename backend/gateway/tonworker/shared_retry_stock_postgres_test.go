package tonworker_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
	"golang.org/x/crypto/bcrypt"
)

type retryStockLogs struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *retryStockLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *retryStockLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestTONSharedRetryStockStartDisposable(t *testing.T) {
	binary := os.Getenv("HUETIX_TON_RETRY_MOUNT_FIXTURE_BIN")
	if binary == "" {
		t.Skip("requires marked PostgreSQL 18.6 and isolated stock binary")
	}
	if binary != "/fixture/huetix" {
		t.Fatal("refusing non-fixture binary")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	mig := retryFixtureDB(t, ctx, "MIGRATION", "ton_pilot_migration")
	db := retryFixtureDB(t, ctx, "RUNTIME", "ton_pilot_runtime")
	core := gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(core) != 17 {
		t.Fatalf("unexpected full startup schema length: %d", len(core))
	}
	core = append(core, gateway.USDCPreviewDebtMigration())
	provision := tonworker.SharedRetryProvision{Database: "simple_joined", RuntimeRole: "ton_pilot_runtime",
		Anchor: [16]byte{81}, Budget: [16]byte{82}, CoreHistory: core}
	var fresh bool
	if err := mig.QueryRowContext(ctx, `SELECT oid, to_regnamespace('huetix_m0') IS NULL
		AND to_regnamespace('huetix_ton_ops') IS NULL AND pg_get_userbyid(datdba)=current_user
		FROM pg_database WHERE datname=current_database()`).Scan(&provision.DatabaseOID, &fresh); err != nil || !fresh {
		t.Fatal("refusing a non-fresh test database", err)
	}
	if err := database.Migrate(ctx, mig, provision.RuntimeRole, core); err != nil {
		t.Fatal(err)
	}
	sqlExec := func(actor *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := actor.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const ownerOrigin, checkoutOrigin = "https://owner.fixture.invalid", "https://checkout.fixture.invalid"
	const password, actor = "offline-password-fixture", "fixture-owner"
	const apiKey, rotatedKey = "offline-api-key-fixture", "offline-rotated-key-fixture"
	const authorityLog, malformedLog = "optional TON shared Retry-After authority unavailable", "optional TON shared Retry-After configuration refused"
	project, account := "prj_"+strings.Repeat("a", 32), "0:"+strings.Repeat("a", 64)
	address, err := tonsource.ParseAddress(account)
	if err != nil {
		t.Fatal(err)
	}
	sqlExec(db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'Offline Project')`, project, actor)
	sqlExec(db, `INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)`, account, project, address.Friendly(true))
	sqlExec(db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile)
		VALUES($1,1,'https://merchant.fixture.invalid/callback','offline-callback-key-fixture','epusdt-ton-memo-v1')`, project)
	sqlExec(db, `UPDATE huetix_m0.projects SET current_ton_owner_raw=$2,callback_version=1 WHERE id=$1`, project, account)
	sqlExec(db, `INSERT INTO huetix_m0.ton_watch(account_raw,last_lt,mc_seqno,source_profile,checked_at,receive_ready,source_state)
		VALUES($1,0,1,'toncenter-v3-finalized-v1',clock_timestamp(),true,'ready')`, account)
	fixtureStore := &orderstore.Store{DB: db, CheckoutOrigin: checkoutOrigin, TONCatalog: true,
		TONReady: func(string) bool { return true },
		TONQuote: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "3", SourceVersion: "offline-quote-fixture", ObservedAt: time.Now()}, nil
		}}
	waiting, created, err := fixtureStore.CreateTONAuthorized(ctx, project, orderstore.Intent{ExternalOrderID: "old-pending-ton-payment", PriceUSD: "1.00"},
		func(_ context.Context, _ *sql.Tx, id string) error {
			if id != project {
				t.Fatal("wrong fixture project")
			}
			return nil
		})
	if err != nil || !created || waiting.TON == nil {
		t.Fatalf("could not seed pre-existing ordinary TON invoice: %v", err)
	}
	pendingHash := bytes.Repeat([]byte{0x35}, 32)
	seedPending := func() {
		sqlExec(db, `UPDATE huetix_m0.ton_watch SET last_lt=1,last_hash=$2,last_fingerprint=$2 WHERE account_raw=$1`, account, pendingHash)
		sqlExec(db, `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,inbound_hash,tx_at,mc_seqno,shard,block_seqno,raw_amount,memo,mode,review,source_profile,decoder_version,original,fingerprint)
			VALUES('ton-mainnet',$1,$2,1,0,$2,$3,1,'8000000000000000',1,$4::text::numeric,$5,$6,'','toncenter-v3-finalized-v1','fixture','{}',$2)`,
			account, pendingHash, waiting.CreatedAt.Add(time.Second), waiting.PayableRaw, []byte(waiting.TON.Memo), tonsource.NativeActive)
	}
	var calls, bad atomic.Int64
	var nonThrottleHistory, shortThrottle atomic.Bool
	const boundary, history, getter = "/api/v3/masterchainInfo", "/api/v3/transactions", "/api/v2/runGetMethod"
	type discoveryAdmissionProbe struct {
		historyEntered, releaseHistory, getterEntered chan struct{}
		entries                                       atomic.Int64
		invalid                                       atomic.Bool
		allowDiscovery                                bool
	}
	var admissionProbe atomic.Pointer[discoveryAdmissionProbe]
	writeWarmBoundary := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"last": map[string]any{
			"global_id": -239, "gen_utime": strconv.FormatInt(time.Now().Unix(), 10), "workchain": -1,
			"shard": "8000000000000000", "seqno": 401,
			"root_hash": retryHash("warm root"), "file_hash": retryHash("warm file"),
		}})
	}
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		key := r.Header.Get("X-API-Key")
		if key != apiKey && key != rotatedKey {
			bad.Add(1)
			http.NotFound(w, r)
			return
		}
		if probe := admissionProbe.Load(); probe != nil {
			entry := probe.entries.Add(1) // count physical TLS entries, even if rejected below
			switch {
			case r.URL.Path == boundary && (entry == 1 || entry == 3 && probe.allowDiscovery):
				writeWarmBoundary(w)
			case r.URL.Path == history && entry == 2:
				close(probe.historyEntered)
				wait, cancel := context.WithTimeout(r.Context(), 7*time.Second)
				defer cancel()
				select {
				case <-probe.releaseHistory:
					if wait.Err() != nil {
						probe.invalid.Store(true)
					}
				case <-wait.Done():
					probe.invalid.Store(true)
				}
				w.WriteHeader(http.StatusBadRequest) // Step ends without learning a throttle
			case r.URL.Path == getter && entry == 4 && probe.allowDiscovery:
				w.WriteHeader(http.StatusBadRequest) // count discovery without creating a binding
				close(probe.getterEntered)
			default:
				probe.invalid.Store(true)
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		if nonThrottleHistory.Load() {
			switch r.URL.Path {
			case boundary:
				writeWarmBoundary(w)
			case history:
				w.WriteHeader(http.StatusBadRequest) // known non-throttle; no local or stored hold
			default:
				bad.Add(1)
				http.NotFound(w, r)
			}
			return
		}
		if r.URL.Path != boundary {
			bad.Add(1)
			http.NotFound(w, r)
			return
		}
		delay := "45"
		if shortThrottle.Load() {
			delay = "5"
		}
		w.Header().Set("Retry-After", delay)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer provider.Close()
	fixtureDir := t.TempDir()
	rootCA := filepath.Join(fixtureDir, "provider.pem")
	if err := os.WriteFile(rootCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	sourceFile := func(label, key string) string {
		t.Helper()
		name := filepath.Join(fixtureDir, label+".json")
		body, err := json.Marshal(map[string]string{"endpoint": provider.URL + "/api/v3", "api_key": key})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, body, 0600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	firstSource, rotatedSource := sourceFile("provider-first", apiKey), sourceFile("provider-rotated", rotatedKey)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Timeout: 350 * time.Millisecond, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	eventually := func(limit time.Duration, desc string, condition func() bool) {
		t.Helper()
		expire := time.NewTimer(limit)
		poll := time.NewTicker(25 * time.Millisecond)
		defer expire.Stop()
		defer poll.Stop()
		for !condition() {
			select {
			case <-ctx.Done():
				t.Fatal("fixture deadline: " + desc)
			case <-expire.C:
				t.Fatal("condition not observed: " + desc)
			case <-poll.C:
			}
		}
	}
	boot := func(mode, oid, source, discovery, expectLog string, verify func(*retryStockLogs)) {
		t.Helper()
		retryBudget, retryAnchor := hex.EncodeToString(provision.Budget[:]), hex.EncodeToString(provision.Anchor[:])
		sock, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		host := sock.Addr().String()
		_ = sock.Close()
		child, stop := context.WithCancel(ctx)
		defer stop()
		proc := exec.CommandContext(child, binary, "start", "--listen", host)
		proc.Env = []string{
			"HUETIX_RUNTIME_MODE=gateway", "POSTGRESQL_DSN=" + os.Getenv("HUETIX_TON_PILOT_RUNTIME_DSN"),
			"GIN_MODE=release", "SSL_CERT_FILE=" + rootCA,
			"HUETIX_M0_PROXY_CIDRS=127.0.0.1/32", "HUETIX_M0_OWNER_ORIGIN=" + ownerOrigin, "HUETIX_M0_CHECKOUT_ORIGIN=" + checkoutOrigin,
			"HUETIX_M0_OWNER_USERNAME=" + actor, "HUETIX_M0_OWNER_PASSWORD_HASH=" + string(hash),
			"HUETIX_M0_USDC_SCHEMA=1", "HUETIX_M0_BNB_SCHEMA=1", "HUETIX_M0_TRON_SCHEMA=1", "HUETIX_M0_ETH_SCHEMA=1",
			"HUETIX_M0_ETH_USDC_SCHEMA=1", "HUETIX_M0_ETH_NATIVE_SCHEMA=1", "HUETIX_M0_ETH_DELEGATED_SCHEMA=1",
			"HUETIX_M0_USDC_PREVIEW_DEBT_SCHEMA=1", "HUETIX_M0_TON_SOURCE_FILE=" + source, "HUETIX_M0_TON_USDT_ISSUANCE=" + discovery,
			"HUETIX_M0_TON_SHARED_RETRY=" + mode, "HUETIX_M0_TON_RETRY_DATABASE=simple_joined",
			"HUETIX_M0_TON_RETRY_DATABASE_OID=" + oid, "HUETIX_M0_DATABASE_ROLE=" + provision.RuntimeRole,
			"HUETIX_M0_TON_RETRY_ANCHOR=" + retryAnchor, "HUETIX_M0_TON_RETRY_BUDGET=" + retryBudget,
		}
		logs := new(retryStockLogs)
		proc.Stdout, proc.Stderr = logs, logs
		if err := proc.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- proc.Wait() }()
		defer func() {
			if t.Failed() {
				out := logs.String()
				t.Logf("fixture failure context: mode=%q TLS entries=%d authority_notice=%t write_notice=%t",
					mode, calls.Load(), strings.Contains(out, authorityLog),
					strings.Contains(out, "optional TON shared Retry-After write unconfirmed"))
			}
			_ = proc.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("stock app exited abnormally: %v; fixture output %s", err, logs.String())
				}
			case <-time.After(5 * time.Second):
				stop()
				<-done
				t.Error("stock app did not drain on TERM")
			}
		}()
		eventually(4*time.Second, "stock readiness "+mode, func() bool {
			res, err := httpClient.Get("http://" + host + "/readyz")
			if err != nil {
				return false
			}
			_ = res.Body.Close()
			return res.StatusCode == 200
		})
		req, err := http.NewRequestWithContext(ctx, "POST", "http://"+host+"/api/auth/login",
			strings.NewReader(`{"username":"`+actor+`","password":"`+password+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "owner.fixture.invalid"
		req.Header.Set("Origin", ownerOrigin)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Content-Type", "application/json")
		res, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("owner login unavailable in %q: %d", mode, res.StatusCode)
		}
		if expectLog != "" {
			eventually(2*time.Second, "redacted guard diagnostic", func() bool { return strings.Contains(logs.String(), expectLog) })
		}
		verify(logs)
		if out := logs.String(); strings.Contains(out, apiKey) || strings.Contains(out, rotatedKey) ||
			strings.Contains(out, retryAnchor) || strings.Contains(out, retryBudget) || strings.Contains(out, account) {
			t.Fatal("guard logs leaked a provider or enrollment input")
		}
	}
	run := func(mode, oid, source, expectLog string, verify func()) {
		t.Helper()
		boot(mode, oid, source, "1", expectLog, func(*retryStockLogs) { verify() })
	}
	neverCalls := func(from int64) func() {
		return func() {
			if calls.Load() != from {
				t.Fatalf("guard failed closed: got %d TLS entries, want %d", calls.Load(), from)
			}
		}
	}
	oid := strconv.FormatUint(uint64(provision.DatabaseOID), 10)
	before := calls.Load()
	run("0", "intentionally-invalid-pins", firstSource, "", func() {
		eventually(2*time.Second, "OFF legacy provider call despite unavailable table and pins", func() bool { return calls.Load() > before })
		var absent bool
		if err := db.QueryRowContext(ctx, `SELECT to_regnamespace('huetix_ton_ops') IS NULL`).Scan(&absent); err != nil || !absent {
			t.Fatal("OFF path created ops state", err)
		}
	})
	before = calls.Load()
	run("bad", oid, firstSource, malformedLog, neverCalls(before))
	run("1", "bad", firstSource, malformedLog, neverCalls(before))
	seedPending()
	run("1", oid, firstSource, authorityLog, func() {
		eventually(3*time.Second, "existing pending TON invoice paid and frozen outbox without provider", func() bool {
			var paid bool
			err := db.QueryRowContext(ctx, `SELECT o.status='paid' AND
				(SELECT count(*)=1 FROM huetix_m0.payment_effects e WHERE e.trade_id=o.trade_id) AND
				(SELECT count(*)=1 FROM huetix_m0.callback_outbox b WHERE b.trade_id=o.trade_id)
				FROM huetix_m0.orders o WHERE o.trade_id=$1 AND o.project_id=$2`, waiting.TradeID, project).Scan(&paid)
			return err == nil && paid
		})
		neverCalls(before)()
	})
	frozenBody := func() []byte {
		t.Helper()
		var packed []byte
		err := db.QueryRowContext(ctx, `SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND project_id=$2`,
			waiting.TradeID, project).Scan(&packed)
		if err != nil || !bytes.Contains(packed, []byte(`"signature":`)) {
			t.Fatal("previously queued payment has no frozen signed callback", err)
		}
		return packed
	}
	frozen := frozenBody()
	provision.Initialize = true
	if err := tonworker.ProvisionSharedRetry(ctx, mig, provision); err != nil {
		t.Fatal(err)
	}
	run("1", strconv.FormatUint(uint64(provision.DatabaseOID)+1, 10), firstSource, authorityLog, neverCalls(before))
	sqlExec(mig, `REVOKE UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 FROM ton_pilot_runtime`)
	run("1", oid, firstSource, authorityLog, neverCalls(before))
	sqlExec(mig, `GRANT UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 TO ton_pilot_runtime`)
	var held time.Time
	observeHold := func() bool {
		return db.QueryRowContext(ctx, `SELECT retry_until FROM huetix_ton_ops.shared_retry_v1 WHERE budget_id=$1`,
			provision.Budget[:]).Scan(&held) == nil && time.Until(held) > 20*time.Second
	}
	run("1", oid, firstSource, "", func() {
		eventually(3*time.Second, "typed physical 429 saved and acknowledged", func() bool {
			return calls.Load() == before+1 && observeHold()
		})
	})
	afterHold := calls.Load()
	run("1", oid, rotatedSource, "", func() {
		// Cross one normal worker interval in the replacement process, while
		// the actual committed deadline is still active.
		select {
		case <-ctx.Done():
			t.Fatal("fixture stopped before covering a worker interval")
		case <-time.After(6 * time.Second):
		}
		firstHeld := held
		if !observeHold() || !held.Equal(firstHeld) {
			t.Fatal("fresh process changed or waited beyond the saved hold")
		}
		neverCalls(afterHold)()
	})
	sqlExec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET retry_until='2000-01-01 UTC' WHERE budget_id=$1`, provision.Budget[:])
	run("1", oid, rotatedSource, "", func() {
		eventually(3*time.Second, "provider access after elapsed fixture deadline", func() bool {
			return calls.Load() == afterHold+1 && observeHold()
		})
	})
	expireFixture := func() {
		sqlExec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET retry_until='2000-01-01 UTC' WHERE budget_id=$1`, provision.Budget[:])
	}
	expireFixture()
	nonThrottleHistory.Store(true)
	warmCalls := calls.Load()
	boot("1", oid, firstSource, "0", "", func(logs *retryStockLogs) {
		eventually(3*time.Second, "warm process reached boundary then history without 429", func() bool {
			return calls.Load() == warmCalls+2
		})
		sqlExec(mig, `REVOKE UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 FROM ton_pilot_runtime`)
		eventually(7*time.Second, "same running process rechecked after deadline-write privilege revoked", func() bool {
			return strings.Contains(logs.String(), authorityLog)
		})
		neverCalls(warmCalls + 2)()
	})
	sqlExec(mig, `GRANT UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 TO ton_pilot_runtime`)
	nonThrottleHistory.Store(false)
	shortThrottle.Store(true)
	expireFixture()
	warmCalls = calls.Load()
	boot("1", oid, firstSource, "1", "", func(logs *retryStockLogs) {
		var expiry time.Time
		eventually(3*time.Second, "same running process learned and saved a real short hold", func() bool {
			return calls.Load() == warmCalls+1 &&
				db.QueryRowContext(ctx, `SELECT retry_until FROM huetix_ton_ops.shared_retry_v1 WHERE budget_id=$1`,
					provision.Budget[:]).Scan(&expiry) == nil && time.Until(expiry) > 3*time.Second
		})
		moved := [16]byte{92}
		sqlExec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET deployment_anchor=$2 WHERE budget_id=$1`, provision.Budget[:], moved[:])
		eventually(7*time.Second, "changed pin refused in same process after natural local hold expiry", func() bool {
			return strings.Contains(logs.String(), authorityLog)
		})
		neverCalls(warmCalls + 1)()
		var sameDeadline time.Time
		if err := db.QueryRowContext(ctx, `SELECT retry_until FROM huetix_ton_ops.shared_retry_v1 WHERE budget_id=$1`,
			provision.Budget[:]).Scan(&sameDeadline); err != nil || !sameDeadline.Equal(expiry) || time.Now().Before(expiry) {
			t.Fatalf("guard evaluated at the wrong deadline or rewrote it: %v", err)
		}
	})
	shortThrottle.Store(false)
	sqlExec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET deployment_anchor=$2 WHERE budget_id=$1`, provision.Budget[:], provision.Anchor[:])
	t.Log("same warmed process refused revoked write rights; changed enrollment refused after natural hold expiry, zero new TLS entries")

	// Exercise the second admission in a single scheduler turn, not the next
	// history pass or a turn already suppressed by a local Retry-After hold.
	discoveryEligible := func() {
		t.Helper()
		var eligible bool
		if err := db.QueryRowContext(ctx, `SELECT current_ton_owner_raw=$2 AND NOT EXISTS(
			SELECT 1 FROM huetix_m0.ton_usdt_bindings WHERE network='ton-mainnet' AND owner_raw=$2)
			FROM huetix_m0.projects WHERE id=$1`, project, account).Scan(&eligible); err != nil || !eligible {
			t.Fatal("fixture current owner must be eligible for USDT discovery without a binding")
		}
	}
	admissionDeadline := func() time.Time {
		t.Helper()
		var deadline time.Time
		if err := db.QueryRowContext(ctx, `SELECT retry_until FROM huetix_ton_ops.shared_retry_v1 WHERE budget_id=$1`,
			provision.Budget[:]).Scan(&deadline); err != nil || !deadline.Before(time.Now()) {
			t.Fatal("fixture requires elapsed persisted Retry-After")
		}
		return deadline
	}
	runDiscoveryAdmission := func(revoke bool) {
		t.Helper()
		expireFixture()
		discoveryEligible()
		deadline := admissionDeadline()
		probe := &discoveryAdmissionProbe{
			historyEntered: make(chan struct{}), releaseHistory: make(chan struct{}),
			getterEntered: make(chan struct{}), allowDiscovery: !revoke,
		}
		admissionProbe.Store(probe)
		defer admissionProbe.Store(nil)
		var once sync.Once
		release := func() { once.Do(func() { close(probe.releaseHistory) }) }
		defer release()
		if revoke {
			defer sqlExec(mig, `GRANT UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 TO ton_pilot_runtime`)
		}
		boot("1", oid, firstSource, "1", "", func(logs *retryStockLogs) {
			defer release()
			reachedHistory, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			select {
			case <-probe.historyEntered:
			case <-reachedHistory.Done():
				t.Fatal("fixture never paused an admitted Step at history")
			}
			if probe.invalid.Load() || probe.entries.Load() != 2 {
				t.Fatal("fixture did not stop at exactly the admitted Step boundary and history")
			}
			if revoke {
				change, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				// Exec completes the standalone transaction before releasing the
				// already-admitted request; this does not test revoking that request.
				if _, err := mig.ExecContext(change, `REVOKE UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 FROM ton_pilot_runtime`); err != nil {
					t.Fatal("fixture could not commit the update-privilege revocation")
				}
			}
			release()
			if revoke {
				eventually(3*time.Second, "same-turn discovery refused changed authority", func() bool {
					return strings.Contains(logs.String(), authorityLog)
				})
				return
			}
			reachedGetter, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			select {
			case <-probe.getterEntered:
			case <-reachedGetter.Done():
				t.Fatal("positive control never reached the unbound owner's discovery getter")
			}
			if strings.Contains(logs.String(), authorityLog) {
				t.Fatal("positive control unexpectedly refused optional authority")
			}
		})
		want := int64(4) // Step boundary/history followed by discovery boundary/getter
		if revoke {
			want = 2 // neither discovery request may start after revocation
		}
		if probe.invalid.Load() || probe.entries.Load() != want {
			t.Fatalf("fixture Step-to-discovery wire entries: revoke=%t got=%d want=%d", revoke, probe.entries.Load(), want)
		}
		discoveryEligible() // both test arms leave the owner unbound
		if !admissionDeadline().Equal(deadline) {
			t.Fatal("admission test changed the stored Retry-After deadline")
		}
	}
	runDiscoveryAdmission(false)
	runDiscoveryAdmission(true)
	t.Log("same-turn TON Step-to-discovery: control reached getter; revocation before discovery allowed no further TLS entry")
	if !bytes.Equal(frozenBody(), frozen) {
		t.Fatal("provider gate and fresh stock processes changed the frozen callback")
	}
	if bad.Load() != 0 {
		t.Fatalf("unexpected provider wire routes: %d", bad.Load())
	}
	t.Log("stock OFF exercised physical TLS without a side table; invalid and unknown ON stayed closed; same PG/token rotation held across fresh OS process")
}
