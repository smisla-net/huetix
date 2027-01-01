//go:build linux

package gateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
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

const debtRole = "usdc_fixture_runtime"

func openUSDCDebtFixture(t *testing.T, ctx context.Context, steps []database.Step) (db, mig *sql.DB, fault *stockBNBCommitConnector) {
	t.Helper()
	if os.Getenv("HUETIX_USDC_DEBT_PG_FIXTURE") != "loopback-only-v1" {
		t.Skip("use marked offline debt test fixture")
	}
	dsn := func(role string) string {
		return "postgres://" + role + "@127.0.0.1:5432/huetix_usdc_disposable?sslmode=disable"
	}
	open := func(role string) *sql.DB {
		t.Helper()
		var connection, err = database.Open(ctx, dsn(role))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		var isolated bool
		err = connection.QueryRowContext(ctx, `SELECT current_user=$1 AND current_setting('server_version_num')='180006'
		 AND inet_server_addr()='127.0.0.1'::inet AND to_regnamespace('huetix_m0') IS NULL
		 AND current_database()='huetix_usdc_disposable'
		 AND coalesce(shobj_description(oid,'pg_database')='huetix-test:bsc-usdc',false)
		 FROM pg_database WHERE datname=current_database()`, role).Scan(&isolated)
		if err != nil || !isolated {
			t.Fatal("refusing nonvirgin or unmarked local PostgreSQL", err)
		}
		return connection
	}
	mig, db = open("usdc_fixture_migration"), open(debtRole)
	if err := database.Migrate(ctx, mig, debtRole, steps); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn(debtRole))
	if err != nil {
		t.Fatal(err)
	}
	return db, mig, &stockBNBCommitConnector{Connector: stdlib.GetConnector(*cfg)}
}

type debtTestWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func debtExec(t *testing.T, q debtTestWriter, ctx context.Context, text string, args ...any) {
	t.Helper()
	if _, err := q.ExecContext(ctx, text, args...); err != nil {
		t.Fatal(err)
	}
}

func debtProject(t *testing.T, db *sql.DB, ctx context.Context, name string, anchor scanner.Header) (project, recipient string) {
	t.Helper()
	project, recipient = "prj_"+strings.Repeat(name, 32), "0x"+strings.Repeat(name, 40)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')`, project)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,100)`, recipient, project)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile)
	 VALUES($1,1,'https://merchant.example.org/hook','synthetic-only-merchant-key',$2)`, project, usdcstore.CallbackProfile)
	debtExec(t, db, ctx, `UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, project, recipient)
	if err := (usdcstore.Store{DB: db}).Register(ctx, project, recipient, anchor); err != nil {
		t.Fatal("register", err)
	}
	return project, recipient
}

func debtHex(n uint64) string { return fmt.Sprintf("0x%064x", n) }

func debtEvent(recipient string, h scanner.Header, n uint64) scanner.Event {
	pad := func(addr string) string { return "0x" + strings.Repeat("0", 24) + addr[2:] }
	from := "0x" + strings.Repeat("f", 40)
	return scanner.Event{ChainID: 56, TxHash: debtHex(n), Contract: usdcstore.Contract, Recipient: recipient, From: from,
		Topics: []string{scanner.Transfer, pad(from), pad(recipient)}, Data: debtHex(1), RawAmount: "1", BlockHash: h.Hash,
		BlockHeight: h.Height, BlockTime: h.Time}
}

