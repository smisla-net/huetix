package gateway_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

type stockBNBCommitCase struct {
	statement string
	commit    bool
	attempts  atomic.Int32
	readback  func() error
	seen      chan error
}

type stockBNBCommitConnector struct {
	driver.Connector
	active atomic.Pointer[stockBNBCommitCase]
}

func (f *stockBNBCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c, err := f.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &stockBNBCommitConn{Conn: c, fault: f}, nil
}

type stockBNBCommitConn struct {
	driver.Conn
	fault *stockBNBCommitConnector
	tx    *stockBNBCommitTx
}

func (c *stockBNBCommitConn) QueryContext(ctx context.Context, s string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, s, args)
}

func (c *stockBNBCommitConn) ExecContext(ctx context.Context, s string, args []driver.NamedValue) (driver.Result, error) {
	r, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, s, args)
	if err == nil && c.tx != nil {
		f := c.fault.active.Load()
		if f != nil && strings.Contains(s, f.statement) {
			c.tx.target = f
		}
	}
	return r, err
}

func (c *stockBNBCommitConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
	if err != nil {
		return nil, err
	}
	c.tx = &stockBNBCommitTx{Tx: tx, conn: c}
	return c.tx, nil
}

type stockBNBCommitTx struct {
	driver.Tx
	conn   *stockBNBCommitConn
	target *stockBNBCommitCase
}

func (tx *stockBNBCommitTx) Rollback() error {
	tx.conn.tx = nil
	return tx.Tx.Rollback()
}

func (tx *stockBNBCommitTx) Commit() error {
	tx.conn.tx = nil
	f := tx.target
	if f == nil || f.attempts.Add(1) != 1 {
		return tx.Tx.Commit()
	}
	// Both cases return the same transport error. Neither the issuer nor
	// consumer can know the outcome of the real PG transaction until readback.
	var err error
	if f.commit {
		err = tx.Tx.Commit()
	} else {
		err = tx.Tx.Rollback()
	}
	if err != nil {
		f.seen <- err
		return err
	}
	f.seen <- f.readback()
	return driver.ErrBadConn
}

func (f *stockBNBCommitConnector) run(t *testing.T, stmt string, committed bool, beforeReadback func() error, call func()) {
	t.Helper()
	c := &stockBNBCommitCase{statement: stmt, commit: committed, readback: beforeReadback, seen: make(chan error, 1)}
	f.active.Store(c)
	defer f.active.Store(nil)
	call()
	select {
	case err := <-c.seen:
		if err != nil {
			t.Fatal("independent database session observed an invalid COMMIT boundary", err)
		}
	default:
		t.Fatal("fault was not applied to the actual write transaction")
	}
	if c.attempts.Load() != 1 {
		t.Fatal("after an ambiguous acknowledgement the operation automatically committed again", c.attempts.Load())
	}
}

