package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

func TestUSDCObservationCadenceDelays(t *testing.T) {
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer limited.Close()
	rpc, err := scanner.NewHTTP(limited.URL, 8192)
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.Close()
	_, throttle := rpc.Finalized(t.Context())
	if throttle == nil {
		t.Fatal("missing rate error")
	}
	for _, tc := range []struct {
		name                string
		advance, atHead     bool
		err                 error
		delay, managedDelay time.Duration
		attempt, next       uint
	}{
		{"idle", false, false, nil, 2 * time.Second, 2 * time.Second, 2, 0},
		{"backlog or uncertain", true, false, nil, 250 * time.Millisecond, 250 * time.Millisecond, 2, 0},
		{"caught up", true, true, nil, 2 * time.Second, 5 * time.Second, 2, 0},
		{"ignore hint on error", true, true, scanner.ErrUnavailable, 5 * time.Second, 5 * time.Second, 2, 2},
		{"rate", false, false, throttle, 3 * time.Second, 3 * time.Second, 2, 3},
		{"rate attempt cap", false, false, throttle, 3 * time.Second, 3 * time.Second, 8, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, attempt := (&usdcRuntime{}).observationDelay(tc.advance, tc.atHead, tc.err, tc.attempt)
			if d != tc.delay || attempt != tc.next {
				t.Fatalf("sleep/attempt=%v/%d, want %v/%d", d, attempt, tc.delay, tc.next)
			}
			managed := &usdcRuntime{workspace: new(bscsettings.Store)}
			d, attempt = managed.observationDelay(tc.advance, tc.atHead, tc.err, tc.attempt)
			if d != tc.managedDelay || attempt != tc.next {
				t.Fatalf("managed sleep/attempt=%v/%d, want %v/%d", d, attempt, tc.managedDelay, tc.next)
			}
		})
	}
}

type usdcCadenceRPC struct {
	mu            sync.Mutex
	head          uint64
	stamp         uint64
	onLogs        uint64
	journal       []string
	maxSpan       uint64
	transfer      *scanner.Log
	constantStamp bool
}

func (f *usdcCadenceRPC) header(n uint64) scanner.Header {
	stamp := f.stamp
	if !f.constantStamp {
		stamp += n - 100
	}
	return scanner.Header{Height: n, Hash: fmt.Sprintf("0x%064x", n), Time: stamp}
}

func (f *usdcCadenceRPC) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var req struct {
		Method string
		Params []json.RawMessage
	}
	var result any
	switch {
	case r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil:
		http.Error(w, "bad request", 400)
		return
	case req.Method == "eth_chainId":
		result = "0x38"
	case req.Method == "eth_getBlockByNumber" && len(req.Params) == 2:
		var tag string
		_ = json.Unmarshal(req.Params[0], &tag)
		height := f.head
		if tag != "finalized" {
			var err error
			height, err = strconv.ParseUint(strings.TrimPrefix(tag, "0x"), 16, 64)
			if err != nil {
				http.Error(w, "bad header", 400)
				return
			}
		}
		h := f.header(height)
		result = map[string]string{"number": sourceQuantity(h.Height), "hash": h.Hash, "timestamp": sourceQuantity(h.Time)}
	case req.Method == "eth_getLogs" && len(req.Params) == 1:
		var filter struct {
			Address, FromBlock, ToBlock string
			Topics                      []json.RawMessage
		}
		var recipients []string
		if json.Unmarshal(req.Params[0], &filter) != nil || filter.Address != scanner.USDC ||
			len(filter.Topics) != 3 || json.Unmarshal(filter.Topics[2], &recipients) != nil || len(recipients) == 0 {
			http.Error(w, "bad filter", 400)
			return
		}
		f.journal = append(f.journal, fmt.Sprintf("%s..%s/%d", filter.FromBlock, filter.ToBlock, len(recipients)))
		if f.onLogs > 0 {
			f.head, f.onLogs = f.onLogs, 0
		}
		from, fromErr := strconv.ParseUint(strings.TrimPrefix(filter.FromBlock, "0x"), 16, 64)
		to, toErr := strconv.ParseUint(strings.TrimPrefix(filter.ToBlock, "0x"), 16, 64)
		if fromErr != nil || toErr != nil || from > to {
			http.Error(w, "bad filter range", 400)
			return
		}
		if f.maxSpan > 0 && to-from+1 > f.maxSpan {
			f.journal = append(f.journal, req.Method)
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		rows := []scanner.Log{}
		if f.transfer != nil {
			at, err := strconv.ParseUint(strings.TrimPrefix(f.transfer.Number, "0x"), 16, 64)
			if err != nil {
				http.Error(w, "bad fixture inclusion", 400)
				return
			}
			for _, recipient := range recipients {
				if recipient == f.transfer.Topics[2] && at >= from && at <= to {
					rows = append(rows, *f.transfer)
					break
				}
			}
		}
		result = rows
	case req.Method == "eth_getTransactionReceipt" && len(req.Params) == 1 && f.transfer != nil:
		var hash string
		_ = json.Unmarshal(req.Params[0], &hash)
		if hash != f.transfer.Tx {
			http.Error(w, "unexpected fixture receipt hash", 400)
			return
		}
		log := *f.transfer
		result = scanner.Receipt{Tx: log.Tx, BlockHash: log.BlockHash, Number: log.Number, TxIndex: log.TxIndex,
			Status: "0x1", Logs: []scanner.Log{log}}
	default:
		http.Error(w, "unexpected method", 400)
		return
	}
	f.journal = append(f.journal, req.Method)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
}

