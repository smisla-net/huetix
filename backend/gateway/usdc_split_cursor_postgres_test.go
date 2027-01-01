package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

const (
	usdcSplitHead   uint64 = 2_000_000
	usdcSplitGap    uint64 = 192_000 // 24h at 450 ms per synthetic block, not elapsed test time
	usdcSplitPasses        = 6
)

type usdcSplitRange struct {
	lo, hi uint64
	topic  string
}

// Virtual chain with modeled timestamp deltas but no wall-clock production
// pacing. The bounded sequence advances the reported finalized head between
// calls. All wire requests come from the exact mounted stock client on loopback.
type usdcSplitRPC struct {
	mu          sync.Mutex
	head        uint64
	headMillis  int64
	positive    scanner.Log
	ranges      []usdcSplitRange
	receiptHits int
}

func (f *usdcSplitRPC) header(height uint64) scanner.Header {
	stamp := f.headMillis + (int64(height)-int64(usdcSplitHead))*450
	return scanner.Header{Height: height, Hash: fmt.Sprintf("0x%064x", height), Time: uint64(stamp / 1000)}
}

func usdcSplitTopic(address string) string {
	return "0x" + strings.Repeat("0", 24) + address[2:]
}

func usdcSplitBlock(s string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
	return n, err == nil && s == fmt.Sprintf("0x%x", n)
}

func (f *usdcSplitRPC) serve(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID     json.RawMessage
		Method string
		Params []json.RawMessage
	}
	d := json.NewDecoder(io.LimitReader(r.Body, 4097))
	if r.Method != http.MethodPost || d.Decode(&request) != nil || len(request.ID) == 0 ||
		d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid fixture request", 400)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var result any
	switch {
	case request.Method == "eth_chainId" && len(request.Params) == 0:
		result = "0x38"
	case request.Method == "eth_getBlockByNumber" && len(request.Params) == 2:
		var tag string
		if json.Unmarshal(request.Params[0], &tag) != nil || string(request.Params[1]) != "false" {
			http.Error(w, "invalid fixture header request", 400)
			return
		}
		height := f.head
		if tag != "finalized" {
			var ok bool
			height, ok = usdcSplitBlock(tag)
			if !ok || height < usdcSplitHead-usdcSplitGap || height > f.head {
				http.Error(w, "outside fixture history", 400)
				return
			}
		}
		h := f.header(height)
		result = map[string]string{"number": fmt.Sprintf("0x%x", h.Height), "hash": h.Hash, "timestamp": fmt.Sprintf("0x%x", h.Time)}
	case request.Method == "eth_getLogs" && len(request.Params) == 1:
		var filter struct {
			Address, FromBlock, ToBlock string
			Topics                      []json.RawMessage
		}
		var topic string
		var recipients []string
		if json.Unmarshal(request.Params[0], &filter) != nil || filter.Address != scanner.USDC ||
			len(filter.Topics) != 3 || json.Unmarshal(filter.Topics[0], &topic) != nil ||
			topic != scanner.Transfer || string(filter.Topics[1]) != "null" ||
			json.Unmarshal(filter.Topics[2], &recipients) != nil || len(recipients) != 1 {
			http.Error(w, "invalid fixture USDC scope", 400)
			return
		}
		lo, loOK := usdcSplitBlock(filter.FromBlock)
		hi, hiOK := usdcSplitBlock(filter.ToBlock)
		if !loOK || !hiOK || lo < usdcSplitHead-usdcSplitGap || lo > hi || hi > f.head {
			http.Error(w, "outside fixture log range", 400)
			return
		}
		f.ranges = append(f.ranges, usdcSplitRange{lo, hi, recipients[0]})
		rows := []scanner.Log{}
		if lo <= usdcSplitHead && usdcSplitHead <= hi && recipients[0] == f.positive.Topics[2] {
			rows = append(rows, f.positive)
		}
		result = rows
	case request.Method == "eth_getTransactionReceipt" && len(request.Params) == 1:
		var tx string
		if json.Unmarshal(request.Params[0], &tx) != nil || tx != f.positive.Tx {
			http.Error(w, "unserved fixture receipt", 400)
			return
		}
		f.receiptHits++
		log := f.positive
		result = scanner.Receipt{Tx: log.Tx, BlockHash: log.BlockHash, Number: log.Number, TxIndex: log.TxIndex,
			Status: "0x1", Logs: []scanner.Log{log}}
	default:
		http.Error(w, "unexpected fixture method", 400)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
}

// Positive control runs the actual verifier against a B-only in-memory
// commit probe. It has no database handle and never shadows a stock cursor.
type usdcSplitProofStore struct {
	cursor scanner.Cursor
	end    scanner.Header
	events []scanner.Event
	called bool
}

func (s *usdcSplitProofStore) Snapshot(context.Context) ([]scanner.Cursor, error) {
	return []scanner.Cursor{s.cursor}, nil
}

func (*usdcSplitProofStore) SupportsTokenScope(scope scanner.TokenScope) bool {
	return scope == scanner.USDCOnly
}