func TestDisposableUSDCPreviewDebtAtomicPG(t *testing.T) {
	testUSDCPreviewDebtAtomicPG(t, gateway.USDCRuntimeMigrations(true))
}
func TestDisposableUSDCPreviewDebtStackedPG(t *testing.T) {
	testUSDCPreviewDebtAtomicPG(t, gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true))
}
func testUSDCPreviewDebtAtomicPG(t *testing.T, old []database.Step) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	db, mig, fault := openUSDCDebtFixture(t, ctx, old)
	subject := sql.OpenDB(fault)
	defer subject.Close()
	debt := append(slices.Clone(old), gateway.USDCPreviewDebtMigration())
	now := uint64(time.Now().Unix())
	head := func(height uint64) scanner.Header {
		return scanner.Header{Height: height, Hash: debtHex(height), Time: now + height - 99}
	}
	a, addrA := debtProject(t, db, ctx, "a", head(99))
	b, addrB := debtProject(t, db, ctx, "b", head(99))
	// Reuse unchanged stock staging, consumer and readback with restricted role.
	stock := usdcstore.Store{DB: db}
	consumer := usdcstore.Consumer{DB: db}
	key := func(e scanner.Event) settlement.Key {
		return settlement.Key{ChainID: e.ChainID, TxHash: e.TxHash, Ordinal: e.Ordinal}
	}
	stage := func(target *sql.DB, h scanner.Header, events ...scanner.Event) error {
		cursors, err := stock.Snapshot(ctx)
		if err != nil {
			return err
		}
		return (usdcstore.Store{DB: target}).CommitObservations(ctx, cursors, h, events, true)
	}
	settle := func(e scanner.Event, expected settlement.Disposition) {
		t.Helper()
		if result, err := consumer.Process(ctx, key(e)); err != nil || result.Disposition != expected {
			t.Fatalf("stock consumer result=%v err=%v want=%s", result, err, expected)
		}
	}
	if err := stage(db, head(100)); err != nil {
		t.Fatal(err)
	}
	issue := func(project, external string) usdcstore.Invoice {
		t.Helper()
		issuer := usdcstore.Issuer{DB: db, CheckoutOrigin: "https://checkout.example.org",
			OpenReadiness: func(context.Context, usdcstore.IssueTarget) (usdcstore.IssueLease, error) {
				return func(usdcstore.IssueBoundary) func() { return func() {} }, nil
			},
			Quote: func(context.Context) (usdcstore.Quote, error) {
				return usdcstore.Quote{RateUSDPerUSDC: "1",
					SourceVersion: "fixture", ObservedAt: time.Now()}, nil
			},
		}
		v, created, err := issuer.CreateAuthorized(ctx, project, orderstore.Intent{ExternalOrderID: external, PriceUSD: "0.10"},
			func(context.Context, *sql.Tx, string) error { return nil })
		if !created || err != nil {
			t.Fatal("issue", created, err)
		}
		return v
	}
	pay := func(e scanner.Event, order usdcstore.Invoice) scanner.Event {
		t.Helper()
		units, err := strconv.ParseUint(order.RawAmount, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		e.RawAmount, e.Data = order.RawAmount, debtHex(units)
		return e
	}
	previous := issue(a, "previous")
	past := pay(debtEvent(addrA, head(101), 7001), previous)
	if err := stage(db, head(101), past); err != nil {
		t.Fatal(err)
	}
	settle(past, settlement.Booked)
	readFrozen := func(trade string) []byte {
		t.Helper()
		var body []byte
		if err := db.QueryRowContext(ctx, "SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1", trade).Scan(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	original := readFrozen(previous.TradeID)
	unpaidA := debtEvent(addrA, head(102), 7002)
	if err := stage(db, head(102), unpaidA); err != nil {
		t.Fatal(err)
	}
	// Before the migration takes its table fence a stock-shaped restricted
	// writer is already committing B's staged receipt/cursor. Its snapshot
	// must become backfill input, never disappear between scan and triggers.
	bOrder := issue(b, "retained-b")
	unpaidB := pay(debtEvent(addrB, head(103), 7003), bOrder)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	id, _ := key(unpaidB).ID()
	topics, _ := json.Marshal(unpaidB.Topics)
	debtExec(t, tx, ctx, `INSERT INTO huetix_m0.usdc_inbox
	 (event_id,chain_id,tx_hash,ordinal,contract,topics,data,sender,project_id,recipient,raw_amount,
	  block_hash,block_height,block_time,tx_index,global_index)
	 VALUES($1,56,$2,0,$3,$4::jsonb,$5,$6,$7,$8,$9::numeric,$10,103,$11,0,0)`,
		id, unpaidB.TxHash, unpaidB.Contract, string(topics), unpaidB.Data, unpaidB.From, b, addrB, unpaidB.RawAmount, unpaidB.BlockHash, unpaidB.BlockTime)
	debtExec(t, tx, ctx, `UPDATE huetix_m0.usdc_scan_cursors SET height=103,block_hash=$2,block_time=$3 WHERE recipient=$1`, addrB, unpaidB.BlockHash, unpaidB.BlockTime)
	// The write fence is itself bounded. DDL must not persist if acquisition
	// is cancelled; prove the original binary's schema profile still exact.
	notAcquired := slices.Clone(debt)
	notAcquired[len(notAcquired)-1].DDL = strings.Replace(notAcquired[len(notAcquired)-1].DDL, "lock_timeout = '3s'", "lock_timeout = '100ms'", 1)
	if e := database.Migrate(ctx, mig, debtRole, notAcquired); e == nil || !strings.Contains(e.Error(), "55P03") {
		t.Fatal("expected isolated DDL fence timeout", e)
	}
	if e := database.CheckRuntime(ctx, db, old); e != nil || gateway.USDCPreviewDebtIdle(ctx, db, nil) {
		t.Fatal("timed-out append left a sidecar or changed old profile", e)
	}
	contended := make(chan error, 1)
	go func() { contended <- database.Migrate(ctx, mig, debtRole, debt) }()
	// Observe real lock contention on the migration's role before committing.
	for deadline := time.Now().Add(2 * time.Second); ; {
		var waiting bool
		err = mig.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE usename=current_user
		 AND wait_event_type='Lock' AND query LIKE '%LOCK TABLE huetix_m0.usdc_inbox%')`).Scan(&waiting)
		if err != nil || time.Now().After(deadline) {
			t.Fatal("did not observe migration fence", err)
		}
		if waiting {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-contended; err != nil {
		t.Fatal("online fenced backfill", err)
	}
	if err := database.CheckRuntime(ctx, db, debt); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, old); err == nil {
		t.Fatal("an old profile bypassed exact schema guard")
	}
	// Ordinary boot remains explicitly unmodified and debt is read-only.
	deny := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Fatal("runtime could mutate projection or invoke trigger", err)
		}
	}
	deny("DELETE FROM huetix_m0.usdc_preview_debt")
	deny("SELECT huetix_m0.usdc_preview_debt_stage()")
	counts := func(want int, recipient string) error {
		var got int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.usdc_preview_debt WHERE ($1='' OR recipient=$1)`, recipient).Scan(&got)
		if err != nil || got != want {
			return fmt.Errorf("debt %s: got=%d want=%d error=%v", recipient, got, want, err)
		}
		return nil
	}
	checkCount := func(want int, recipient string) {
		t.Helper()
		if err := counts(want, recipient); err != nil {
			t.Fatal(err)
		}
	}
	checkCount(2, "")
	if !bytes.Equal(original, readFrozen(previous.TradeID)) || gateway.USDCPreviewDebtIdle(ctx, db, nil) {
		t.Fatal("original outbox changed or genuine pending hidden")
	}
	// B really commits but its first response is lost. Stock readback and the
	// sidecar must observe exactly the same result from another connection.
	var result settlement.Result
	fault.run(t, "INSERT INTO huetix_m0.settlement_results", true, func() error { return counts(0, addrB) }, func() {
		result, err = (usdcstore.Consumer{DB: subject}).Process(ctx, key(unpaidB))
	})
	if err != nil || result.Disposition != settlement.Booked {
		t.Fatal("committed B result did not reconcile", result, err)
	}
	bFrozen := readFrozen(bOrder.TradeID)
	settle(unpaidB, settlement.Booked)
	if !bytes.Equal(bFrozen, readFrozen(bOrder.TradeID)) {
		t.Fatal("B replay changed callback")
	}
	checkCount(1, addrA)
	if gateway.USDCPreviewDebtIdle(ctx, db, nil) || !gateway.USDCPreviewDebtIdle(ctx, db, []string{addrA}) {
		t.Fatal("A transient hold must remain pending without hiding healthy B")
	}

	if gateway.USDCPreviewDebtIdle(ctx, db, []string{addrA, addrB}) {
		t.Fatal("everything held is not proof that any candidate can preview")
	}

	// Existing stock USDT finalization on the same global key is not a USDC
	// terminal fact. An ordinary unmatched disposition goes through this same
	// shared table and must neither raise an error nor retire the USDC row.
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
	 block_hash,block_height,block_time,tx_index,global_index,state)
	 SELECT chain_id,tx_hash,ordinal,$2,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,'pending'
	 FROM huetix_m0.usdc_inbox WHERE tx_hash=$1`, unpaidA.TxHash, scanner.USDT)
	legacy, err := settlement.NewWorker(db, func(context.Context, settlement.Event, settlement.Order, []byte) ([]byte, error) {
		return nil, errors.New("unexpected legacy signing")
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := legacy.Process(ctx, key(unpaidA)); err != nil || v.Disposition != settlement.Unmatched {
		t.Fatal("stock USDT failed", v, err)
	}
	checkCount(1, addrA)
	settle(unpaidA, settlement.Incident)
	checkCount(1, addrA)
	if !gateway.USDCPreviewDebtIdle(ctx, db, nil) {
		t.Fatal("persisted A dispute hid B")
	}
	// Use B's current watch only to advance another stock exact receipt.
	h := head(104)
	cold := debtEvent(addrB, h, 7004)
	var writeErr error
	fault.run(t, "INSERT INTO huetix_m0.usdc_inbox", false, func() error { return counts(0, addrB) }, func() {
		writeErr = stage(subject, h, cold)
	})
	if !errors.Is(writeErr, usdcstore.ErrUnknownCommit) {
		t.Fatal("rolled back staging falsely returned success", writeErr)
	}
	if err := stage(db, h, cold); err != nil {
		t.Fatal("retry after rolled back stage", err)
	}
	checkCount(1, addrB)
	fault.run(t, "INSERT INTO huetix_m0.settlement_results", false, func() error { return counts(1, addrB) }, func() {
		_, writeErr = (usdcstore.Consumer{DB: subject}).Process(ctx, key(cold))
	})
	if !errors.Is(writeErr, settlement.ErrUnknownCommit) {
		t.Fatal("rolled back disposition falsely returned success", writeErr)
	}
	settle(cold, settlement.Unmatched)
	checkCount(0, addrB)
	// A real committed staging transaction also returns the established
	// unknown-COMMIT error. A newly constructed stock store reads the exact
	// saved cursor; the retained obligation is processed, not rediscovered.
	h, committed := head(105), debtEvent(addrB, head(105), 7005)
	fault.run(t, "INSERT INTO huetix_m0.usdc_inbox", true, func() error { return counts(1, addrB) }, func() {
		writeErr = stage(subject, h, committed)
	})
	if !errors.Is(writeErr, usdcstore.ErrUnknownCommit) {
		t.Fatal("staging must report an ambiguous acknowledgement", writeErr)
	}
	fresh, e := (usdcstore.Store{DB: db}).Snapshot(ctx)
	if e != nil || len(fresh) != 1 || fresh[0].Recipient != addrB || fresh[0].Height != h.Height || fresh[0].Hash != h.Hash {
		t.Fatal("restart did not recover the exact staged boundary", fresh, e)
	}
	settle(committed, settlement.Unmatched)
	checkCount(0, addrB)
	if !gateway.USDCPreviewDebtIdle(ctx, db, nil) {
		t.Fatal("no financial work after fresh retry")
	}
	// An exact prior disposition may exist before a staged row is imported.
	// Simulate the historical import order under the normal restricted role.
	// The new insert hook must not manufacture a due row for this key.
	imported := debtEvent(addrB, h, 7006)
	importID, _ := key(imported).ID()
	rawTopics, _ := json.Marshal(imported.Topics)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
	 block_hash,block_height,block_time,tx_index,global_index,state)
	 VALUES(56,$1,0,$2,$3::jsonb,$4,$5,$6,1,$7,$8,$9,0,0,'usdc_recorded')`, imported.TxHash, imported.Contract,
		string(rawTopics), imported.Data, imported.From, addrB, imported.BlockHash, imported.BlockHeight, imported.BlockTime)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition)
	 VALUES(56,$1,0,'unmatched')`, imported.TxHash)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.usdc_inbox
	 (event_id,chain_id,tx_hash,ordinal,contract,topics,data,sender,project_id,recipient,raw_amount,
	  block_hash,block_height,block_time,tx_index,global_index)
	 VALUES($1,56,$2,0,$3,$4::jsonb,$5,$6,$7,$8,1,$9,$10,$11,0,0)`, importID, imported.TxHash,
		imported.Contract, string(rawTopics), imported.Data, imported.From, b, addrB, imported.BlockHash, imported.BlockHeight, imported.BlockTime)
	settle(imported, settlement.Unmatched)
	checkCount(0, addrB)
	t.Log("populated migration waited for writer; exact A/B debt recovered; original frozen body preserved; stock USDT conflict and A hold preserved; B commit/lost ACK and rolled-back staging/disposition recovered without duplicate effect")
}

