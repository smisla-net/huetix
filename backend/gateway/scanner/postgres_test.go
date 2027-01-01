package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Only run against a caller-created disposable database with this exact name.
// Never apply migrations to an existing Huetix schema.
func TestDisposablePGCursorInbox(t *testing.T) {
	dsn := os.Getenv("HUETIX_R4_DISPOSABLE_PG")
	if dsn == "" {
		t.Skip("dedicated temporary PostgreSQL not configured")
	}
	db, e := sql.Open("pgx", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var ok bool
	if e = db.QueryRowContext(ctx, `SELECT current_database()='huetix_scanner_disposable' AND to_regnamespace('huetix_m0') IS NULL`).Scan(&ok); e != nil || !ok {
		t.Fatal("expected a fresh disposable database", e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`CREATE SCHEMA huetix_m0; CREATE TABLE huetix_m0.recipients(address text PRIMARY KEY,project_id text NOT NULL,start_height bigint); CREATE TABLE huetix_m0.orders(recipient text NOT NULL)`)
	exec(SchemaSQL)
	t.Run("BSC USDT cursor alignment", func(t *testing.T) { checkPGUSDTAlignment(t, ctx, db) })
	t.Run("BSC USDT deferred index range", func(t *testing.T) { checkPGUSDTIndexRetry(t, ctx, db) })
	exec(`INSERT INTO huetix_m0.recipients VALUES($1,'new',NULL),($2,'legacy',NULL)`, a, b)
	exec(`INSERT INTO huetix_m0.orders VALUES ($1)`, b)
	p := PGStore{db}
	if e = p.RegisterNew(ctx, hd(10)); e != nil {
		t.Fatal(e)
	}
	var old sql.NullInt64
	if e = db.QueryRowContext(ctx, `SELECT start_height FROM huetix_m0.recipients WHERE address=$1`, b).Scan(&old); e != nil || old.Valid {
		t.Fatal("jumped past issued order", old, e)
	}
	cs, e := p.Snapshot(ctx)
	if e != nil || len(cs) != 1 || cs[0].Recipient != a || cs[0].Height != 10 {
		t.Fatal(cs, e)
	}
	var orders int
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.orders`).Scan(&orders); e != nil || orders != 1 {
		t.Fatal("scanner issued order", e, orders)
	}
	f, _, s := fixture()
	f.table = f.table[1:]
	f.receipt.Logs = f.receipt.Logs[:2]
	s.Store = p
	f.err = ErrUnavailable
	ok, e = s.Step(ctx)
	if ok || !errors.Is(e, ErrUnavailable) {
		t.Fatal(ok, e)
	}
	var gapLo, gapHi uint64
	var reason string
	if e = db.QueryRowContext(ctx, `SELECT gap_from,gap_to,last_error FROM huetix_m0.scan_cursors WHERE recipient=$1`, a).Scan(&gapLo, &gapHi, &reason); e != nil || gapLo != 11 || gapHi != 12 || reason == "" {
		t.Fatal(gapLo, gapHi, reason, e)
	}
	f.err = nil
	ok, e = s.Step(ctx)
	if !ok || e != nil {
		t.Fatal(e)
	}
	var n, ord, hi int
	if e = db.QueryRowContext(ctx, `SELECT count(*),min(ordinal),max(block_height) FROM huetix_m0.inbox`).Scan(&n, &ord, &hi); e != nil || n != 1 || ord != 1 || hi != 11 {
		t.Fatal(n, ord, hi, e)
	}
	if e = p.CommitRange(ctx, cs, hd(12), nil); !errors.Is(e, ErrStale) {
		t.Fatalf("unknown commit retry: %v", e)
	}
	// Replay fixture: replay the same durable finalized occurrence. An identical
	// replay converges; a payload conflict freezes that range without overwriting.
	exec(`UPDATE huetix_m0.scan_cursors SET height=10,block_hash=$1 WHERE recipient=$2`, hd(10).Hash, a)
	t.Run("same lane restores its range without another receipt", func(t *testing.T) {
		provePGUSDTGrowerOnReplay(t, ctx, db, f.table[0], f.receipt)
	})
	exec(`UPDATE huetix_m0.scan_cursors SET height=10,block_hash=$1 WHERE recipient=$2`, hd(10).Hash, a)
	f.table[0].Data = "0x0000000000000000000000000000000000000000000000000000000000000009"
	f.receipt.Logs[1].Data = f.table[0].Data
	t.Run("unestablished conflicting replay rolls back new and existing evidence", func(t *testing.T) {
		cs, err := p.Snapshot(ctx)
		if err != nil || len(cs) != 1 || cs[0].Recipient != a || cs[0].Height != 10 {
			t.Fatal(cs, err)
		}
		projected, err := observed(f.table[0], map[string]bool{a: true}, 11, 12)
		if err != nil {
			t.Fatal(err)
		}
		conflicting := projected.event
		conflicting.Ordinal = 1
		conflicting.BlockTime = hd(11).Time
		inserted := conflicting
		inserted.TxHash = hd(98).Hash
		inserted.Ordinal = 4
		err = (PinnedPass{NewAdmission: true}).GuardStore(p).CommitRange(ctx, cs, hd(12), []Event{inserted, conflicting})
		if !errors.Is(err, ErrAdmissionContradiction) || errors.Is(err, ErrFinality) {
			t.Fatal("candidate was not rejected", err)
		}
		var events, incidents int
		var height uint64
		var cursorHeld, inboxHeld bool
		var storedRaw, state string
		err = db.QueryRowContext(ctx, `SELECT c.height,c.incident,i.incident,i.raw_amount::text,i.state,
         (SELECT count(*) FROM huetix_m0.inbox),(SELECT count(*) FROM huetix_m0.scan_incidents)
         FROM huetix_m0.scan_cursors c JOIN huetix_m0.inbox i ON i.recipient=c.recipient
         WHERE c.recipient=$1 AND i.ordinal=1`, a).Scan(&height, &cursorHeld, &inboxHeld, &storedRaw, &state, &events, &incidents)
		if err != nil || height != 10 || cursorHeld || inboxHeld || storedRaw != "123" || state != "pending" || events != 1 || incidents != 0 {
			t.Fatal("untrusted replay changed durable facts", height, cursorHeld, inboxHeld, storedRaw, state, events, incidents, err)
		}
	})
	// The very same validly observed mismatch from the established path
	// retains normal durable incident and pending-inbox quarantine.
	ok, e = s.Step(ctx)
	if ok || !errors.Is(e, ErrFinality) {
		t.Fatal(ok, e)
	}
	var held bool
	var saved string
	if e = db.QueryRowContext(ctx, `SELECT incident AND state='incident',raw_amount::text FROM huetix_m0.inbox`).Scan(&held, &saved); e != nil || !held || saved != "123" {
		t.Fatal(held, saved, e)
	}
	if e = db.QueryRowContext(ctx, `SELECT height FROM huetix_m0.scan_cursors WHERE incident`).Scan(&hi); e != nil || hi != 10 {
		t.Fatal(hi, e)
	}
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.scan_incidents`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	t.Run("header contradiction holds R5 and regressed head pauses issuance", func(t *testing.T) { checkHeaderQuarantine(t, ctx, db, p) })
	t.Run("qualified changed tip holds newer cohort before oldest range", func(t *testing.T) {
		newer, older := "0x"+strings.Repeat("d", 40), "0x"+strings.Repeat("e", 40)
		exec(`INSERT INTO huetix_m0.recipients VALUES($1,'ephemeral-older',11)`, older)
		exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,15,$2,true)`, older, hd(15).Hash)
		exec(`INSERT INTO huetix_m0.inbox SELECT chain_id,tx_hash,12,contract,topics,data,sender,$1,raw_amount,$2,15,block_time,tx_index,global_index,'pending',false FROM huetix_m0.inbox WHERE ordinal=1`, older, hd(15).Hash)
		anchors, err := p.FailoverAnchors(ctx)
		if err != nil || len(anchors) != 2 || anchors[0].Height != 16 || anchors[0].Hash != hd(16).Hash || anchors[1].Height != 15 {
			t.Fatal("snapshot must include newer and older, ignore durable incidents", anchors, err)
		}
		if held, err := p.HaltContradictedTip(ctx, hd(16)); err != nil || held {
			t.Fatal("matching tip held", held, err)
		}
		if held, err := p.HaltContradictedTip(ctx, hd(17)); err != nil || held {
			t.Fatal("undurable tip held", held, err)
		}
		changed := hd(16)
		changed.Hash = hd(116).Hash
		if held, err := p.HaltContradictedTip(ctx, changed); err != nil || !held {
			t.Fatal("saved newer tip not held", held, err)
		}
		for _, want := range []struct {
			addr  string
			held  bool
			h     int
			state string
		}{{newer, true, 16, "incident"}, {older, false, 15, "pending"}} {
			var pendingHeld, cursorHeld bool
			var h int
			var state string
			err := db.QueryRowContext(ctx, `SELECT c.incident,c.height,i.incident,i.state FROM huetix_m0.scan_cursors c JOIN huetix_m0.inbox i USING(recipient) WHERE c.recipient=$1`, want.addr).Scan(&cursorHeld, &h, &pendingHeld, &state)
			if err != nil || cursorHeld != want.held || pendingHeld != want.held || h != want.h || state != want.state {
				t.Fatal(want, h, cursorHeld, pendingHeld, state, err)
			}
		}
	})

}

// Use the existing disposable fixture's first deliberate replay of one
// already committed occurrence. Exercise the ordinary worker, including its
// postflight and cap-promotion gate, over a bounded loopback RPC. Only the
// grower clock is synthetic, so no 30s real-time wait or external provider.
func provePGUSDTGrowerOnReplay(t *testing.T, ctx context.Context, db *sql.DB, event Log, receipt Receipt) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if now.Unix() <= int64(hd(0).Time)+100 {
		t.Fatal("fixture finalized timestamp unavailable")
	}
	head := uint64(now.Unix()) - hd(0).Time // hd preserves the original receipt's exact block time
	var mu sync.Mutex
	capacity := uint64(4)
	requested := []uint64{}
	receipts := 0
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var req struct {
			Method string
			Params []json.RawMessage
		}
		reject := func() { w.WriteHeader(http.StatusBadRequest) }
		if json.NewDecoder(q.Body).Decode(&req) != nil {
			reject()
			return
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": 1}
		switch req.Method {
		case "eth_chainId":
			reply["result"] = hexQ(ChainID)
		case "eth_getBlockByNumber":
			var tag string
			if len(req.Params) != 2 || json.Unmarshal(req.Params[0], &tag) != nil {
				reject()
				return
			}
			height := head
			if tag != "finalized" {
				var err error
				height, err = quantity(tag)
				if err != nil || height > head {
					reject()
					return
				}
			}
			h := hd(height)
			reply["result"] = map[string]string{"number": hexQ(height), "hash": h.Hash, "timestamp": hexQ(h.Time)}
		case "eth_getLogs":
			var filter struct {
				FromBlock, ToBlock, Address string
				Topics                      []json.RawMessage
			}
			if len(req.Params) != 1 || json.Unmarshal(req.Params[0], &filter) != nil || filter.Address != USDT || len(filter.Topics) != 3 {
				reject()
				return
			}
			var watched []string
			var signature string
			wantTopic := "0x" + strings.Repeat("0", 24) + a[2:]
			lo, elo := quantity(filter.FromBlock)
			hi, ehi := quantity(filter.ToBlock)
			included, ehiEvent := quantity(event.Number)
			if json.Unmarshal(filter.Topics[0], &signature) != nil || signature != Transfer ||
				string(filter.Topics[1]) != "null" || json.Unmarshal(filter.Topics[2], &watched) != nil ||
				!slices.Equal(watched, []string{wantTopic}) ||
				elo != nil || ehi != nil || ehiEvent != nil || lo > hi || hi > head {
				reject()
				return
			}
			width := hi - lo + 1
			requested = append(requested, width)
			if width > capacity {
				reply["error"] = map[string]any{"code": -32005, "message": "range too large"}
			} else if lo <= included && included <= hi {
				reply["result"] = []Log{event}
			} else {
				reply["result"] = []Log{}
			}
		case "eth_getTransactionReceipt":
			var hash string
			if len(req.Params) != 1 || json.Unmarshal(req.Params[0], &hash) != nil || hash != txh {
				reject()
				return
			}
			receipts++
			reply["result"] = receipt
		default:
			reject()
			return
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer rpc.Close()
	w, err := NewWorker(db, rpc.URL, Config{MaxBlocks: 16, ReadyMaxLag: 64})
	if err != nil {
		t.Fatal(err)
	}
	defer w.source.Close()
	clock := now
	w.scanner.usdtRangeGrowth.now = func() time.Time { return clock }
	pass := func(at int, height, learned uint64, want ...uint64) {
		t.Helper()
		clock = now.Add(time.Duration(at) * time.Second)
		mu.Lock()
		requested = requested[:0]
		mu.Unlock()
		ok, err := w.Step(ctx)
		mu.Lock()
		got, receiptCalls := append([]uint64(nil), requested...), receipts
		mu.Unlock()
		if err != nil || !ok || !slices.Equal(got, want) || w.scanner.learned.Load() != learned ||
			w.Status().Cursor != height || receiptCalls != 1 {
			t.Fatalf("pass %ds: advanced=%v requested=%v cap=%d height=%d receipt-calls=%d err=%v",
				at, ok, got, w.scanner.learned.Load(), w.Status().Cursor, receiptCalls, err)
		}
		var actual uint64
		var blockHash string
		var checked, held bool
		if err := db.QueryRowContext(ctx, `SELECT height,block_hash,checked,incident FROM huetix_m0.scan_cursors WHERE recipient=$1`, a).
			Scan(&actual, &blockHash, &checked, &held); err != nil || actual != height || blockHash != hd(height).Hash || !checked || held {
			t.Fatal("durable cursor contradicted the completed tick", err, actual, checked, held)
		}
		var rows, ordinal, included uint64
		var raw string
		if err := db.QueryRowContext(ctx, `SELECT count(*),min(ordinal),max(block_height),min(raw_amount)::text FROM huetix_m0.inbox`).
			Scan(&rows, &ordinal, &included, &raw); err != nil || rows != 1 || ordinal != 1 || included != 11 || raw != "123" {
			t.Fatal("repeat receipt altered durable inbox identity/amount", err, rows, ordinal, included)
		}
	}
	pass(0, 14, 4, 16, 8, 4)
	pass(1, 18, 4, 4)
	pass(11, 22, 4, 4)
	pass(21, 26, 4, 4)
	pass(30, 30, 4, 4)
	pass(31, 34, 4, 8, 4) // speculative range refused: commit only the old exact range
	mu.Lock()
	capacity = 16
	mu.Unlock()
	pass(32, 38, 4, 4) // the failed probe must earn another clean interval
	pass(42, 42, 4, 4)
	pass(52, 46, 4, 4)
	pass(61, 50, 4, 4)
	pass(62, 58, 8, 8) // same physical lane accepts again; promote postflight only
	pass(63, 66, 8, 8)
	var legacyStarted bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.scan_cursors WHERE recipient=$1)`, b).
		Scan(&legacyStarted); err != nil || legacyStarted {
		t.Fatal("recovering the other recipient jumped an old obligation", err)
	}
}

// Exercise scanning and settlement in PostgreSQL, with a stale selected key, a prior settled
// occurrence, and an unaffected independent recipient ahead of the RPC head.
func checkHeaderQuarantine(t *testing.T, ctx context.Context, db *sql.DB, p PGStore) {
	t.Helper()
	c, d := "0x"+strings.Repeat("c", 40), "0x"+strings.Repeat("d", 40)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO huetix_m0.recipients VALUES($1,'c',11),($2,'d',11)`, c, d)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,14,$2,true),($3,16,$4,true)`, c, hd(114).Hash, d, hd(16).Hash)
	w := &Worker{pg: p, cfg: Config{Poll: time.Second, ReadyMaxLag: 4}, status: Status{Finalized: 15, LastCheck: time.Now()}}
	for _, test := range []struct {
		addr string
		want bool
	}{{c, true}, {d, false}} {
		got, err := w.Ready(ctx, test.addr)
		if err != nil || got != test.want {
			t.Fatalf("recipient cursor vs regressed head: %s got %t; err=%v", test.addr, got, err)
		}
	}
	for _, row := range []struct {
		ord, h         int
		r, state, hash string
	}{{3, 14, c, "pending", hd(114).Hash}, {4, 13, c, "pending", hd(13).Hash}, {5, 14, c, "settled", hd(114).Hash}, {6, 16, d, "pending", hd(16).Hash}} {
		exec(`INSERT INTO huetix_m0.inbox SELECT chain_id,tx_hash,$1,contract,topics,data,sender,$2,raw_amount,$3,$4,block_time,tx_index,global_index,$5,false FROM huetix_m0.inbox WHERE ordinal=1`, row.ord, row.r, row.hash, row.h, row.state)
	}
	var picked int
	if e := db.QueryRowContext(ctx, `SELECT ordinal FROM huetix_m0.inbox WHERE recipient=$1 AND block_height=14 AND state='pending' AND NOT incident`, c).Scan(&picked); e != nil || picked != 3 {
		t.Fatal("expected queued work before incident", picked, e)
	}
	f, _, s := fixture()
	f.end = 14
	s.Store = p
	moved, e := s.Step(ctx)
	if moved || !errors.Is(e, ErrFinality) {
		t.Fatal("cursor contradiction", moved, e)
	}
	// Settlement must check on the locked original row, not trust a pre-halt work list.
	for _, test := range []struct {
		ord   int
		state string
		inc   bool
	}{{picked, "incident", true}, {4, "incident", true}, {5, "settled", true}, {6, "pending", false}} {
		var state, raw string
		var inc bool
		if e = db.QueryRowContext(ctx, `SELECT state,incident,raw_amount::text FROM huetix_m0.inbox WHERE tx_hash=$1 AND ordinal=$2 FOR UPDATE`, txh, test.ord).Scan(&state, &inc, &raw); e != nil || state != test.state || inc != test.inc || raw != "123" {
			t.Fatal("locked evidence", test.ord, state, inc, raw, e)
		}
	}
	var available, lo, hi, count int
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.inbox WHERE recipient=$1 AND state='pending' AND NOT incident`, c).Scan(&available); e != nil || available != 0 {
		t.Fatal("post-incident R5 eligibility", available, e)
	}
	if e = db.QueryRowContext(ctx, `SELECT gap_from,gap_to FROM huetix_m0.scan_cursors WHERE recipient=$1 AND incident`, c).Scan(&lo, &hi); e != nil || lo != 11 || hi != 14 {
		t.Fatal("hold range", lo, hi, e)
	}
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.scan_incidents WHERE recipient=$1 AND kind='finalized_header_changed'`, c).Scan(&count); e != nil || count != 1 {
		t.Fatal("missing durable incident", count, e)
	}
}
