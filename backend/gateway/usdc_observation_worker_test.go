package gateway_test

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

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

func TestUSDCObservationRequiresExplicitEnable(t *testing.T) {
	w, err := gateway.NewUSDCObservationWorker(nil, nil, gateway.USDCObservationConfig{})
	if w != nil || !errors.Is(err, gateway.ErrUSDCObservationDisabled) {
		t.Fatal("default inadvertently created an observation lane", err)
	}
	if ok, err := w.Step(t.Context()); ok || !errors.Is(err, gateway.ErrUSDCObservationDisabled) {
		t.Fatal("disabled observation made progress", ok, err)
	}
}

type usdcWorkerRPC struct {
	t                      *testing.T
	mu                     sync.Mutex
	head, base, badNumeric uint64
	calls, filtered        int
	recipient              string
}

func (f *usdcWorkerRPC) header(n uint64) scanner.Header {
	return scanner.Header{Height: n, Time: f.base + n - 200, Hash: fmt.Sprintf("0x%064x", n+900000)}
}
func quantityUSDCWorker(n uint64) string    { return fmt.Sprintf("0x%x", n) }
func topicUSDCWorker(address string) string { return "0x" + strings.Repeat("0", 24) + address[2:] }
func (f *usdcWorkerRPC) set(head, bad uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head, f.badNumeric = head, bad
}
func (f *usdcWorkerRPC) tally() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.filtered
}
func (f *usdcWorkerRPC) getLog() scanner.Log {
	h := f.header(202)
	return scanner.Log{Address: usdcstore.Contract, Topics: []string{scanner.Transfer, topicUSDCWorker("0x" + strings.Repeat("c", 40)), topicUSDCWorker(f.recipient)}, Data: fmt.Sprintf("0x%064x", 123),
		Tx: "0x" + strings.Repeat("d", 64), BlockHash: h.Hash, Number: quantityUSDCWorker(202), TxIndex: "0x2", Index: "0x5"}
}
func (f *usdcWorkerRPC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	var q struct {
		Method string
		Params []json.RawMessage
	}
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&q) != nil {
		w.WriteHeader(400)
		return
	}
	var result any
	switch q.Method {
	case "eth_chainId":
		result = "0x38"
	case "eth_getBlockByNumber":
		var tag string
		if len(q.Params) != 2 || json.Unmarshal(q.Params[0], &tag) != nil || string(q.Params[1]) != "false" {
			f.t.Error("unexpected block call")
			w.WriteHeader(400)
			return
		}
		n := f.head
		if tag != "finalized" {
			var e error
			n, e = strconv.ParseUint(strings.TrimPrefix(tag, "0x"), 16, 64)
			if e != nil || n < 200 || n > f.head {
				f.t.Error("block outside fixture")
				w.WriteHeader(400)
				return
			}
		}
		h := f.header(n)
		if tag != "finalized" && n == f.badNumeric {
			h.Hash = f.header(n + 300).Hash
		}
		result = map[string]string{"number": quantityUSDCWorker(h.Height), "hash": h.Hash, "timestamp": quantityUSDCWorker(h.Time)}
	case "eth_getLogs":
		var filter struct {
			Address, FromBlock, ToBlock string
			Topics                      []json.RawMessage
		}
		want := strconv.Quote(scanner.Transfer)
		if len(q.Params) != 1 || json.Unmarshal(q.Params[0], &filter) != nil || filter.Address != usdcstore.Contract ||
			len(filter.Topics) != 3 || string(filter.Topics[0]) != want || string(filter.Topics[1]) != "null" ||
			string(filter.Topics[2]) != "["+strconv.Quote(topicUSDCWorker(f.recipient))+"]" {
			f.t.Error("observer requested an unauthorized recipient or contract")
			w.WriteHeader(400)
			return
		}
		f.filtered++
		lo, e1 := strconv.ParseUint(strings.TrimPrefix(filter.FromBlock, "0x"), 16, 64)
		hi, e2 := strconv.ParseUint(strings.TrimPrefix(filter.ToBlock, "0x"), 16, 64)
		if e1 != nil || e2 != nil || lo > hi || hi > f.head {
			f.t.Error("range outside fixture")
			w.WriteHeader(400)
			return
		}
		logs := []scanner.Log{}
		if lo <= 202 && hi >= 202 {
			logs = append(logs, f.getLog())
		}
		result = logs
	case "eth_getTransactionReceipt":
		l := f.getLog()
		if len(q.Params) != 1 || string(q.Params[0]) != strconv.Quote(l.Tx) {
			f.t.Error("unexpected receipt")
			w.WriteHeader(400)
			return
		}
		result = scanner.Receipt{Tx: l.Tx, BlockHash: l.BlockHash, Number: l.Number, TxIndex: l.TxIndex, Status: "0x1", Logs: []scanner.Log{l}}
	default:
		f.t.Error("unexpected provider method")
		w.WriteHeader(400)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
}

