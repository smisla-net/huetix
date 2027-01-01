package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkPGUSDTAlignment(t *testing.T, ctx context.Context, db *sql.DB) {
	const start, joint, tip = uint64(10), uint64(14), uint64(142)
	c := "0x" + strings.Repeat("c", 40)
	held := "0x" + strings.Repeat("d", 40)
	p := PGStore{DB: db}

	t.Run("three passes with fifteen requests", func(t *testing.T) {
		exec := alignmentFixture(t, ctx, db)
		// An incident between start and joint must neither limit the first
		// range nor join the healthy cohort.
		exec(`INSERT INTO huetix_m0.recipients VALUES($1,'held',13)`, held)
		exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,incident) VALUES($1,12,$2,true)`, held, hd(12).Hash)
		expect := []alignmentQuery{{11, joint, []string{a}}, {joint + 1, 78, []string{a, b, c}}, {79, tip, []string{a, b, c}}}
		var logs atomic.Int32
		w, calls := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
			i := int(logs.Add(1)) - 1
			if i >= len(expect) || q.from != expect[i].from || q.to != expect[i].to || !slices.Equal(q.recipients, expect[i].recipients) {
				t.Errorf("log query %d: %+v", i, q)
				return http.StatusBadRequest, nil
			}
			return http.StatusOK, []Log{}
		}, 0, nil)
		for i, height := range []uint64{joint, 78, tip} {
			advanced, err := w.Step(ctx)
			if !advanced || err != nil || w.scanner.learned.Load() != 0 || calls.Load() != int32(5*(i+1)) {
				t.Fatalf("pass %d: advanced=%v calls=%d cap=%d err=%v", i, advanced, calls.Load(), w.scanner.learned.Load(), err)
			}
			assertAlignmentCursor(t, ctx, db, a, height, hd(height).Hash, false)
			assertAlignmentCursor(t, ctx, db, b, height, hd(height).Hash, false)
			assertAlignmentCursor(t, ctx, db, c, height, hd(height).Hash, false)
		}
		assertAlignmentCursor(t, ctx, db, held, 12, hd(12).Hash, true)
	})

	for _, fault := range []struct {
		name        string
		logStatus   int
		wrongHeader uint64
		err         error
	}{
		{"429 preserves exact gap", http.StatusTooManyRequests, 0, ErrUnavailable},
		{"wrong numeric end preserves exact gap", http.StatusOK, joint, ErrInvalid},
	} {
		t.Run(fault.name, func(t *testing.T) {
			alignmentFixture(t, ctx, db)
			w, _ := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
				if q.from != start+1 || q.to != joint || !slices.Equal(q.recipients, []string{a}) {
					t.Errorf("unaligned fault request: %+v", q)
				}
				return fault.logStatus, []Log{}
			}, fault.wrongHeader, nil)
			if advanced, err := w.Step(ctx); advanced || !errors.Is(err, fault.err) {
				t.Fatal(advanced, err)
			}
			status := w.Status()
			if status.GapRecipient != a || status.GapFrom != start+1 || status.GapTo != joint || status.GapReason == "" {
				t.Fatal("wrong durable gap", status)
			}
			assertAlignmentCursor(t, ctx, db, a, start, hd(start).Hash, false)
			assertAlignmentCursor(t, ctx, db, b, joint, hd(joint).Hash, false)
			assertAlignmentCursor(t, ctx, db, c, joint, hd(joint).Hash, false)
			recovered, _ := alignmentWorker(t, db, tip, nil, 0, nil)
			if advanced, err := recovered.Step(ctx); !advanced || err != nil || recovered.Status().GapReason != "" {
				t.Fatal("gap did not clear after a complete retry", advanced, err, recovered.Status())
			}
		})
	}

	t.Run("different saved hash remains a separate cohort", func(t *testing.T) {
		exec := alignmentFixture(t, ctx, db)
		badHash := hd(114).Hash
		exec(`UPDATE huetix_m0.scan_cursors SET block_hash=$1 WHERE recipient=$2`, badHash, b)
		w, _ := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
			if slices.Contains(q.recipients, b) {
				t.Errorf("contradictory cohort reached logs: %+v", q)
			}
			return http.StatusOK, []Log{}
		}, 0, nil)
		for range 2 {
			if advanced, err := w.Step(ctx); !advanced || err != nil {
				t.Fatal(advanced, err)
			}
		}
		assertAlignmentCursor(t, ctx, db, b, joint, badHash, false)
		if advanced, err := w.Step(ctx); advanced || !errors.Is(err, ErrFinality) {
			t.Fatal("expected normal durable parent mismatch", advanced, err)
		}
		assertAlignmentCursor(t, ctx, db, a, 78, hd(78).Hash, false)
		assertAlignmentCursor(t, ctx, db, b, joint, badHash, true)
		assertAlignmentCursor(t, ctx, db, c, 78, hd(78).Hash, false)
	})

	t.Run("concurrent advance fences scoped commit", func(t *testing.T) {
		alignmentFixture(t, ctx, db)
		event := logAt(joint, 8, a)
		w, _ := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
			if err := p.CommitRange(ctx, []Cursor{{a, start, hd(start).Hash}}, hd(start+1), nil); err != nil {
				t.Errorf("competing commit: %v", err)
				return http.StatusBadRequest, nil
			}
			return http.StatusOK, []Log{event}
		}, 0, []Log{event})
		if advanced, err := w.Step(ctx); advanced || err != nil {
			t.Fatal("worker did not retry the stale CAS", advanced, err)
		}
		assertAlignmentCursor(t, ctx, db, a, start+1, hd(start+1).Hash, false)
		assertAlignmentCursor(t, ctx, db, b, joint, hd(joint).Hash, false)
		assertAlignmentCursor(t, ctx, db, c, joint, hd(joint).Hash, false)
		assertAlignmentInbox(t, ctx, db, 0)
	})

	t.Run("boundary and deferred observations replay once", func(t *testing.T) {
		exec := alignmentFixture(t, ctx, db)
		first := logAt(joint, 8, a)
		deferred := logAt(joint+1, 0, b)
		deferred.Tx = hd(51).Hash
		events := []Log{first, deferred}
		w, _ := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
			logs := []Log{}
			for _, event := range events {
				height, _ := quantity(event.Number)
				to, _ := rawAddress(event.Topics[2])
				if q.from <= height && height <= q.to && slices.Contains(q.recipients, to) {
					logs = append(logs, event, event)
				}
			}
			return http.StatusOK, logs
		}, 0, events)
		for i, want := range []int{1, 1, 2} {
			if i == 1 {
				exec(`UPDATE huetix_m0.scan_cursors SET height=$1,block_hash=$2 WHERE recipient=$3`, start, hd(start).Hash, a)
			}
			if advanced, err := w.Step(ctx); !advanced || err != nil {
				t.Fatal(advanced, err)
			}
			assertAlignmentInbox(t, ctx, db, want)
		}
	})

	t.Run("clipped range failure cannot set the provider width", func(t *testing.T) {
		alignmentFixture(t, ctx, db)
		w, _ := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
			if q.to-q.from+1 > 2 {
				return http.StatusRequestEntityTooLarge, nil
			}
			return http.StatusOK, []Log{}
		}, 0, nil)
		w.scanner.learned.Store(64)
		if advanced, err := w.Step(ctx); !advanced || err != nil || w.scanner.learned.Load() != 64 {
			t.Fatal("alignment trained provider cap", advanced, err, w.scanner.learned.Load())
		}
		assertAlignmentCursor(t, ctx, db, a, start+2, hd(start+2).Hash, false)
	})

	t.Run("same-height cohort still observes the 256 recipient cap", func(t *testing.T) {
		exec := alignmentFixture(t, ctx, db)
		exec(`INSERT INTO huetix_m0.recipients SELECT '0x'||lpad(to_hex(i),40,'0'),'generated',15 FROM generate_series(1,257) i`)
		exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash) SELECT address,14,$1 FROM huetix_m0.recipients WHERE project_id='generated'`, hd(joint).Hash)
		exec(`UPDATE huetix_m0.scan_cursors SET height=14,block_hash=$1 WHERE recipient=$2`, hd(joint).Hash, a)
		var logs atomic.Int32
		w, _ := alignmentWorker(t, db, tip, func(q alignmentQuery) (int, []Log) {
			logs.Add(int32(len(q.recipients)))
			return http.StatusOK, []Log{}
		}, 0, nil)
		if advanced, err := w.Step(ctx); !advanced || err != nil || logs.Load() != 256 {
			t.Fatal(advanced, err, logs.Load())
		}
		cs, err := p.Snapshot(ctx)
		if err != nil || len(cs) != 4 || cs[0].Height != joint || cs[0].Hash != hd(joint).Hash {
			t.Fatal(cs, err)
		}
		logs.Store(0)
		if advanced, err := w.Step(ctx); !advanced || err != nil || logs.Load() != 4 {
			t.Fatal(advanced, err, logs.Load())
		}
	})
}

