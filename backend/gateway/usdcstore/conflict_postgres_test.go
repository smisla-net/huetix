package usdcstore_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// Park the real Consumer after its earlier SELECT of the watch FOR SHARE,
// before its staged inbox SELECT FOR UPDATE is sent to PostgreSQL. No product
// hook or fake store is needed to put the real transactions in this order.
type usdcConflictConsumerBarrier struct {
	once    sync.Once
	held    chan uint32
	release chan struct{}
}

func (b *usdcConflictConsumerBarrier) TraceQueryStart(ctx context.Context, conn *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "FROM huetix_m0.usdc_inbox") && strings.Contains(d.SQL, "FOR UPDATE") {
		b.once.Do(func() {
			b.held <- conn.PgConn().PID()
			select {
			case <-ctx.Done():
			case <-b.release:
			}
		})
	}
	return ctx
}
func (b *usdcConflictConsumerBarrier) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

type conflictAckLoss struct {
	driver.Connector
	lost atomic.Bool
}
type conflictAckConn struct {
	driver.Conn
	lose *atomic.Bool
}
type conflictAckTx struct {
	driver.Tx
	lose *atomic.Bool
}

func (c *conflictAckLoss) Connect(ctx context.Context) (driver.Conn, error) {
	base, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &conflictAckConn{Conn: base, lose: &c.lost}, nil
}

func (c *conflictAckConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
	if err != nil {
		return nil, err
	}
	return &conflictAckTx{Tx: tx, lose: c.lose}, nil
}

func (t *conflictAckTx) Commit() error {
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	if t.lose.CompareAndSwap(false, true) {
		return driver.ErrBadConn // PostgreSQL committed; only caller receipt was lost
	}
	return nil
}

func TestDisposablePostgresUSDCCrossCohortHold(t *testing.T) {
	testDisposableUSDCConflict(t, false)
}

func TestDisposablePostgresUSDCPendingConflictFence(t *testing.T) {
	testDisposableUSDCConflict(t, true)
}