// Run only on the explicitly marked, empty PostgreSQL 18 Unix-socket fixture.
// Database usdc_observation_fixture belongs to usdc_observe_migrate; the
// separate restricted usdc_observe_runtime has CONNECT but no DDL rights.
func TestUSDCObservationRestartDisposablePG(t *testing.T) {
	socket := os.Getenv("HUETIX_USDC_OBSERVE_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("dedicated Unix-socket-only PostgreSQL 18 fixture not configured")
	}
	if !filepath.IsAbs(socket) || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-usdc-worker.") {
		t.Fatal("invalid disposable fixture socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	mig, err := database.Open(ctx, "host="+socket+" dbname=usdc_observation_fixture user=usdc_observe_migrate sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	var isolated bool
	err = mig.QueryRowContext(ctx, `SELECT current_database()='usdc_observation_fixture' AND current_user='usdc_observe_migrate'
	  AND `+database.SupportedPostgreSQL18SQL+` AND inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
	  AND to_regnamespace('huetix_m0') IS NULL
	  AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:usdc-observation-worker'`).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatal("requires a new and marked dedicated PostgreSQL 18 fixture", err)
	}
	steps := append(gateway.Migrations(), gateway.USDCMigration(), gateway.USDCIssuanceMigration())
	if err = database.Migrate(ctx, mig, "usdc_observe_runtime", steps); err != nil {
		t.Fatal(err)
	}
	dsn := "host=" + socket + " dbname=usdc_observation_fixture user=usdc_observe_runtime sslmode=disable"
	db, err := database.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	if err = database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	fact := func(want, q string, args ...any) {
		t.Helper()
		var got string
		if e := db.QueryRowContext(ctx, q, args...).Scan(&got); e != nil || got != want {
			t.Fatalf("want %q got %q err=%v: %s", want, got, e, q)
		}
	}
	a, b := "0x"+strings.Repeat("a", 40), "0x"+strings.Repeat("b", 40)
	pA, pB := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32)
	for _, o := range []struct{ project, address string }{{pA, a}, {pB, b}} {
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", o.project)
		exec("INSERT INTO huetix_m0.recipients(address,project_id) VALUES($1,$2)", o.address, o.project)
		exec("UPDATE huetix_m0.projects SET current_address=$2 WHERE id=$1", o.project, o.address)
	}
	f := &usdcWorkerRPC{t: t, head: 200, base: uint64(time.Now().Add(-2 * time.Second).Unix()), recipient: b}
	h := f.header(200)
	if err = (scanner.PGStore{DB: db}).RegisterNew(ctx, h); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(f)
	defer s.Close()
	src, err := scanner.NewHTTP(s.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	cfg := gateway.USDCObservationConfig{Enabled: true, MaxBlocks: 8, GroupSize: 16}
	w, err := gateway.NewUSDCObservationWorker(db, src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ok, e := w.Step(ctx); ok || e != nil {
		t.Fatal("idle worker advanced", ok, e)
	}
	if req, _ := f.tally(); req != 0 {
		t.Fatal("unregistered USDC made source calls", req)
	}
	fact("0", "SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors")
	fact("2", "SELECT count(*)::text FROM huetix_m0.scan_cursors WHERE height=200")

	// The authorized runtime owner will eventually call this explicitly.
	// No registration, implicit authorization, or ready-to-issue result
	// comes from constructing the worker or observing a healthy source.
	exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile) VALUES($1,1,'https://usdc.example.org/hook','fixture-usdc-observer-secret',$2)", pB, usdcstore.CallbackProfile)
	exec("UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1", pB)
	if err = (usdcstore.Store{DB: db}).Register(ctx, pB, b, h); err != nil {
		t.Fatal(err)
	}
	f.set(201, 201)
	if ok, e := w.Step(ctx); ok || !errors.Is(e, scanner.ErrAdmissionContradiction) {
		t.Fatal("contradictory startup header was accepted", ok, e)
	}
	fact("200", "SELECT height::text FROM huetix_m0.usdc_scan_cursors WHERE NOT checked AND NOT incident")
	f.set(201, 0)
	if ok, e := w.Step(ctx); !ok || e != nil {
		t.Fatal("first bounded scoped range", ok, e)
	}
	fact("201", "SELECT height::text FROM huetix_m0.usdc_scan_cursors WHERE checked AND NOT incident")
	fact("1", "SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1", b)
	if ok, err := w.Ready(ctx, b); !ok || err != nil {
		t.Fatal("verified checked and opted-in watch did not become ready", ok, err)
	}

	f.set(202, 0)
	calls, _ := f.tally()
	disabled := cfg
	disabled.Enabled = false
	absent, e := gateway.NewUSDCObservationWorker(db, src, disabled)
	if absent != nil || !errors.Is(e, gateway.ErrUSDCObservationDisabled) {
		t.Fatal("disabled worker created a pass", e)
	}
	if n, _ := f.tally(); n != calls {
		t.Fatal("disabled worker accessed provider", n, calls)
	}
	fact("201", "SELECT height::text FROM huetix_m0.usdc_scan_cursors")
	exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,2,'https://usdc.example.org/hook','fixture-no-new-usdc-secret')", pB)
	exec("UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1", pB)
	db.Close()
	db, err = database.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	src2, err := scanner.NewHTTP(s.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer src2.Close()
	w2, err := gateway.NewUSDCObservationWorker(db, src2, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.set(202, 201)
	if ok, e := w2.Step(ctx); ok || !errors.Is(e, scanner.ErrAdmissionContradiction) {
		t.Fatal("reopen overwrote saved checkpoint", ok, e)
	}
	fact("201", "SELECT height::text FROM huetix_m0.usdc_scan_cursors WHERE checked AND NOT incident")
	f.set(202, 0)
	if ok, e := w2.Step(ctx); !ok || e != nil {
		t.Fatal("reopen missed old authorized obligation", ok, e)
	}
	fact("202", "SELECT height::text FROM huetix_m0.usdc_scan_cursors WHERE checked AND NOT incident")
	fact("1", "SELECT count(*)::text FROM huetix_m0.usdc_inbox WHERE contract=$1 AND recipient=$2 AND raw_amount=123 AND ordinal=0 AND NOT incident", usdcstore.Contract, b)
	fact("2", "SELECT count(*)::text FROM huetix_m0.scan_cursors WHERE height=200 AND NOT incident")
	fact("0", "SELECT count(*)::text FROM huetix_m0.inbox")
	if _, queries := f.tally(); queries != 2 {
		t.Fatal("unexpected scoped reads", queries)
	}

	if ok, err := w2.Ready(ctx, b); ok || err != nil {
		t.Fatal("callback opt-out must block new issuance, not old observation", ok, err)
	}
	f.set(203, 202)
	if ok, e := w2.Step(ctx); ok || !errors.Is(e, scanner.ErrFinality) {
		t.Fatal("established contradiction did not hold the exact watch", ok, e)
	}
	calls, _ = f.tally()
	if ok, e := w2.Step(ctx); ok || e != nil {
		t.Fatal("all-held scope should be idle", ok, e)
	}
	if n, _ := f.tally(); n != calls {
		t.Fatal("all-held scope made provider requests", n, calls)
	}
	fact("202", "SELECT height::text FROM huetix_m0.usdc_scan_cursors WHERE incident")
	fact("1", "SELECT count(*)::text FROM huetix_m0.usdc_inbox WHERE recipient=$1 AND incident", b)
}