func alignmentFixture(t *testing.T, ctx context.Context, db *sql.DB) func(string, ...any) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The parent test has already verified that this PostgreSQL database
	// has the exact disposable name and no pre-existing Huetix schema.
	t.Cleanup(func() {
		if _, err := db.ExecContext(ctx, `TRUNCATE huetix_m0.scan_incidents,huetix_m0.inbox,huetix_m0.scan_cursors,huetix_m0.recipients`); err != nil {
			t.Error(err)
		}
	})
	c := "0x" + strings.Repeat("c", 40)
	exec(`INSERT INTO huetix_m0.recipients VALUES($1,'a',11),($2,'b',15),($3,'c',15)`, a, b, c)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash) VALUES($1,10,$4),($2,14,$5),($3,14,$5)`, a, b, c, hd(10).Hash, hd(14).Hash)
	return exec
}

func assertAlignmentCursor(t *testing.T, ctx context.Context, db *sql.DB, recipient string, height uint64, hash string, incident bool) {
	t.Helper()
	var got Cursor
	var held bool
	err := db.QueryRowContext(ctx, `SELECT height,block_hash,incident FROM huetix_m0.scan_cursors WHERE recipient=$1`, recipient).
		Scan(&got.Height, &got.Hash, &held)
	if err != nil || got.Height != height || got.Hash != hash || held != incident {
		t.Fatal(recipient, got, held, err)
	}
}

func assertAlignmentInbox(t *testing.T, ctx context.Context, db *sql.DB, want int) {
	t.Helper()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.inbox`).Scan(&count); err != nil || count != want {
		t.Fatal("inbox count", count, want, err)
	}
}