func testStockBNBCommitAmbiguity(t *testing.T, ctx context.Context, db *sql.DB, fixtureDSN string,
	cfg gateway.HTTPConfig, login func(*httptest.Server) runtimeClient, storedProject bnbJoinProject,
	pilot bnbstore.GrossPilot, source *bnbsource.Client, chain *joinNativeChain) {
	t.Helper()
	pg, err := pgx.ParseConfig(fixtureDSN)
	if err != nil {
		t.Fatal("fixture connector refused", err)
	}
	fault := &stockBNBCommitConnector{Connector: stdlib.GetConnector(*pg)}
	subject := sql.OpenDB(fault)
	defer subject.Close()
	w, err := gateway.NewWorkers(db, "")
	if err != nil {
		t.Fatal(err)
	}
	var quoteCalls atomic.Int32
	err = w.ConfigureBNBForTest(pilot, source, true, func(context.Context) (bnbstore.NativeQuote, error) {
		quoteCalls.Add(1)
		return bnbstore.NativeQuote{Method: bnbJoinNet, RateUSDPerAsset: "600", SourceVersion: bnbstore.NativeQuoteSource, ObservedAt: time.Now().UTC()}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	payments, observer := w.BNBCommitFixtureForTest(subject)
	if err := observer.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	// The earlier fixture's writer is already stopped. The real worker
	// steps are driven synchronously so they cannot consume the injected fault.
	chain.mu.Lock()
	chain.codeOff = false
	chain.mu.Unlock()
	chain.next()
	if n, err := observer.Step(ctx); err != nil || n != 1 {
		t.Fatalf("ordinary observer did not certify one fresh synthetic block: %d %v", n, err)
	}
	handler, err := gateway.NewHTTP(db, cfg, payments)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := login(server)
	type issued struct {
		trade string
		raw   uint64
	}
	makeIssue := func(ref, usd string, committed bool) issued {
		t.Helper()
		body := map[string]string{"external_order_id": ref, "amount": usd, "trade_type": bnbJoinNet}
		before := quoteCalls.Load()
		want := "0:0"
		httpStatus := 503
		if committed {
			want = "1:1"
			httpStatus = 200 // authenticated exact readback, not a second Create
		}
		orderReserve := func() error {
			var got string
			err := db.QueryRowContext(ctx, `SELECT count(*)::text||':'||count(r.trade_id)::text
			   FROM huetix_m0.orders o LEFT JOIN huetix_m0.bnb_amount_reservations r ON r.trade_id=o.trade_id
			   WHERE (o.project_id,o.external_order_id,o.method)=($1,$2,'bsc.bnb')`, storedProject.id, ref).Scan(&got)
			if err != nil || got != want {
				return fmt.Errorf("orders/reserves = %s, want %s: %v", got, want, err)
			}
			return nil
		}
		var raw []byte
		fault.run(t, "INSERT INTO huetix_m0.bnb_amount_reservations", committed, orderReserve, func() {
			raw, _ = client.request("POST", ownerOrigin, storedProject.path()+"/payments", body, "", httpStatus)
		})
		if quoteCalls.Load() != before+1 {
			t.Fatal("ambiguous Create unexpectedly repeated the quote")
		}
		if err := orderReserve(); err != nil {
			t.Fatal(err)
		}
		if !committed {
			if decode(t, raw).Error.Code != "payment_unconfirmed" {
				t.Fatal("actually rolled back Create did not report unknown publication")
			}
			// Separate deliberate retry by the same authorized client is
			// allowed only after independent readback found no previous intent.
			raw, _ = client.request("POST", ownerOrigin, storedProject.path()+"/payments", body, "", 201)
			want = "1:1"
			if err := orderReserve(); err != nil {
				t.Fatal(err)
			}
		}
		trade := field(t, decode(t, raw), "trade_id")
		before = quoteCalls.Load()
		replay, _ := client.request("POST", ownerOrigin, storedProject.path()+"/payments", body, "", 200)
		if field(t, decode(t, replay), "trade_id") != trade || quoteCalls.Load() != before {
			t.Fatal("exact same-reference readback minted a second invoice or quote")
		}
		info, _ := client.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": trade}, "", 200)
		wei, err := strconv.ParseUint(field(t, decode(t, info), "actual_amount_raw"), 10, 64)
		if err != nil || wei == 0 {
			t.Fatal("missing exact saved native amount")
		}
		return issued{trade, wei}
	}
	first := makeIssue("fixture-native-commit-confirmed", "0.02", true)
	second := makeIssue("fixture-native-commit-rolled-back", "0.03", false)
	bnbJoinEqual(t, ctx, db, "3:3", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||
	     (SELECT count(*) FROM huetix_m0.bnb_amount_reservations)`)
	t.Log("ordinary HTTPS BNB Create: committed readback and genuine rollback distinguished; one reserve per exact intent")

	chain.next(joinNativeTx{storedProject.address, "0x", first.raw, "0x1"}, joinNativeTx{storedProject.address, "0x", second.raw, "0x1"})
	chain.mu.Lock()
	height := chain.head
	chain.mu.Unlock()
	gate := time.NewTimer(1050 * time.Millisecond)
	select {
	case <-gate.C:
	case <-ctx.Done():
		gate.Stop()
		t.Fatal(ctx.Err())
	}
	if n, err := observer.Step(ctx); err != nil || n != 1 {
		t.Fatalf("receipt staging did not use the ordinary observer: %d %v", n, err)
	}
	bnbJoinEqual(t, ctx, db, "2", `SELECT count(*)::text FROM huetix_m0.bnb_observations WHERE block_height=$1`, height)
	consume := func(i int, invoice issued, committed bool) {
		t.Helper()
		hash := bnbTx(height, uint64(i))
		eventID := "bsc.bnb:56:" + hash
		compare := func(paid bool) (string, error) {
			var got, digest string
			err := db.QueryRowContext(ctx, `SELECT status||':'||
			   (SELECT count(*) FROM huetix_m0.bnb_settlement_results WHERE tx_hash=$3 AND trade_id=$1 AND paid_event_id=$2)||':'||
			   (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1 AND event_id=$2 AND bnb_typed)||':'||
			   (SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND event_id=$2),
			   COALESCE((SELECT encode(sha256(signed_body),'hex') FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND event_id=$2),'')
			   FROM huetix_m0.orders WHERE trade_id=$1`, invoice.trade, eventID, hash).Scan(&got, &digest)
			want := "waiting:0:0:0"
			if paid {
				want = "paid:1:1:1"
			}
			if err != nil || got != want || (paid && len(digest) != 64) || (!paid && digest != "") {
				return "", fmt.Errorf("payment/disposition/effect/outbox = %s, want %s: %v", got, want, err)
			}
			return digest, nil
		}
		var during string
		var result bnbstore.NativeResult
		var consumeErr error
		fault.run(t, "INSERT INTO huetix_m0.bnb_settlement_results", committed, func() error {
			var err error
			during, err = compare(committed)
			return err
		}, func() {
			result, consumeErr = (bnbstore.Consumer{DB: subject}).Process(ctx, hash)
		})
		fresh := bnbstore.Consumer{DB: db}
		if !committed {
			if !errors.Is(consumeErr, settlement.ErrUnknownCommit) || result != (bnbstore.NativeResult{}) {
				t.Fatalf("actually rolled back consumer did not report unknown cleanly: %+v %v", result, consumeErr)
			}
			bnbJoinEqual(t, ctx, db, "0", `SELECT count(*)::text FROM huetix_m0.bnb_settlement_results WHERE tx_hash=$1`, hash)
			result, consumeErr = fresh.Process(ctx, hash)
		}
		if consumeErr != nil || result.Disposition != settlement.Booked || result.TradeID != invoice.trade ||
			result.EventID != eventID || result.ProjectID != storedProject.id {
			t.Fatalf("exact committed evidence was not recovered: %+v %v", result, consumeErr)
		}
		written, err := compare(true)
		if err != nil || committed && written != during {
			t.Fatalf("ambiguous result altered the frozen signature digest: %v", err)
		}
		if replay, err := fresh.Process(ctx, hash); err != nil || replay != result {
			t.Fatalf("reopened consumer did not return the immutable original disposition: %+v %v", replay, err)
		}
		after, err := compare(true)
		if err != nil || after != written {
			t.Fatalf("replay mutated frozen callback bytes: %v", err)
		}
	}
	consume(0, first, true)
	consume(1, second, false)
	bnbJoinEqual(t, ctx, db, "3:3:3", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb' AND status='paid')||':'||
	   (SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed)||':'||
	   (SELECT count(*) FROM huetix_m0.callback_outbox WHERE event_id LIKE 'bsc.bnb:56:%')`)
	t.Log("stock BNB settlement: actual COMMIT/lost answer and actual rollback/no effects, exact readback/replay on a different connection")
}