// This fixture seeds already-persisted H/H+1 boundaries in a marked disposable
// PG. There is no invoice, enrollment, external provider or payment workflow.
func TestDisposableUSDCObservationCadence(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	socket := os.Getenv("HUETIX_USDC_CADENCE_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("dedicated Unix-socket-only PostgreSQL 18 fixture not configured")
	}
	if !filepath.IsAbs(socket) || filepath.Base(socket) != "pgsocket" || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-usdc-cadence.") {
		t.Fatal("invalid disposable cadence socket")
	}
	const dbName = "huetix_usdc_cadence"
	const migrationRole = "usdc_cadence_migration"
	const runtimeRole = "usdc_cadence_runtime"
	dsn := "host=" + socket + " dbname=" + dbName + " sslmode=disable user="
	mig, err := database.Open(ctx, dsn+migrationRole)
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	var isolated bool
	err = mig.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND `+database.SupportedPostgreSQL18SQL+`
	  AND inet_server_addr() IS NULL AND current_setting('listen_addresses')='' AND to_regnamespace('huetix_m0') IS NULL
	  AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:usdc-cadence'`, dbName, migrationRole).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatal("expected an empty marked network-isolated PostgreSQL 18 fixture", err)
	}
	steps := USDCRuntimeMigrations(true)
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
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	world := &usdcCadenceRPC{head: 104, stamp: uint64(time.Now().Add(-12 * time.Second).Unix())}
	h104 := world.header(104)
	a, b := "0x"+strings.Repeat("a", 40), "0x"+strings.Repeat("b", 40)
	for i, addr := range []string{a, b} {
		h := world.header(uint64(100 + i))
		p := "prj_" + strings.Repeat(string(rune('a'+i)), 32)
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','cadence')", p)
		exec("INSERT INTO huetix_m0.recipients(address,project_id) VALUES($1,$2)", addr, p)
		exec("INSERT INTO huetix_m0.usdc_scan_cursors(recipient,project_id,start_height,height,block_hash,block_time) VALUES($1,$2,$3+1,$3,$4,$5)",
			addr, p, h.Height, h.Hash, h.Time)
	}
	var totalCalls, maxLag uint64
	var maxProofAge time.Duration
	height := func(addr string) uint64 {
		t.Helper()
		var h uint64
		if err := db.QueryRowContext(ctx, "SELECT height FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1", addr).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	srv := httptest.NewServer(http.HandlerFunc(world.serve))
	defer srv.Close()
	src, err := scanner.NewHTTP(srv.URL, 8192)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	w, err := NewUSDCObservationWorker(db, src, USDCObservationConfig{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("stale finalized head keeps both cursors", func(t *testing.T) {
		world.mu.Lock()
		world.stamp -= 120
		world.mu.Unlock()
		defer func() {
			world.mu.Lock()
			world.stamp += 120
			world.mu.Unlock()
		}()
		advanced, atHead, err := w.stepForSchedule(ctx)
		if advanced || atHead || !errors.Is(err, scanner.ErrUnavailable) || !errors.Is(err, errUSDCHeadNotFresh) ||
			height(a) != 100 || height(b) != 101 {
			t.Fatal("stale header lost its classification or changed an existing cursor")
		}
	})
	step := func(ha, hb, calls uint64, wantRange string, wantAdvance, wantAtHead bool, wantDelay time.Duration) {
		t.Helper()
		world.mu.Lock()
		start := len(world.journal)
		world.mu.Unlock()
		advanced, caughtUp, err := w.stepForSchedule(ctx)
		delay, _ := (&usdcRuntime{}).observationDelay(advanced, caughtUp, err, 0)
		managed, _ := (&usdcRuntime{workspace: new(bscsettings.Store)}).observationDelay(advanced, caughtUp, err, 0)
		expected := wantDelay
		if wantAtHead {
			expected = scanner.WorkspaceTokenPoll
		}
		if managed != expected {
			t.Fatalf("managed delay = %v, want %v", managed, expected)
		}
		world.mu.Lock()
		trace := append([]string(nil), world.journal[start:]...)
		nowHeight := world.head
		world.mu.Unlock()
		if wantRange != "" {
			if !strings.Contains(strings.Join(trace, " "), wantRange) {
				t.Fatalf("want filter %s in %v", wantRange, trace)
			}
			calls++ // filter-detail journal entry is not an RPC
		}
		if err != nil || advanced != wantAdvance || caughtUp != wantAtHead || delay != wantDelay ||
			uint64(len(trace)) != calls || height(a) != ha || height(b) != hb {
			t.Fatalf("step advance=%v caughtUp=%v delay=%v err=%v trace=%v A=%d B=%d", advanced, caughtUp, delay, err, trace, height(a), height(b))
		}
		totalCalls += uint64(len(trace))
		if wantRange != "" {
			totalCalls--
		}
		maxLag = max(maxLag, nowHeight-ha, nowHeight-hb)
	}
	const normal, fast = 2 * time.Second, 250 * time.Millisecond
	step(104, 101, 6, "0x65..0x68/1", true, false, fast)
	step(104, 104, 5, "0x66..0x68/1", true, true, normal)
	step(104, 104, 2, "", false, false, normal)

	world.mu.Lock()
	world.head, world.onLogs = 108, 112
	world.mu.Unlock()
	step(108, 108, 5, "0x69..0x6c/2", true, true, normal)
	if !usdcSleep(ctx, scanner.WorkspaceTokenPoll) {
		t.Fatal("normal cadence unexpectedly interrupted")
	}
	for _, addr := range []string{a, b} {
		p, ok := w.readyProof(addr)
		if !ok {
			t.Fatal("unchanged proof aged out over one normal sleep")
		}
		maxProofAge = max(maxProofAge, time.Since(p.at))
	}
	step(112, 112, 5, "0x6d..0x70/2", true, true, normal)
	if maxLag > 8 || maxProofAge >= usdcReadyProofTTL || totalCalls != 23 {
		t.Fatalf("cadence lag=%d age=%v calls=%d", maxLag, maxProofAge, totalCalls)
	}
	head := world.header(112)
	checkStart := time.Now()
	if !usdcCaughtUpForSchedule(ctx, db, head) {
		t.Fatal("expected exact shared boundary")
	}
	sqlTime := time.Since(checkStart)
	exec("UPDATE huetix_m0.usdc_scan_cursors SET block_hash=$1 WHERE recipient=$2", h104.Hash, b)
	if usdcCaughtUpForSchedule(ctx, db, head) {
		t.Fatal("same-height conflicting hash slowed polling")
	}
	exec("UPDATE huetix_m0.usdc_scan_cursors SET block_hash=$1 WHERE recipient=$2", head.Hash, b)
	lock, err := mig.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err = lock.ExecContext(ctx, "LOCK TABLE huetix_m0.usdc_scan_cursors IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if usdcCaughtUpForSchedule(ctx, db, head) {
		t.Fatal("a timed-out scope query slowed polling")
	}
	blocked := time.Since(start)
	if blocked > time.Second {
		t.Fatalf("unbounded optional lookup: %v", blocked)
	}
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual mounted configuration on the same disposable PG.
	// Leave the stock constructor's standalone default and scanner untouched.
	t.Run("configured 128 and provider narrowing", func(t *testing.T) {
		rpc := &usdcCadenceRPC{head: 430, stamp: world.header(112).Time, constantStamp: true}
		source := httptest.NewServer(http.HandlerFunc(rpc.serve))
		defer source.Close()
		file := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(file, []byte(source.URL), 0o600); err != nil {
			t.Fatal(err)
		}
		runtime := &Workers{db: db}
		if err := runtime.ConfigureUSDC(USDCRuntimeConfig{Schema: true, SourceFile: file}); err != nil {
			t.Fatal(err)
		}
		defer runtime.usdc.source.Close()
		worker := runtime.usdc.observation
		tokenTopic := func(addr string) string {
			return "0x" + strings.Repeat("0", 24) + addr[2:]
		}
		transfer := func(block uint64, contract string) *scanner.Log {
			return &scanner.Log{Address: contract, Topics: []string{scanner.Transfer,
				tokenTopic("0x" + strings.Repeat("c", 40)), tokenTopic(a)},
				Number: sourceQuantity(block), BlockHash: rpc.header(block).Hash, Tx: rpc.header(block + 1000).Hash,
				TxIndex: "0x0", Index: "0x7", Data: fmt.Sprintf("0x%064x", 123)}
		}
		advance := func(limit uint64, transfer *scanner.Log, wantHeight uint64, wantErr error, wantFilters ...string) {
			t.Helper()
			rpc.mu.Lock()
			rpc.maxSpan, rpc.transfer, rpc.journal = limit, transfer, nil
			rpc.mu.Unlock()
			ok, err := worker.Step(ctx)
			if (wantErr == nil && (err != nil || !ok)) || (wantErr != nil && (ok || !errors.Is(err, wantErr))) ||
				height(a) != wantHeight || height(b) != wantHeight {
				t.Fatalf("range advance=%v err=%v cursors=(%d,%d), want %d / %v", ok, err, height(a), height(b), wantHeight, wantErr)
			}
			rpc.mu.Lock()
			defer rpc.mu.Unlock()
			var filters []string
			var receipts int
			for _, method := range rpc.journal {
				if strings.Contains(method, "..") {
					filters = append(filters, method)
				}
				if method == "eth_getTransactionReceipt" {
					receipts++
				}
			}
			if strings.Join(filters, " ") != strings.Join(wantFilters, " ") {
				t.Fatalf("requested filters %v, want %v", filters, wantFilters)
			}
			wantReceipts := 0
			if transfer != nil && wantErr == nil {
				wantReceipts = 1
			}
			if receipts != wantReceipts {
				t.Fatalf("receipts=%d, want %d", receipts, wantReceipts)
			}
		}
		positive := transfer(240, scanner.USDC)
		advance(0, positive, 240, nil, "0x71..0xf0/2")
		advance(0, transfer(241, scanner.USDT), 240, scanner.ErrInvalid, "0xf1..0x170/2")
		advance(64, nil, 304, nil, "0xf1..0x170/2", "0xf1..0x130/2")
		advance(64, nil, 368, nil, "0x131..0x170/2")
		var count, exact int
		if err := db.QueryRowContext(ctx, `SELECT count(*),
		   count(*) FILTER (WHERE (contract,recipient,tx_hash,ordinal,block_height,global_index,raw_amount)
		      =($1,$2,$3,0,240,7,123)) FROM huetix_m0.usdc_inbox`, scanner.USDC, a, positive.Tx).Scan(&count, &exact); err != nil || count != 1 || exact != 1 {
			t.Fatalf("expected only one genuine USDC receipt staged: count=%d exact=%d err=%v", count, exact, err)
		}
		t.Log("configured runtime accepted exact 128-block USDC range; foreign asset rejected at same cursor; HTTP413 narrowed [241..368] to [241..304], then learned cap continued [305..368]")
	})
	t.Run("Workspace resumes wider ranges after temporary cap", func(t *testing.T) {
		from := height(a) + 1
		rpc := &usdcCadenceRPC{head: from + 300, stamp: uint64(time.Now().Unix()), maxSpan: 2, constantStamp: true}
		source := httptest.NewServer(http.HandlerFunc(rpc.serve))
		defer source.Close()
		src, err := scanner.NewHTTP(source.URL, 8192)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		runtime := &Workers{db: db, usdc: &usdcRuntime{db: db, workspace: new(bscsettings.Store)}}
		if err := runtime.configureUSDCSource(src, false, nil); err != nil {
			t.Fatal(err)
		}
		worker := runtime.usdc.observation
		advance := func(width uint64, wantWidths ...uint64) {
			t.Helper()
			rpc.mu.Lock()
			rpc.journal = nil
			rpc.mu.Unlock()
			ok, err := worker.Step(ctx)
			to := from + width - 1
			if !ok || err != nil || height(a) != to || height(b) != to {
				t.Fatalf("range advance=%v err=%v cursors=(%d,%d), want %d", ok, err, height(a), height(b), to)
			}
			filters := make([]string, 0, len(wantWidths))
			for _, width := range wantWidths {
				filters = append(filters, fmt.Sprintf("%s..%s/2", sourceQuantity(from), sourceQuantity(from+width-1)))
			}
			rpc.mu.Lock()
			defer rpc.mu.Unlock()
			var got []string
			for _, entry := range rpc.journal {
				if strings.Contains(entry, "..") {
					got = append(got, entry)
				}
			}
			if strings.Join(got, " ") != strings.Join(filters, " ") {
				t.Fatalf("requested filters %v, want %v", got, filters)
			}
			from = to + 1
		}

		advance(2, 64, 32, 16, 8, 4, 2)
		rpc.mu.Lock()
		rpc.maxSpan = 0
		rpc.mu.Unlock()
		advance(2, 2)
		// Let the existing pacing window elapse with fresh committed samples.
		for range 2 {
			if !usdcSleep(ctx, 10*time.Second) {
				t.Fatal("pacing wait interrupted")
			}
			advance(2, 2)
		}
		if !usdcSleep(ctx, 10*time.Second) {
			t.Fatal("pacing wait interrupted")
		}
		at := from + 2
		rpc.mu.Lock()
		rpc.transfer = &scanner.Log{Address: scanner.USDC, Topics: []string{scanner.Transfer,
			"0x" + strings.Repeat("0", 24) + b[2:], "0x" + strings.Repeat("0", 24) + a[2:]},
			Number: sourceQuantity(at), BlockHash: rpc.header(at).Hash, Tx: rpc.header(at + 1000).Hash,
			TxIndex: "0x0", Index: "0x7", Data: fmt.Sprintf("0x%064x", 321)}
		rpc.mu.Unlock()
		advance(4, 4)
		advance(4, 4)
		var count, exact int
		if err := db.QueryRowContext(ctx, `SELECT count(*),
		    count(*) FILTER (WHERE (contract,recipient,tx_hash,ordinal,block_height,global_index,raw_amount)
		      =($1,$2,$3,0,$4,7,321)) FROM huetix_m0.usdc_inbox WHERE tx_hash=$3`,
			scanner.USDC, a, rpc.transfer.Tx, at).Scan(&count, &exact); err != nil || count != 1 || exact != 1 {
			t.Fatalf("expected one recovered USDC receipt for A: count=%d exact=%d err=%v", count, exact, err)
		}
		t.Logf("Workspace cap recovered 2→4, cursors A/B both at %d and one exact USDC receipt for A", from-1)
	})
	head = scanner.Header{Height: height(a), Hash: world.header(height(a)).Hash, Time: head.Time}

	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name)
	   SELECT 'prj_'||lpad(to_hex(n),32,'0'),'fixture','overflow-scope' FROM generate_series(3,257) AS n`)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id)
	   SELECT '0x'||lpad(to_hex(n),40,'0'),'prj_'||lpad(to_hex(n),32,'0') FROM generate_series(3,257) AS n`)
	exec(`INSERT INTO huetix_m0.usdc_scan_cursors(recipient,project_id,start_height,height,block_hash,block_time)
	   SELECT '0x'||lpad(to_hex(n),40,'0'),'prj_'||lpad(to_hex(n),32,'0'),100,$1,$2,$3 FROM generate_series(3,257) AS n`,
		head.Height, head.Hash, head.Time)
	if usdcCaughtUpForSchedule(ctx, db, head) || height(a) != head.Height || height(b) != head.Height {
		t.Fatal("oversized scope granted normal cadence or mutated existing progress")
	}
	t.Logf("PASS 23 actual RPCs over five stock passes; A and B independently advance first; max observed lag %d, proof age %v, normal query %v, blocked query %v",
		maxLag, maxProofAge, sqlTime, blocked)
}
