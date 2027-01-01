package bnbstore_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

const (
	projectA = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	projectB = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	projectC = "prj_cccccccccccccccccccccccccccccccc"
	addressA = "0x1111111111111111111111111111111111111111"
	addressB = "0x2222222222222222222222222222222222222222"
	addressC = "0x3333333333333333333333333333333333333333"
	sender   = "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	at       = 1796364900
	rawA     = "18446744073709551617"
	rawB     = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
)

func hash(n uint64) string { return fmt.Sprintf("0x%064x", n) }
func tag(n uint64) string  { return fmt.Sprintf("0x%x", n) }

func createPG(t *testing.T, ctx context.Context) (admin, db *sql.DB, runtime *pgx.ConnConfig) {
	t.Helper()
	dsn := os.Getenv("HUETIX_BNBSTORE_DISPOSABLE_PG")
	if dsn == "" {
		t.Skip("requires an explicit disposable loopback PostgreSQL")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || cfg.Host != "127.0.0.1" || cfg.Database != "huetix_bnbstore_disposable" {
		t.Fatal("test requires a fresh local huetix_bnbstore_disposable database")
	}
	admin = stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = admin.Close() })
	var empty bool
	err = admin.QueryRowContext(ctx, `SELECT current_database()='huetix_bnbstore_disposable'
AND (SELECT setting FROM pg_settings WHERE name='server_version_num')::int BETWEEN 180000 AND 189999
AND to_regnamespace('huetix_m0') IS NULL AND NOT EXISTS (
  SELECT 1 FROM pg_roles WHERE rolname='huetix_bnb_test_runtime')`).Scan(&empty)
	if err != nil || !empty {
		t.Fatal("dedicated virgin PostgreSQL 18 fixture required", err)
	}
	mustExec(t, ctx, admin, "CREATE ROLE huetix_bnb_test_runtime LOGIN PASSWORD 'fixture-native-bnb-only'")
	stock := gateway.Migrations()
	bnb := bnbstore.Migration()
	for _, step := range stock {
		if step.Name == bnb.Name || strings.Contains(step.DDL, "bnb_observations") {
			t.Fatal("isolated draft must not register the new migration")
		}
	}
	if err := database.Migrate(ctx, admin, "huetix_bnb_test_runtime", stock); err != nil {
		t.Fatal("stock migration:", err)
	}
	var tableAbsent bool
	if err := admin.QueryRowContext(ctx, `SELECT to_regclass('huetix_m0.bnb_scan_state') IS NULL`).Scan(&tableAbsent); err != nil || !tableAbsent {
		t.Fatal("stock runtime created native BNB state", err)
	}
	steps := append(append([]database.Step(nil), stock...), bnb)
	for i := 0; i < 2; i++ {
		if err := database.Migrate(ctx, admin, "huetix_bnb_test_runtime", steps); err != nil {
			t.Fatal("append-only disposable migration:", err)
		}
	}
	runtime = cfg.Copy()
	runtime.User, runtime.Password = "huetix_bnb_test_runtime", "fixture-native-bnb-only"
	db = stdlib.OpenDB(*runtime)
	t.Cleanup(func() { _ = db.Close() })
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal("limited native runtime fixture:", err)
	}
	mustExec(t, ctx, db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES
($1,'fixture-owner','A'),($2,'fixture-owner','B'),($3,'fixture-owner','C')`, projectA, projectB, projectC)
	mustExec(t, ctx, db, `INSERT INTO huetix_m0.recipients(address,project_id) VALUES
($1,$2),($3,$4),($5,$6)`, addressA, projectA, addressB, projectB, addressC, projectC)
	return admin, db, runtime
}

func mustExec(t *testing.T, ctx context.Context, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
		t.Fatal(err)
	}
}

type sourceFixture struct {
	head       bnbsource.Header
	txs        []map[string]any
	beforeFull func(context.Context) error
}

func (f sourceFixture) Call(ctx context.Context, method string, params []any) (json.RawMessage, error) {
	switch method {
	case "eth_chainId":
		if len(params) == 0 {
			return json.RawMessage(`"0x38"`), nil
		}
	case "eth_getBlockByNumber":
		if len(params) == 2 && (params[0] == "finalized" || params[0] == tag(f.head.Height)) {
			body := map[string]any{"number": tag(f.head.Height), "timestamp": tag(f.head.Timestamp),
				"hash": f.head.Hash, "parentHash": f.head.ParentHash, "transactions": []string{}}
			if params[1] == true {
				if f.beforeFull != nil {
					if err := f.beforeFull(ctx); err != nil {
						return nil, err
					}
				}
				body["transactions"] = f.txs
			}
			return json.Marshal(body)
		}
	case "eth_getBlockTransactionCountByHash":
		if len(params) == 1 && params[0] == f.head.Hash {
			return json.Marshal(tag(uint64(len(f.txs))))
		}
	case "eth_getTransactionReceipt":
		if len(params) == 1 {
			for _, tx := range f.txs {
				if tx["hash"] == params[0] {
					return json.Marshal(map[string]any{"transactionHash": tx["hash"], "blockHash": tx["blockHash"],
						"blockNumber": tx["blockNumber"], "transactionIndex": tx["transactionIndex"], "from": tx["from"],
						"to": tx["to"], "status": "0x1", "gasUsed": "0x5208", "logs": []any{}, "contractAddress": nil})
				}
			}
		}
	case "eth_getCode":
		if len(params) == 2 {
			m, ok := params[1].(map[string]any)
			if ok && m["requireCanonical"] == true && (m["blockHash"] == f.head.Hash || m["blockHash"] == f.head.ParentHash) {
				return json.RawMessage(`"0x"`), nil
			}
		}
	}
	return nil, errors.New("fixture refused RPC evidence")
}

func header(n uint64) bnbsource.Header {
	return bnbsource.Header{Height: n, Hash: hash(n), ParentHash: hash(n - 1), Timestamp: at + n}
}

func inputTx(h bnbsource.Header, index uint64, recipient, value string) map[string]any {
	return map[string]any{"hash": hash(h.Height*100 + index + 1), "blockHash": h.Hash, "blockNumber": tag(h.Height),
		"transactionIndex": tag(index), "from": sender, "to": recipient, "value": value, "input": "0x", "chainId": "0x38"}
}

func bound(t *testing.T, ctx context.Context, c *bnbsource.Client) bnbsource.Boundary {
	t.Helper()
	b, err := c.Bound(ctx)
	if err != nil {
		t.Fatal("source boundary:", err)
	}
	return b
}

func snapshot(t *testing.T, ctx context.Context, s bnbstore.Store) bnbstore.Snapshot {
	t.Helper()
	v, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal("get snapshot:", err)
	}
	return v
}

func register(t *testing.T, ctx context.Context, s bnbstore.Store, project, recipient string) bnbstore.Watch {
	t.Helper()
	w, err := s.Register(ctx, project, recipient)
	if err != nil {
		t.Fatal("register BNB watch:", err)
	}
	return w
}

func expectCommit(t *testing.T, ctx context.Context, s bnbstore.Store, snap bnbstore.Snapshot, b bnbsource.CoveredBlock,
	newly bool, want error) {
	t.Helper()
	got, err := s.CommitBlock(ctx, snap, b)
	if got != newly || !errors.Is(err, want) {
		t.Fatalf("commit BNB height %d: %v/%v, wanted %v/%v", b.Header.Height, got, err, newly, want)
	}
}

func assertNativeState(t *testing.T, ctx context.Context, db *sql.DB, height, observed, generation int) {
	t.Helper()
	var h, n, g, other int
	err := db.QueryRowContext(ctx, `
SELECT height,watch_generation,(SELECT count(*) FROM huetix_m0.bnb_observations),
       (SELECT count(*) FROM huetix_m0.orders) + (SELECT count(*) FROM huetix_m0.scan_cursors) +
       (SELECT count(*) FROM huetix_m0.inbox) + (SELECT count(*) FROM huetix_m0.payment_effects) +
       (SELECT count(*) FROM huetix_m0.callback_outbox)
FROM huetix_m0.bnb_scan_state WHERE singleton`).Scan(&h, &g, &n, &other)
	if err != nil || h != height || n != observed || g != generation || other != 0 {
		t.Fatalf("state height/watches/observations/other = %d/%d/%d/%d, %v", h, g, n, other, err)
	}
}

func TestBNBStoreDisposablePGFullSourceAndCASSemantics(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, db, runtime := createPG(t, ctx)
	s := bnbstore.Store{DB: db}
	if _, err := s.Snapshot(ctx); !errors.Is(err, bnbstore.ErrUninitialized) {
		t.Fatal("new store had a cursor before qualification:", err)
	}
	if err := s.Initialize(ctx, bnbsource.Boundary{}); !errors.Is(err, bnbstore.ErrInvalid) {
		t.Fatal("unverified boundary admitted", err)
	}
	initial := bound(t, ctx, bnbsource.NewVerifier(sourceFixture{head: header(100)}))
	if err := s.Initialize(ctx, initial); err != nil {
		t.Fatal("bootstrap:", err)
	}
	aWatch := register(t, ctx, s, projectA, addressA)
	if aWatch.StartHeight != 101 || aWatch.StartParentHash != hash(100) {
		t.Fatalf("incorrect durable start: %+v", aWatch)
	}
	if _, err := s.Register(ctx, projectA, addressB); !errors.Is(err, bnbstore.ErrUnknownWatch) {
		t.Fatal("cross-project watch accepted:", err)
	}
	stale := snapshot(t, ctx, s)
	h := header(101)
	rows := []map[string]any{
		inputTx(h, 0, addressA, "0x10000000000000001"),
		inputTx(h, 1, addressB, "0xffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"),
	}
	readerStarted, allowRead := make(chan struct{}), make(chan struct{})
	f := sourceFixture{head: h, txs: rows, beforeFull: func(ctx context.Context) error {
		close(readerStarted)
		select {
		case <-allowRead:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	reader := bnbsource.NewVerifier(f)
	firstBoundary := bound(t, ctx, reader)
	type readResult struct {
		block bnbsource.CoveredBlock
		err   error
	}
	result := make(chan readResult, 1)
	go func() {
		b, err := reader.ReadBlock(ctx, firstBoundary, stale.Anchor, stale.Addresses())
		result <- readResult{block: b, err: err}
	}()
	select {
	case <-readerStarted:
	case <-ctx.Done():
		t.Fatal("did not reach the in-flight full block read")
	}
	bWatch := register(t, ctx, s, projectB, addressB)
	close(allowRead)
	if bWatch.StartHeight != 101 || bWatch.StartParentHash != hash(100) {
		t.Fatal("new watch skipped an in-flight block:", bWatch)
	}
	first := <-result
	if first.err != nil || len(first.block.Events) != 1 || first.block.Events[0].Recipient != addressA {
		t.Fatal("old source snapshot was not A-only:", first.block, first.err)
	}
	expectCommit(t, ctx, s, stale, first.block, false, bnbstore.ErrStale)
	assertNativeState(t, ctx, db, 100, 0, 2)

	both := snapshot(t, ctx, s)
	validator := bnbsource.NewVerifier(sourceFixture{head: h, txs: rows})
	paymentBlock, err := validator.ReadBlock(ctx, bound(t, ctx, validator), both.Anchor, both.Addresses())
	if err != nil || len(paymentBlock.Events) != 2 {
		t.Fatalf("native source evidence for two watches: %+v %v", paymentBlock, err)
	}
	tampered := both
	tampered.Watches = append([]bnbstore.Watch(nil), both.Watches...)
	tampered.Watches[0].ProjectID = projectB
	expectCommit(t, ctx, s, tampered, paymentBlock, false, bnbstore.ErrConflict)
	skip := paymentBlock
	skip.Header.Height++
	expectCommit(t, ctx, s, both, skip, false, bnbstore.ErrInvalid)
	assertNativeState(t, ctx, db, 100, 0, 2)

	expectCommit(t, ctx, s, both, paymentBlock, true, nil)
	assertNativeState(t, ctx, db, 101, 2, 2)
	for i, item := range []struct{ project, recipient, raw string }{{projectA, addressA, rawA}, {projectB, addressB, rawB}} {
		var project, address, raw, method string
		var chain int
		err := db.QueryRowContext(ctx, `SELECT project_id,recipient,trunc(raw_wei)::text,chain_id,method
FROM huetix_m0.bnb_observations WHERE tx_hash=$1`, paymentBlock.Events[i].TxHash).
			Scan(&project, &address, &raw, &chain, &method)
		if err != nil || project != item.project || address != item.recipient || raw != item.raw ||
			chain != 56 || method != "bsc.bnb" {
			t.Fatalf("native bigint/owner/identity readback %s/%s/%s/%d/%s, %v", project, address, raw, chain, method, err)
		}
	}

	// A separate connection after an ACK/restart can distinguish an
	// identical committed block from a payload change at the same height.
	reopened := stdlib.OpenDB(*runtime)
	defer reopened.Close()
	restored := bnbstore.Store{DB: reopened}
	expectCommit(t, ctx, restored, both, paymentBlock, false, nil)
	changed := paymentBlock
	changed.Events = append([]bnbsource.Event(nil), paymentBlock.Events...)
	changed.Events[0].RawAmount = "2"
	expectCommit(t, ctx, restored, both, changed, false, bnbstore.ErrConflict)
	omitted := paymentBlock
	omitted.Events = omitted.Events[1:]
	expectCommit(t, ctx, restored, both, omitted, false, bnbstore.ErrConflict)
	if err := restored.Initialize(ctx, initial); err != nil {
		t.Fatal("original bootstrap did not converge:", err)
	}
	if err := restored.Initialize(ctx, bound(t, ctx, validator)); !errors.Is(err, bnbstore.ErrConflict) {
		t.Fatal("attempted bootstrap to a newer final head rewound state:", err)
	}
	if got := register(t, ctx, restored, projectA, addressA); got != aWatch {
		t.Fatalf("original watch was moved: %+v -> %+v", aWatch, got)
	}
	cWatch := register(t, ctx, restored, projectC, addressC)
	if cWatch.StartHeight != 102 || cWatch.StartParentHash != hash(101) {
		t.Fatal("new late watch ignored actual current cursor:", cWatch)
	}
	expectCommit(t, ctx, restored, both, paymentBlock, false, nil)
	assertNativeState(t, ctx, db, 101, 2, 3)

	next := snapshot(t, ctx, restored)
	nextHeader := header(102)
	bad := bnbsource.CoveredBlock{Header: nextHeader, Transactions: 2, Events: []bnbsource.Event{
		{ChainID: 56, Method: "bsc.bnb", TxHash: hash(4100), Height: 102, BlockHash: nextHeader.Hash, Timestamp: nextHeader.Timestamp,
			TxIndex: 0, Sender: sender, Recipient: addressA, RawAmount: "1"},
		{ChainID: 56, Method: "bsc.bnb", TxHash: paymentBlock.Events[0].TxHash, Height: 102, BlockHash: nextHeader.Hash, Timestamp: nextHeader.Timestamp,
			TxIndex: 1, Sender: sender, Recipient: addressB, RawAmount: "2"},
	}}
	expectCommit(t, ctx, restored, next, bad, false, bnbstore.ErrConflict)
	assertNativeState(t, ctx, db, 101, 2, 3)
	emptySource := bnbsource.NewVerifier(sourceFixture{head: nextHeader, txs: []map[string]any{}})
	empty, err := emptySource.ReadBlock(ctx, bound(t, ctx, emptySource), next.Anchor, next.Addresses())
	if err != nil {
		t.Fatal("source empty block:", err)
	}
	expectCommit(t, ctx, restored, next, empty, true, nil)
	empty.Events = []bnbsource.Event{}
	expectCommit(t, ctx, restored, next, empty, false, nil)
	expectCommit(t, ctx, restored, both, paymentBlock, false, bnbstore.ErrStale)
	assertNativeState(t, ctx, db, 102, 2, 3)

	for _, tc := range []struct{ name, method, project, raw, state string }{
		{"foreign project", "bsc.bnb", projectB, "1", "23503"},
		{"unsupported method", "usdt.bep20", projectA, "1", "23514"},
		{"not integer", "bsc.bnb", projectA, "1.2", "23514"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_observations
(chain_id,method,tx_hash,block_height,block_hash,block_time,tx_index,sender,recipient,project_id,raw_wei)
VALUES(56,$1,$2,999,$3,$4,0,$5,$6,$7,$8::text::numeric)`,
				tc.method, hash(99901), hash(999), at, sender, addressA, tc.project, tc.raw)
			assertPGCode(t, err, tc.state)
		})
	}
	for _, stmt := range []string{
		"UPDATE huetix_m0.bnb_watch SET start_height=1",
		"UPDATE huetix_m0.bnb_observations SET raw_wei=1",
		"DELETE FROM huetix_m0.bnb_observations",
	} {
		_, err := db.ExecContext(ctx, stmt)
		assertPGCode(t, err, "42501")
	}
	// PostgreSQL really commits the third watch's block before a fixture
	// connector loses the acknowledgement. An independent normal connection
	// can observe the one durable observation and retry the exact block.
	lostHead := header(103)
	lostSource := bnbsource.NewVerifier(sourceFixture{head: lostHead, txs: []map[string]any{
		inputTx(lostHead, 0, addressC, "0x10000000000000001"),
	}})
	lostPrior := snapshot(t, ctx, restored)
	lostBlock, err := lostSource.ReadBlock(ctx, bound(t, ctx, lostSource), lostPrior.Anchor, lostPrior.Addresses())
	if err != nil || len(lostBlock.Events) != 1 {
		t.Fatalf("last source block not verified: %+v %v", lostBlock, err)
	}
	interrupted := &lostAckConnector{Connector: stdlib.GetConnector(*runtime)}
	interrupted.armed.Store(true)
	withLostAck := sql.OpenDB(interrupted)
	defer withLostAck.Close()
	expectCommit(t, ctx, bnbstore.Store{DB: withLostAck}, lostPrior, lostBlock, false, bnbstore.ErrCommitUnknown)
	if interrupted.armed.Load() {
		t.Fatal("fixture did not lose an actual successful PostgreSQL COMMIT")
	}
	assertNativeState(t, ctx, db, 103, 3, 3)
	expectCommit(t, ctx, restored, lostPrior, lostBlock, false, nil)
	assertNativeState(t, ctx, db, 103, 3, 3)

	// Read the digest from storage, rather than implicitly considering any
	// same-head replay successful because its current block hash matches.
	mustExec(t, ctx, admin, `UPDATE huetix_m0.bnb_scan_state
SET last_digest=decode(repeat('00',32),'hex') WHERE singleton`)
	expectCommit(t, ctx, restored, lostPrior, lostBlock, false, bnbstore.ErrConflict)
	assertNativeState(t, ctx, db, 103, 3, 3)

}

