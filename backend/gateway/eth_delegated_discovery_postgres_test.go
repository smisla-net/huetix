//go:build linux

package gateway_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

func TestEthereumDelegatedDiscoveryStorePG(t *testing.T) {
	testEthereumDelegatedDiscoveryStorePG(t, false)
}

func TestEthereumDelegatedDiscoveryWorkerPG(t *testing.T) {
	testEthereumDelegatedDiscoveryStorePG(t, true)
}

type delegatedQueueBlockFixture struct {
	head   ethsource.Heads
	ranges []ethnative.DelegatedDiscovery
	calls  int
}

func (f *delegatedQueueBlockFixture) Heads(context.Context) (ethsource.Heads, error) {
	return f.head, nil
}
func (f *delegatedQueueBlockFixture) DiscoverDelegated(_ context.Context, final, anchor ethsource.Header, to int64, recipients []string) (ethnative.DelegatedDiscovery, error) {
	if final != f.head.Finalized || len(recipients) != 2 || f.calls >= len(f.ranges) ||
		to != f.ranges[f.calls].End.Height || to <= anchor.Height {
		return ethnative.DelegatedDiscovery{}, ethsource.ErrEvidence
	}
	out := f.ranges[f.calls]
	f.calls++
	return out, nil
}

func testEthereumDelegatedDiscoveryStorePG(t *testing.T, workerOnly bool) {
	if os.Getenv("HUETIX_ETH_PG_FIXTURE") != "loopback-only-v1" {
		t.Skip("requires disposable Ethereum PostgreSQL runner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const role = "eth_fixture_runtime"
	dsn := func(role string) string {
		return "postgres://" + role + "@127.0.0.1:5432/huetix_ethereum_fixture?sslmode=disable"
	}
	open := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, dsn(role))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var safe bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_setting('server_version_num')='180006'
          AND current_database()='huetix_ethereum_fixture' AND inet_server_addr()='127.0.0.1'::inet
          AND coalesce(shobj_description(d.oid,'pg_database')='huetix-test:ethereum:isolated-v1',false)
          AND to_regnamespace('huetix_m0') IS NULL FROM pg_database d WHERE d.datname=current_database()`, role).Scan(&safe)
		if err != nil || !safe {
			t.Fatal("refusing nonvirgin or unmarked PostgreSQL", err)
		}
		return db
	}
	migrator, db := open("eth_fixture_migrate"), open(role)
	steps := gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if err := database.Migrate(ctx, migrator, role, steps); err != nil {
		t.Fatal(err)
	}

	type project struct{ id, enrollment, recipient, trade string }
	a := project{"prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "enroll_a", "0x" + strings.Repeat("a", 40), "trade_a"}
	b := project{"prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "enroll_b", "0x" + strings.Repeat("b", 40), "trade_b"}
	const raw = "50000000000000"
	sender := "0x" + strings.Repeat("f", 40)
	stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	if workerOnly {
		stamp = time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	}

	hash := func(n int64) string { return fmt.Sprintf("0x%064x", n) }
	header := func(height, elapsed int64) ethsource.Header {
		return ethsource.Header{Height: height, Hash: hash(height), Time: stamp.Unix() + elapsed}
	}
	h100, h101, h102, h103 := header(100, 0), header(101, 1), header(102, 2), header(103, 3)
	final := header(120, 60)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	seedOrder := func(p project, trade, state string, enrollment any) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		q := `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
 quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,eth_recipient_hex,
 eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile,eth_delegated_enrollment_id)
 VALUES($1,$2,$1,'ethereum.eth',$3::text::numeric,0.10,'ethereum-native-micro-allocation-v1','kraken-spot-eth-usd-eth-v1',
 $4,'https://checkout.example.test/pay/fixture',1,$4,$5,$6,$7,$7,100,2000,0.000050,0,0.000050,'epusdt-ethereum-v1',$8)`
		if _, err := tx.ExecContext(ctx, q, trade, p.id, raw, stamp, stamp.Add(20*time.Minute), state, p.recipient, enrollment); err != nil {
			t.Fatal(err)
		}
		if enrollment != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_delegated_order(trade_id,project_id,recipient_hex,raw,enrollment_id)
 VALUES($1,$2,$3,$4::text::numeric,$5)`, trade, p.id, p.recipient, raw, enrollment); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []project{a, b} {
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')", p.id)
		exec("INSERT INTO huetix_m0.eth_recipients(project_id,recipient_hex,recipient_display) VALUES($1,$2,$2)", p.id, p.recipient)
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile)
 VALUES($1,1,'https://receiver.example.test/hook','only-disposable-fixture','epusdt-ethereum-v1')`, p.id)
		exec(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash,native_cursor_time)
 VALUES('ethereum.eth',$1,100,100,$2,$3)`, p.recipient, h100.Hash, h100.Time)
		exec(`INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code)
 VALUES($1,$2,$3,$4)`, p.enrollment, p.id, p.recipient, "0xef0100"+strings.Repeat("1", 40))
		exec(`INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time)
 VALUES($1,100,100,$2,$3)`, p.enrollment, h100.Hash, h100.Time)
	}
	seedOrder(a, a.trade, "expired", a.enrollment) // discovery attaches timely tx even after wall-clock expiry
	seedOrder(b, b.trade, "waiting", b.enrollment)
	seedOrder(a, "ordinary_a", "waiting", nil) // same immutable amount/window, absent sidecar

	makeStore := func(db *sql.DB, cap int) *ethdelegated.PGDiscoveryStore {
		t.Helper()
		s, err := ethdelegated.NewPGDiscoveryStore(db, cap)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := makeStore(db, 1)
	ev := func(p project, h ethsource.Header, n int64) ethnative.Event {
		return ethnative.Event{TxHash: hash(n), To: p.recipient, From: sender, Raw: raw,
			Height: h.Height, BlockHash: h.Hash, Time: h.Time, Type: 2, GasLimit: 30000, TxIndex: 1}
	}
	discovery := func(h ethsource.Header, events ...ethnative.Event) ethnative.DelegatedDiscovery {
		return ethnative.DelegatedDiscovery{End: h, Candidates: events}
	}
	checkDB := func(p project, want ethsource.Header, n int) error {
		var got ethsource.Header
		var count int
		err := db.QueryRowContext(ctx, `SELECT w.cursor_height,w.cursor_hash,w.cursor_time,
 (SELECT count(*) FROM huetix_m0.eth_delegated_fact f JOIN huetix_m0.eth_delegated_job j USING(tx_id)
  WHERE (f.enrollment_id,f.project_id,f.trade_id,f.recipient_hex,f.raw)=(w.enrollment_id,$2,$3,$4,$5::text::numeric))
 FROM huetix_m0.eth_delegated_watch w WHERE enrollment_id=$1`, p.enrollment, p.id, p.trade, p.recipient, raw).Scan(&got.Height, &got.Hash, &got.Time, &count)
		if err != nil || got != want || n != count {
			return fmt.Errorf("got header/count %v/%d want %v/%d: %v", got, count, want, n, err)
		}
		return nil
	}
	ensure := func(p project, h ethsource.Header, n int) {
		t.Helper()
		if err := checkDB(p, h, n); err != nil {
			t.Fatal(err)
		}
	}
	if workerOnly {
		firstA, firstB := ev(a, h101, 5001), ev(b, h101, 5002)
		firstB.TxIndex = 2
		src := &delegatedQueueBlockFixture{head: ethsource.Heads{Finalized: h101, Latest: header(130, 120)}, ranges: []ethnative.DelegatedDiscovery{
			discovery(h101, firstA, firstB), discovery(h102, ev(a, h102, 5003)),
		}}
		w, e := ethdelegated.NewDiscoveryWorker(db, src, 1)
		if e != nil {
			t.Fatal(e)
		}
		conflict := firstB
		conflict.TxHash = firstA.TxHash
		src.ranges[0] = discovery(h101, firstA, conflict)
		bad, e := w.Step(ctx, nil)
		if !errors.Is(e, ethsource.ErrEvidence) || len(bad) != 0 {
			t.Fatalf("malformed cross-scope cohort was partially published: %+v %v", bad, e)
		}
		ensure(a, h100, 0)
		ensure(b, h100, 0)
		src.calls = 0
		src.ranges[0] = discovery(h101, firstA, firstB)
		progress, e := w.Step(ctx, nil) // delegated new issuance OFF; prior orders still scan.
		if e != nil || len(progress) != 2 || src.calls != 1 {
			t.Fatalf("cohort did not share a single finalized block read: %d/%d %v", len(progress), src.calls, e)
		}
		ensure(a, h101, 1)
		ensure(b, h101, 1)
		src.head.Finalized = h102
		progress, e = w.Step(ctx, nil)
		if !errors.Is(e, ethdelegated.ErrDiscoveryBacklog) || len(progress) != 1 || progress[0].EnrollmentID != b.enrollment || src.calls != 2 {
			t.Fatalf("scoped proof backlog stopped another project: %+v %v calls=%d", progress, e, src.calls)
		}
		ensure(a, h101, 1)
		ensure(b, h102, 1)
		t.Log("two existing enrollments discovered while new issuance OFF, one shared full-block cohort, A saturated scope retained and B advanced")
		return
	}

	first := ev(a, h101, 1001)
	unsupported := first
	unsupported.TxHash, unsupported.From, unsupported.TxIndex = hash(2001), first.To, 2
	unsupported.Disposition, unsupported.Reason = ethnative.Unsupported, "self_transfer"
	rA := discovery(h101, first)
	rA.Unsupported = []ethnative.Event{unsupported}
	mismatch := rA
	mismatch.Unsupported[0].TxIndex = 1
	if got, err := s.CommitRange(ctx, a.enrollment, h100, final, mismatch); !errors.Is(err, ethsource.ErrEvidence) || got.End != (ethsource.Header{}) {
		t.Fatal("duplicate canonical position accepted", got, err)
	}
	rA.Unsupported[0].TxIndex = 2
	if got, err := s.CommitRange(ctx, a.enrollment, h100, final, rA); err != nil || got.End != h101 || got.Queued != 1 || got.Unsupported != 1 {
		t.Fatal("exact timely A discovery", got, err)
	}
	ensure(a, h101, 1)
	if got, err := s.CommitRange(ctx, a.enrollment, h100, final, rA); err != nil || !got.Replayed || got.Known != 1 || got.Queued != 0 {
		t.Fatal("exact replay does not duplicate", got, err)
	}
	changed := first
	changed.From = "0x" + strings.Repeat("e", 40)
	for _, broken := range []ethnative.DelegatedDiscovery{discovery(h101, changed), discovery(h101)} {
		if got, err := s.CommitRange(ctx, a.enrollment, h100, final, broken); !errors.Is(err, ethsource.ErrEvidence) || got.End != (ethsource.Header{}) {
			t.Fatal("conflicting replay cannot certify old end", got, err)
		}
	}
	if got, err := s.CommitRange(ctx, a.enrollment, h100, final, discovery(h102)); !errors.Is(err, ethdelegated.ErrDiscoveryStale) || got.End != (ethsource.Header{}) {
		t.Fatal("stale anchor advanced", got, err)
	}
	second := ev(a, h102, 1002)
	if got, err := s.CommitRange(ctx, a.enrollment, h101, final, discovery(h102, second)); !errors.Is(err, ethdelegated.ErrDiscoveryBacklog) || got.End != (ethsource.Header{}) {
		t.Fatal("scoped cap did not roll back both fact and watch", got, err)
	}
	ensure(a, h101, 1)
	if got, err := s.CommitRange(ctx, b.enrollment, h100, final, discovery(h101, ev(a, h101, 1200))); !errors.Is(err, ethsource.ErrEvidence) || got.End != (ethsource.Header{}) {
		t.Fatal("foreign recipient advanced B", got, err)
	}
	if got, err := s.CommitRange(ctx, b.enrollment, h100, final, discovery(h101, ev(b, h101, 1201))); err != nil || got.End != h101 || got.Queued != 1 {
		t.Fatal("A cap blocked B", got, err)
	}
	ensure(b, h101, 1)
	if got, err := s.CommitRange(ctx, a.enrollment, h101, final, discovery(h102)); err != nil || got.End != h102 || got.Queued != 0 {
		t.Fatal("confirmed empty range while old proof owed", got, err)
	}
	ensure(a, h102, 1)

	// Reuse the production fixture's actual PostgreSQL commit fault: both
	// committed and rolled back executions lose the acknowledgement.
	cfg, err := pgx.ParseConfig(dsn(role))
	if err != nil {
		t.Fatal(err)
	}
	fault := &stockBNBCommitConnector{Connector: stdlib.GetConnector(*cfg)}
	faulted := sql.OpenDB(fault)
	defer faulted.Close()
	ws := makeStore(faulted, 10)
	for _, committed := range []bool{true, false} {
		p, start, end, id := a, h102, h103, int64(1003)
		if !committed {
			p, start, end, id = b, h101, h102, 1202
		}
		r := discovery(end, ev(p, end, id))
		wantHead, wantN := start, 1
		if committed {
			wantHead, wantN = end, 2
		}
		var got ethdelegated.DiscoveryCommit
		var runErr error
		fault.run(t, "UPDATE huetix_m0.eth_delegated_watch SET cursor_height", committed, func() error {
			return checkDB(p, wantHead, wantN)
		}, func() {
			got, runErr = ws.CommitRange(ctx, p.enrollment, start, final, r)
		})
		if committed {
			if runErr != nil || !got.RecoveredCommit || got.End != end {
				t.Fatal("committed ack loss not reconciled", got, runErr)
			}
		} else {
			if !errors.Is(runErr, ethdelegated.ErrDiscoveryUnknownCommit) || got.End != (ethsource.Header{}) {
				t.Fatal("rolled-back ack loss claimed successful checkpoint", got, runErr)
			}
			if got, err := makeStore(db, 10).CommitRange(ctx, p.enrollment, start, final, r); err != nil || got.End != end || got.Queued != 1 {
				t.Fatal("rolled back range not retriable", got, err)
			}
			ensure(p, end, 2)
		}
	}

	// A separately held/malformed/ambiguous cohort cannot move the cursor.
	seedOrder(b, "other_b", "waiting", b.enrollment)
	if got, err := makeStore(db, 10).CommitRange(ctx, b.enrollment, h102, final, discovery(h103, ev(b, h103, 1301))); !errors.Is(err, ethsource.ErrEvidence) || got.End != (ethsource.Header{}) {
		t.Fatal("ambiguous exact amount should not queue", got, err)
	}
	ensure(b, h102, 2)
	exec(`UPDATE huetix_m0.eth_delegated_watch SET held=true WHERE enrollment_id=$1`, b.enrollment)
	if got, err := s.CommitRange(ctx, b.enrollment, h102, final, discovery(h103)); !errors.Is(err, ethdelegated.ErrDiscoveryHeld) || got.End != (ethsource.Header{}) {
		t.Fatal("held enrollment advanced", got, err)
	}
	exec(`UPDATE huetix_m0.eth_delegated_watch SET held=false WHERE enrollment_id=$1`, b.enrollment)
	expiredEnd := header(104, 1200)
	if got, err := makeStore(db, 10).CommitRange(ctx, b.enrollment, h102, header(121, 1260), discovery(expiredEnd, ev(b, expiredEnd, 1301))); err != nil || got.Unmatched != 1 || got.Queued != 0 {
		t.Fatal("payment at exact expires boundary was not unmatched", got, err)
	}
	ensure(b, expiredEnd, 2)
	var untouched int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.eth_scan_watch w JOIN huetix_m0.orders o ON o.eth_recipient_hex=w.recipient_hex
 WHERE o.trade_id='ordinary_a' AND o.status='waiting' AND o.eth_delegated_enrollment_id IS NULL AND w.cursor_height=100
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.payment_effects) AND NOT EXISTS(SELECT 1 FROM huetix_m0.callback_outbox)`).Scan(&untouched); err != nil || untouched != 1 {
		t.Fatal("ordinary watch/order or effects changed", untouched, err)
	}
	t.Log("stock delegated discovery: exact finite window, atomic fact+job+cursor, distinct A/B, scoped cap, empty/replay, malformed/ambiguous reject, real committed+rolled-back ACK loss and old ordinary profile preserved")
}