func TestDisposableUSDCPreviewDebtHistoryPG(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	db, mig, _ := openUSDCDebtFixture(t, ctx, gateway.USDCRuntimeMigrations(true))
	n, err := strconv.Atoi(os.Getenv("HUETIX_USDC_DEBT_HISTORY"))
	if err != nil || n != 150000 && n != 250000 {
		t.Fatal("requires bounded fixture count 150000 or 250000")
	}
	a, addr := debtProject(t, db, ctx, "a", scanner.Header{Height: 99, Hash: debtHex(99), Time: uint64(time.Now().Unix())})
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.usdc_inbox
	 (chain_id,tx_hash,ordinal,event_id,contract,topics,data,sender,recipient,project_id,raw_amount,
	  block_hash,block_height,block_time,tx_index,global_index)
	 SELECT 56,'0x'||repeat(md5(i::text),2),0,repeat(md5(i::text),2),$1,
	 jsonb_build_array($5::text,'0x'||repeat('0',24)||substring($7::text FROM 3),'0x'||repeat('0',24)||substring($2::text FROM 3)),
	 $4,$7,$2,$3,
	 1,$4,100,17,0,0 FROM generate_series(1,$6::int) i`,
		usdcstore.Contract, addr, a, debtHex(1), scanner.Transfer, n, "0x"+strings.Repeat("f", 40))
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
	 block_hash,block_height,block_time,tx_index,global_index,state)
	 SELECT chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,'usdc_recorded'
	 FROM huetix_m0.usdc_inbox`)
	debtExec(t, db, ctx, `INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition)
	 SELECT chain_id,tx_hash,ordinal,'unmatched' FROM huetix_m0.usdc_inbox`)
	for _, tbl := range []string{"usdc_inbox", "inbox", "settlement_results"} {
		debtExec(t, mig, ctx, "ANALYZE huetix_m0."+tbl)
	}
	oldRead := func() (time.Duration, error) {
		before := time.Now()
		var pending bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT FROM huetix_m0.usdc_inbox u JOIN huetix_m0.usdc_scan_cursors w USING(project_id,recipient)
 WHERE u.contract=$1 AND NOT u.incident AND NOT w.incident
 AND NOT EXISTS(SELECT FROM huetix_m0.settlement_results o JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
   WHERE (o.chain_id,o.tx_hash,o.ordinal)=(u.chain_id,u.tx_hash,u.ordinal) AND i.contract=$1))`, usdcstore.Contract).Scan(&pending)
		if pending {
			t.Fatal("synthetic terminal history considered payable")
		}
		return time.Since(before), err
	}
	elapsed, err := oldRead()
	if err != nil {
		t.Fatal(err)
	}
	steps := append(gateway.USDCRuntimeMigrations(true), gateway.USDCPreviewDebtMigration())
	begin := time.Now()
	if err := database.Migrate(ctx, mig, debtRole, steps); err != nil {
		t.Fatal(err)
	}
	backfill := time.Since(begin)
	var retained, debt int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.usdc_inbox),
	 (SELECT count(*) FROM huetix_m0.usdc_preview_debt)`).Scan(&retained, &debt); err != nil || retained != n || debt != 0 {
		t.Fatal("terminal history loss/copy", retained, debt, err)
	}
	var max time.Duration
	for range 30 {
		begin = time.Now()
		if !gateway.USDCPreviewDebtIdle(ctx, db, nil) {
			t.Fatal("idle read was not proved within its 100ms bound")
		}
		if used := time.Since(begin); used > max {
			max = used
		}
	}
	t.Logf("terminal events=%d old idle read=%s transactional backfill=%s sidecar idle 30 queries max=%s", n, elapsed, backfill, max)
}