func (s *usdcSplitProofStore) CommitRange(_ context.Context, cursors []scanner.Cursor, end scanner.Header, events []scanner.Event) error {
	if s.called || len(cursors) != 1 || cursors[0] != s.cursor || end.Height != s.cursor.Height+1 || len(events) != 1 {
		return scanner.ErrInvalid
	}
	s.called, s.end, s.events = true, end, events
	return nil
}

// Diagnostic witness for the current oldest-first implementation, not an
// availability acceptance test. Replace/requalify the expected ordering only
// with a reviewed scheduler change. Uses the same schema and socket-only PG
// separation as the cadence fixture, with its own database marker.
//
// HUETIX_USDC_SPLIT_FIXTURE_SOCKET must be a disposable PG18.6 socket directory
// at .../.huetix-usdc-split.<unique>/pgsocket, port 5432. Provision database
// huetix_usdc_split with no application schema, owned by usdc_split_migration,
// a separate no-DDL usdc_split_runtime login, and database comment
// huetix-test:usdc-split-cursor. Never run against an existing installation.
//
// Run inside the approved network-none fixture:
//
//	HUETIX_USDC_SPLIT_FIXTURE_SOCKET=/lab/.huetix-usdc-split.run/pgsocket go test -mod=readonly -count=1 -run '^TestDisposableUSDCSplitCursorRecoveryWitness$' ./backend/gateway
//
// The hosted envelope must require actual test execution and its named witness,
// not a SKIP when the guarded fixture is absent.
func TestDisposableUSDCSplitCursorRecoveryWitness(t *testing.T) {
	socket := os.Getenv("HUETIX_USDC_SPLIT_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("dedicated Unix-socket-only PG18.6 not configured")
	}
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || filepath.Base(socket) != "pgsocket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-usdc-split.") ||
		strings.ContainsAny(socket, " \t\r\n\\'") {
		t.Fatal("invalid disposable split-cursor socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const dsnDB, migrator, runtimeRole = "huetix_usdc_split", "usdc_split_migration", "usdc_split_runtime"
	dsn := "host=" + socket + " port=5432 dbname=" + dsnDB + " sslmode=disable user="
	mig, err := database.Open(ctx, dsn+migrator)
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	var virgin bool
	err = mig.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND session_user=current_user
	    AND current_setting('server_version_num')='180006' AND inet_server_addr() IS NULL AND inet_client_addr() IS NULL
	    AND current_setting('listen_addresses')='' AND NOT pg_is_in_recovery() AND to_regnamespace('huetix_m0') IS NULL
	    AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:usdc-split-cursor'`,
		dsnDB, migrator).Scan(&virgin)
	if err != nil || !virgin {
		t.Fatal("expected virgin marked network-none PG18.6", err)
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
	var runtimeMatches bool
	err = db.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND session_user=current_user
	    AND current_setting('server_version_num')='180006' AND inet_server_addr() IS NULL AND inet_client_addr() IS NULL
	    AND current_setting('listen_addresses')='' AND NOT pg_is_in_recovery()
	    AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:usdc-split-cursor'`,
		dsnDB, runtimeRole).Scan(&runtimeMatches)
	if err != nil || !runtimeMatches {
		t.Fatal("expected exact restricted runtime on the same socket-only fixture", err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}

	a, b := "0x"+strings.Repeat("a", 40), "0x"+strings.Repeat("b", 40)
	aID, bID := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32)
	chain := &usdcSplitRPC{head: usdcSplitHead, headMillis: time.Now().Add(-8 * time.Second).UnixMilli()}
	aAnchor, bAnchor := chain.header(usdcSplitHead-usdcSplitGap), chain.header(usdcSplitHead-1)
	eventHeader := chain.header(usdcSplitHead)
	if eventHeader.Time-aAnchor.Time != 86_400 {
		t.Fatal("wrong modeled historical depth")
	}
	sender := "0x" + strings.Repeat("c", 40)
	chain.positive = scanner.Log{Address: scanner.USDC, Topics: []string{scanner.Transfer,
		usdcSplitTopic(sender), usdcSplitTopic(b)},
		Data: fmt.Sprintf("0x%064x", 123), Tx: "0x" + strings.Repeat("d", 64),
		BlockHash: eventHeader.Hash, Number: fmt.Sprintf("0x%x", eventHeader.Height), TxIndex: "0x0", Index: "0x0"}

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(project, address string, h scanner.Header) {
		t.Helper()
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','split cursor')", project)
		exec("INSERT INTO huetix_m0.recipients(address,project_id) VALUES($1,$2)", address, project)
		exec(`INSERT INTO huetix_m0.usdc_scan_cursors(recipient,project_id,start_height,height,block_hash,block_time,checked)
			VALUES($1,$2,$3::bigint+1,$3,$4,$5,true)`, address, project, h.Height, h.Hash, h.Time)
	}
	seed(aID, a, aAnchor)
	seed(bID, b, bAnchor)

	rpc := httptest.NewServer(http.HandlerFunc(chain.serve))
	defer rpc.Close()
	path := filepath.Join(t.TempDir(), "fixture-source")
	if err := os.WriteFile(path, []byte(rpc.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Workers{db: db}
	if err := w.ConfigureUSDC(USDCRuntimeConfig{Schema: true, SourceFile: path}); err != nil {
		t.Fatal("stock USDC configuration refused fixture source", err)
	}
	defer w.usdc.source.Close()
	worker := w.usdc.observation
	if worker == nil || w.usdc.quote != nil || w.usdc.preview != nil {
		t.Fatal("expected configured scoped scanner with issuance and preview off")
	}

	// Separate B-only proof control with the same source and saved B anchor:
	// actual scanner validates contract, exact numeric header, receipt and
	// log occurrence. Only the in-memory probe sees its verified range.
	probe := &usdcSplitProofStore{cursor: scanner.Cursor{Recipient: b, Height: bAnchor.Height, Hash: bAnchor.Hash}}
	controlScanner := scanner.Scanner{Source: w.usdc.source, Store: probe, TokenScope: scanner.USDCOnly, MaxBlocks: 1, GroupSize: 1}
	moved, err := controlScanner.Step(ctx)
	wantEvent := scanner.Event{ChainID: scanner.ChainID, TxHash: chain.positive.Tx, Contract: scanner.USDC,
		Topics: chain.positive.Topics, Data: chain.positive.Data, From: sender, Recipient: b, RawAmount: "123",
		BlockHash: eventHeader.Hash, BlockHeight: eventHeader.Height, BlockTime: eventHeader.Time,
		Ordinal: 0, TxIndex: 0, GlobalIndex: 0}
	if err != nil || !moved || !probe.called || probe.end != eventHeader ||
		!reflect.DeepEqual(probe.events, []scanner.Event{wantEvent}) {
		t.Fatal("stock scanner did not verify the exact B-only control event", err)
	}
	chain.mu.Lock()
	control := len(chain.ranges) == 1 && chain.ranges[0] == (usdcSplitRange{usdcSplitHead, usdcSplitHead, usdcSplitTopic(b)}) &&
		chain.receiptHits == 1
	chain.ranges, chain.receiptHits = nil, 0
	chain.mu.Unlock()
	if !control {
		t.Fatal("unexpected control wire scope")
	}

	check := func(project, address string, initial, want scanner.Header) {
		t.Helper()
		var exact bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.usdc_scan_cursors
		   WHERE (project_id,recipient,start_height,height,block_hash,block_time,checked,incident)
		      =($1,$2,$3,$4,$5,$6,true,false))`, project, address, initial.Height+1, want.Height, want.Hash, want.Time).Scan(&exact)
		if err != nil || !exact {
			t.Fatal("saved cursor did not match exact immutable anchor and observed end", err)
		}
	}
	check(aID, a, aAnchor, aAnchor)
	check(bID, b, bAnchor, bAnchor)
	for i := uint64(0); i < usdcSplitPasses; i++ {
		chain.mu.Lock()
		chain.head = usdcSplitHead + 2*i
		chain.mu.Unlock()
		moved, err := worker.Step(ctx)
		if err != nil || !moved {
			t.Fatal("expected verified progress in bounded scope", err)
		}
		check(aID, a, aAnchor, chain.header(aAnchor.Height+128*(i+1)))
		check(bID, b, bAnchor, bAnchor)
		if _, ok := worker.readyProof(b); ok {
			t.Fatal("unvisited B disclosed a fresh issuance proof")
		}
	}

	var expected []usdcSplitRange
	for i := uint64(0); i < usdcSplitPasses; i++ {
		base := aAnchor.Height + 128*i
		expected = append(expected, usdcSplitRange{base + 1, base + 128, usdcSplitTopic(a)})
	}
	chain.mu.Lock()
	exactScopes := reflect.DeepEqual(chain.ranges, expected) && chain.receiptHits == 0
	finalHead := chain.head
	chain.mu.Unlock()
	if !exactScopes || finalHead-bAnchor.Height <= 8 || finalHead-(aAnchor.Height+128*usdcSplitPasses) >= usdcSplitGap {
		t.Fatal("missing bounded oldest-first, rising-tip and net-catch-up witness")
	}
	var empty bool
	err = db.QueryRowContext(ctx, `SELECT
	  NOT EXISTS(SELECT FROM huetix_m0.usdc_inbox) AND NOT EXISTS(SELECT FROM huetix_m0.orders)
	  AND NOT EXISTS(SELECT FROM huetix_m0.payment_effects) AND NOT EXISTS(SELECT FROM huetix_m0.callback_outbox)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatal("the unvisited finalized fixture must not produce an inbox, invoice, effect or outbox", err)
	}
	t.Logf("USDC_SPLIT_CURSOR_RECOVERY_WITNESS: history_blocks=%d modeled_history_seconds=%d passes=%d finalized_advance=%d A_advance=%d A_remaining=%d B_advance=0 B_remaining=%d B_scoped_ranges=0 worker_receipts=0",
		usdcSplitGap, eventHeader.Time-aAnchor.Time, len(expected), finalHead-usdcSplitHead,
		128*usdcSplitPasses, finalHead-(aAnchor.Height+128*usdcSplitPasses), finalHead-bAnchor.Height)
}