func testDisposableUSDCConflict(t *testing.T, exhaust bool) {
	socket := os.Getenv("HUETIX_USDC_CONFLICT_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("dedicated disposable Unix-socket PG18.6 is not configured")
	}
	if !filepath.IsAbs(socket) || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-usdc-lock-lab.") {
		t.Fatal("invalid disposable conflict socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	dsn := "host=" + socket + " dbname=huetix_usdc_conflict_fixture sslmode=disable user="
	mig, err := database.Open(ctx, dsn+"usdc_conflict_migrate")
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	var isolated bool
	err = mig.QueryRowContext(ctx, `SELECT current_database()='huetix_usdc_conflict_fixture' AND current_user='usdc_conflict_migrate'
	  AND current_setting('server_version_num')='180006' AND current_setting('listen_addresses')='' AND inet_server_addr() IS NULL
	  AND to_regnamespace('huetix_m0') IS NULL AND shobj_description((SELECT oid FROM pg_database
	    WHERE datname=current_database()),'pg_database')='huetix-test:usdc-conflict-locks'`).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatal("expected empty marked PG18.6 with no TCP listener", err)
	}
	const runtimeRole = "usdc_conflict_runtime"
	steps := gateway.USDCRuntimeMigrations(true)
	if err := database.Migrate(ctx, mig, runtimeRole, steps); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(ctx, dsn+runtimeRole)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(db *sql.DB, q string, a ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	fact := func(db *sql.DB, want, q string, a ...any) {
		t.Helper()
		var got string
		if err := db.QueryRowContext(ctx, q, a...).Scan(&got); err != nil || got != want {
			t.Fatalf("expected %q, got %q (%v): %s", want, got, err, q)
		}
	}
	a, b, c := hx("a", 40), hx("b", 40), hx("c", 40)
	pa, pb, pc := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32), "prj_"+strings.Repeat("c", 32)
	now := time.Now().UTC().Truncate(time.Second)
	header := func(n uint64) scanner.Header {
		h := hdr(n)
		h.Time = uint64(now.Unix()) + n - 98
		return h
	}
	event := func(address string, n, ordinal uint64, raw string) scanner.Event {
		e := transfer(address, n, ordinal, raw)
		e.BlockTime = header(n).Time
		return e
	}
	cursor := func(address string, n uint64) []scanner.Cursor {
		return []scanner.Cursor{{Recipient: address, Height: n, Hash: header(n).Hash}}
	}
	for _, p := range []struct{ id, addr string }{{pa, a}, {pb, b}, {pc, c}} {
		exec(db, "INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", p.id)
		exec(db, "INSERT INTO huetix_m0.recipients(address,project_id) VALUES($1,$2)", p.addr, p.id)
		exec(db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile)
		  VALUES($1,1,'https://fixture.example.org/callback','usdc-fixture-signing-key', $2)`, p.id, usdcstore.CallbackProfile)
		exec(db, "UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1", p.id, p.addr)
	}
	watch := usdcstore.Store{DB: db}
	if exhaust {
		watch.Fence = usdcstore.NewSettlementFence()
	}
	if err := watch.Register(ctx, pa, a, header(99)); err != nil {
		t.Fatal(err)
	}
	if err := watch.CommitObservations(ctx, cursor(a, 99), header(100), nil, true); err != nil {
		t.Fatal(err)
	}
	issuer := usdcstore.Issuer{DB: db, CheckoutOrigin: "https://pay.example.org",
		OpenReadiness: fixtureIssueLease,
		Quote: func(context.Context) (usdcstore.Quote, error) {
			return usdcstore.Quote{RateUSDPerUSDC: "1", SourceVersion: "ordinary-fixture", ObservedAt: now}, nil
		}}
	issue := func(project, ref, amount string) usdcstore.Invoice {
		t.Helper()
		o, fresh, err := issuer.CreateAuthorized(ctx, project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount},
			func(context.Context, *sql.Tx, string) error { return nil })
		if err != nil || !fresh {
			t.Fatal("seed native payable USDC invoice", fresh, err)
		}
		return o
	}
	first, second := issue(pa, "first", "1.00"), issue(pa, "second", "2.00")
	original := event(a, 105, 0, first.RawAmount)
	queued := event(a, 105, 1, second.RawAmount)
	if err := watch.CommitObservations(ctx, cursor(a, 100), header(105), []scanner.Event{original, queued}, true); err != nil {
		t.Fatal(err)
	}
	if err := watch.Register(ctx, pb, b, header(101)); err != nil {
		t.Fatal(err)
	}
	if err := watch.Register(ctx, pc, c, header(106)); err != nil {
		t.Fatal(err)
	}
	bad := event(b, 102, 0, first.RawAmount)
	bad.TxHash = original.TxHash
	if exhaust {
		// A0 is already in Consumer while a distinct staged key K has
		// already been listed in the same queue. Both share A's cursor.
		bad.Ordinal, bad.TxHash = queued.Ordinal, queued.TxHash
	}
	newB := event(b, 102, 2, "1000000000000000000")
	batch := []scanner.Event{newB, bad}
	if err := watch.CommitObservations(ctx, cursor(b, 101), header(102), batch, false); !errors.Is(err, scanner.ErrAdmissionContradiction) {
		t.Fatal("unadmitted disagreement was mistaken for a proved conflict", err)
	}
	fact(db, "0", "SELECT count(*)::text FROM huetix_m0.usdc_scan_incidents")

	// Exercise actual rollback/reconnection of known evidence. A disposable
	// sequence, unlike transactional data, records the first serialization
	// failure even though the failed incident transaction adds no rows.
	// Fire after the prior consumer completes: the stock lock inversion
	// must first reach the real wait instead of failing early at this hook.
	exec(mig, "CREATE SEQUENCE huetix_m0.fixture_conflict_try")
	exec(mig, "GRANT USAGE ON SEQUENCE huetix_m0.fixture_conflict_try TO usdc_conflict_runtime")
	exec(mig, `CREATE FUNCTION huetix_m0.fixture_conflict_retry() RETURNS trigger AS $$
	  BEGIN
	    IF EXISTS(SELECT FROM huetix_m0.orders WHERE external_order_id='first' AND method='usdc.bep20' AND status='paid') THEN
	      IF nextval('huetix_m0.fixture_conflict_try')=1 THEN RAISE SQLSTATE '40001' USING MESSAGE='fixture serialization'; END IF;
	    END IF;
	    RETURN NEW;
	  END;
	  $$ LANGUAGE plpgsql`)
	exec(mig, `CREATE TRIGGER fixture_conflict_retry BEFORE INSERT ON huetix_m0.usdc_scan_incidents
	  FOR EACH ROW EXECUTE FUNCTION huetix_m0.fixture_conflict_retry()`)

	barrier := &usdcConflictConsumerBarrier{held: make(chan uint32, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(barrier.release) })
	defer release()
	configure := func(name string, trace pgx.QueryTracer) *sql.DB {
		t.Helper()
		cfg, err := pgx.ParseConfig(dsn + runtimeRole)
		if err != nil {
			t.Fatal(err)
		}
		cfg.RuntimeParams["application_name"] = name
		cfg.Tracer = trace
		return stdlib.OpenDB(*cfg)
	}
	scanDB := configure("huetix-usdc-conflict-scan", nil)
	defer scanDB.Close()
	consumeDB := configure("huetix-usdc-conflict-consume", barrier)
	defer consumeDB.Close()
	consumer, conflictStore := usdcstore.Consumer{DB: consumeDB, Fence: watch.Fence}, usdcstore.Store{DB: scanDB, Fence: watch.Fence}
	key := func(e scanner.Event) settlement.Key {
		return settlement.Key{ChainID: e.ChainID, TxHash: e.TxHash, Ordinal: e.Ordinal}
	}
	type disposition struct {
		result settlement.Result
		err    error
	}
	check := make(chan disposition, 1)
	go func() {
		result, err := consumer.Process(ctx, key(original))
		check <- disposition{result, err}
	}()
	var consumerPID uint32
	select {
	case consumerPID = <-barrier.held:
	case result := <-check:
		t.Fatal("consumer did not reach staged inbox lock", result)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	held := make(chan error, 1)
	go func() {
		held <- conflictStore.CommitObservations(ctx, cursor(b, 101), header(102), batch, true)
	}()

	// Wait for PostgreSQL itself to report that the scanner needs the
	// consumer's held lock. With the original inversion the scanner already
	// owns the staged inbox, creating a cycle when the consumer resumes.
	for {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity
		  WHERE application_name='huetix-usdc-conflict-scan' AND $1::integer=ANY(pg_blocking_pids(pid)))`, consumerPID).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-held:
			t.Fatal("conflict failed before waiting on the prior cursor", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if exhaust {
		// Keep A's real FOR SHARE locked through all three 1.2 s attempts.
		// No native hold can be claimed; in-process proof must still fence K
		// and the in-flight A0 transaction. The first source compare remains
		// valid even though no incident transaction could finish.
		select {
		case err := <-held:
			var pending *usdcstore.PendingCanonicalConflict
			var code interface{ SQLState() string }
			if !errors.As(err, &pending) || !errors.As(err, &code) || code.SQLState() != "55P03" {
				t.Fatal("expected retained positive proof after bounded lock timeout", err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		fact(db, "0", "SELECT count(*)::text FROM huetix_m0.usdc_scan_incidents")
		if !watch.Fence.Blocked(a) || !watch.Fence.Blocked(b) || watch.Fence.Blocked(c) {
			t.Fatal("lost or unscoped in-process proof")
		}
		release()
		if result := <-check; !errors.Is(result.err, usdcstore.ErrSettlementUnverified) {
			t.Fatal("consumer which already held the cursor committed despite newly proved dispute", result)
		}
		if _, err := consumer.Process(ctx, key(queued)); !errors.Is(err, usdcstore.ErrSettlementUnverified) {
			t.Fatal("already-listed disputed key escaped scoped recheck", err)
		}
		fact(db, "0", "SELECT count(*)::text FROM huetix_m0.callback_outbox")
		fact(db, "0", "SELECT count(*)::text FROM huetix_m0.payment_effects")
		fact(db, "2", "SELECT count(*)::text FROM huetix_m0.orders WHERE (trade_id=$1 OR trade_id=$2) AND status='waiting'", first.TradeID, second.TradeID)

		// A process restart with no journal persistence must not open the
		// old K. Only independently verified exact source evidence can mint
		// a new permit; no result is inferred from a still-green cursor.
		cold := usdcstore.Consumer{DB: db, Fence: usdcstore.NewSettlementFence()}
		if _, err := cold.Process(ctx, key(queued)); !errors.Is(err, usdcstore.ErrSettlementUnverified) {
			t.Fatal("cold restart reopened K without canonical reconciliation", err)
		}

		if snapshots, err := watch.Snapshot(ctx); err != nil || len(snapshots) != 1 || snapshots[0].Recipient != c {
			t.Fatal("unrelated observation scope blocked", snapshots, err)
		}
		if err := watch.CommitObservations(ctx, cursor(c, 106), header(107), nil, true); err != nil {
			t.Fatal(err)
		}
		sibling := issue(pc, "distinct-sibling", "3.00")
		siblingEvent := event(c, 108, 0, sibling.RawAmount)
		if err := watch.CommitObservations(ctx, cursor(c, 107), header(108), []scanner.Event{siblingEvent}, true); err != nil {
			t.Fatal(err)
		}
		if result, err := consumer.Process(ctx, key(siblingEvent)); err != nil || result.Disposition != settlement.Booked || result.TradeID != sibling.TradeID {
			t.Fatal("fresh unaffected sibling did not book during unresolved conflict", result, err)
		}

		// Use a new connection pool to lose exactly the acknowledgement of
		// the successful hold COMMIT, without rolling PostgreSQL back. A
		// repeat must recognize the same native hold and leave cursor/credit
		// history unchanged before removing the local fence.
		cfg, err := pgx.ParseConfig(dsn + runtimeRole)
		if err != nil {
			t.Fatal(err)
		}
		drop := &conflictAckLoss{Connector: stdlib.GetConnector(*cfg)}
		lossDB := sql.OpenDB(drop)
		defer lossDB.Close()
		replay := usdcstore.Store{DB: lossDB, Fence: watch.Fence}
		if tried, err := replay.ReconcileOne(ctx); !tried || !errors.Is(err, scanner.ErrFinality) || !drop.lost.Load() {
			t.Fatal("verified lost COMMIT did not reconcile original typed evidence", tried, err)
		}
		if watch.Fence.Blocked(a) || watch.Fence.Blocked(b) {
			t.Fatal("confirmed native hold left obsolete memory fence")
		}
		fact(db, "2", "SELECT count(*)::text FROM huetix_m0.usdc_scan_incidents WHERE tx_hash=$1 AND ordinal=$2", queued.TxHash, queued.Ordinal)
		fact(db, "1", "SELECT count(*)::text FROM huetix_m0.usdc_inbox WHERE tx_hash=$1 AND ordinal=$2 AND incident", queued.TxHash, queued.Ordinal)
		fact(db, "2", `SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors WHERE incident
		  AND ((recipient,height,block_hash)=($1,105,$2) OR (recipient,height,block_hash)=($3,101,$4))`,
			a, header(105).Hash, b, header(101).Hash)
		if result, err := cold.Process(ctx, key(queued)); err != nil || result.Disposition != settlement.Incident {
			t.Fatal("native hold did not survive restart", result, err)
		}
		fact(db, "1", "SELECT count(*)::text FROM huetix_m0.callback_outbox WHERE trade_id=$1", sibling.TradeID)
		fact(db, "1", "SELECT count(*)::text FROM huetix_m0.payment_effects")
		t.Log("three PG timeouts retain known proof; staged and in-flight A blocked, cold denied, sibling paid, lost COMMIT reconciled once")
		return
	}

	release()
	result := <-check
	if result.err != nil || result.result.Disposition != settlement.Booked || result.result.TradeID != first.TradeID {
		t.Fatal("consumer that acquired the prior cursor first did not serialize normally", result)
	}
	if err := <-held; !errors.Is(err, scanner.ErrFinality) {
		t.Fatal("conflict was not durably held after the serialized consumer", err)
	}
	fact(mig, "3", "SELECT last_value::text FROM huetix_m0.fixture_conflict_try")
	fact(db, "2", "SELECT count(*)::text FROM huetix_m0.usdc_scan_incidents WHERE kind='canonical_key_conflict' AND tx_hash=$1", original.TxHash)
	fact(db, "2", `SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors
	  WHERE incident AND ((recipient,height,block_hash)=($1,105,$2) OR (recipient,height,block_hash)=($3,101,$4))`,
		a, header(105).Hash, b, header(101).Hash)
	fact(db, "1", "SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors WHERE NOT incident AND recipient=$1 AND height=106", c)
	fact(db, "0", "SELECT count(*)::text FROM huetix_m0.usdc_inbox WHERE project_id=$1", pb)
	fact(db, "1", `SELECT count(*)::text FROM huetix_m0.usdc_inbox
	  WHERE project_id=$1 AND tx_hash=$2 AND ordinal=$3 AND recipient=$4 AND NOT incident`, pa, original.TxHash, original.Ordinal, a)
	priorBody := ""
	if err := db.QueryRowContext(ctx, "SELECT encode(signed_body,'hex') FROM huetix_m0.callback_outbox WHERE trade_id=$1", first.TradeID).Scan(&priorBody); err != nil || priorBody == "" {
		t.Fatal("first committed immutable outbox missing", err)
	}

	for _, e := range []scanner.Event{original, queued} {
		result, err := consumer.Process(ctx, key(e))
		if err != nil || result.Disposition != settlement.Incident {
			t.Fatal("held scope accepted queued/stale work", result, err)
		}
	}
	fact(db, "paid", "SELECT status FROM huetix_m0.orders WHERE trade_id=$1", first.TradeID)
	fact(db, "waiting", "SELECT status FROM huetix_m0.orders WHERE trade_id=$1", second.TradeID)
	fact(db, "1", "SELECT count(*)::text FROM huetix_m0.payment_effects")
	fact(db, "1", "SELECT count(*)::text FROM huetix_m0.callback_outbox")
	fact(db, priorBody, "SELECT encode(signed_body,'hex') FROM huetix_m0.callback_outbox WHERE trade_id=$1", first.TradeID)
	if err := watch.CommitObservations(ctx, cursor(c, 106), header(107), nil, true); err != nil {
		t.Fatal("unrelated project could not advance", err)
	}
	t.Log("cross-cohort conflict serializes with live PG consumer; first 40001 retried; held pending work cannot book, prior Paid/outbox unchanged")
}