type alignmentQuery struct {
	from, to   uint64
	recipients []string
}

func alignmentWorker(t *testing.T, db *sql.DB, tip uint64, logs func(alignmentQuery) (int, []Log), wrongHeader uint64, receiptLogs []Log) (*Worker, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	baseTime := uint64(time.Now().Unix()) - tip
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Method string
			Params []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "eth_chainId" && len(req.Params) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var result any
		switch req.Method {
		case "eth_chainId":
			result = hexQ(ChainID)
		case "eth_getBlockByNumber":
			var tag string
			if err := json.Unmarshal(req.Params[0], &tag); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			height := tip
			if tag != "finalized" {
				var err error
				height, err = quantity(tag)
				if err != nil || height > tip {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if height == wrongHeader {
					height++
				}
			}
			result = rpcHeaderFields{Number: hexQ(height), Hash: hd(height).Hash, Timestamp: hexQ(baseTime + height)}
		case "eth_getLogs":
			var filter struct {
				FromBlock, ToBlock, Address string
				Topics                      []json.RawMessage
			}
			var topics []string
			if err := json.Unmarshal(req.Params[0], &filter); err != nil || filter.Address != USDT || len(filter.Topics) != 3 ||
				json.Unmarshal(filter.Topics[2], &topics) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			from, fromErr := quantity(filter.FromBlock)
			to, toErr := quantity(filter.ToBlock)
			if fromErr != nil || toErr != nil || from > to || to > tip {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			query := alignmentQuery{from: from, to: to}
			for _, topic := range topics {
				recipient, err := rawAddress(topic)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				query.recipients = append(query.recipients, recipient)
			}
			result = []Log{}
			if logs != nil {
				status, rows := logs(query)
				if status != http.StatusOK {
					if status == http.StatusTooManyRequests {
						w.Header().Set("Retry-After", "1")
					}
					w.WriteHeader(status)
					return
				}
				result = rows
			}
		case "eth_getTransactionReceipt":
			var hash string
			if err := json.Unmarshal(req.Params[0], &hash); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, log := range receiptLogs {
				if log.Tx == hash {
					result = Receipt{Tx: hash, BlockHash: log.BlockHash, Number: log.Number, TxIndex: log.TxIndex, Status: "0x1", Logs: []Log{log}}
					break
				}
			}
		default:
			t.Errorf("unexpected RPC method %s", req.Method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	t.Cleanup(server.Close)
	w, err := NewWorker(db, server.URL, Config{MaxBlocks: 64})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.source.Close)
	return w, &calls
}