type lostAckConnector struct {
	driver.Connector
	armed atomic.Bool
}

func (c *lostAckConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &lostAckConn{Conn: conn, armed: &c.armed}, nil
}

type lostAckConn struct {
	driver.Conn
	armed *atomic.Bool
}

func (c *lostAckConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &lostAckTx{Tx: tx, armed: c.armed}, nil
}

func (c *lostAckConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *lostAckConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

type lostAckTx struct {
	driver.Tx
	armed *atomic.Bool
}

func (t *lostAckTx) Commit() error {
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	if t.armed.Swap(false) {
		return errors.New("fixture lost the acknowledgement after successful COMMIT")
	}
	return nil
}

func assertPGCode(t *testing.T, err error, want string) {
	t.Helper()
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != want {
		t.Fatalf("SQL result %v, wanted %s", err, want)
	}
}

func TestMalformedBNBEvidenceIsRejectedBeforeAnyStoreIO(t *testing.T) {
	snapshot := bnbstore.Snapshot{Anchor: header(100).Anchor(), BlockTime: header(100).Timestamp, Generation: 1,
		Watches: []bnbstore.Watch{{ProjectID: projectA, Recipient: addressA, StartHeight: 101, StartParentHash: hash(100)}}}
	for _, tc := range []struct {
		name string
		edit func(*bnbsource.Event)
	}{
		{"other chain", func(e *bnbsource.Event) { e.ChainID = 1 }},
		{"token", func(e *bnbsource.Event) { e.Method = "usdc.bep20" }},
		{"fractional wei", func(e *bnbsource.Event) { e.RawAmount = "1.0001" }},
		{"maximum overflow", func(e *bnbsource.Event) { e.RawAmount = rawB + "0" }},
		{"unwatched", func(e *bnbsource.Event) { e.Recipient = addressB }},
		{"self", func(e *bnbsource.Event) { e.Sender = e.Recipient }},
		{"outside tx count", func(e *bnbsource.Event) { e.TxIndex = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := header(101)
			ev := bnbsource.Event{ChainID: 56, Method: bnbsource.Method, TxHash: hash(700), BlockHash: h.Hash,
				Height: h.Height, Timestamp: h.Timestamp, TxIndex: 0, Recipient: addressA, Sender: sender, RawAmount: rawA}
			tc.edit(&ev)
			b := bnbsource.CoveredBlock{Header: h, Transactions: 1, Events: []bnbsource.Event{ev}}
			expectCommit(t, context.Background(), bnbstore.Store{}, snapshot, b, false, bnbstore.ErrInvalid)
		})
	}
}
