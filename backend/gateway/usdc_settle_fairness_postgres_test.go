package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

func TestDisposableUSDCSettlementColdRotation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db := newUSDCFixtureRuntimeDB(t, ctx)
	world := &usdcColdRPC{
		head: 101, start: uint64(time.Now().Unix()), receipts: make(map[string]scanner.Receipt),
	}
	rpc := httptest.NewServer(http.HandlerFunc(world.serve))
	defer rpc.Close()
	source, err := scanner.NewHTTP(rpc.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	r := newUSDCColdFixtureRuntime(t, db, source)
	fence := r.fence
	consumer := usdcstore.Consumer{DB: db, Fence: fence}

	invoices, events := prepareUSDCColdFixture(t, ctx, db, world, fence, 6, 4, 5)
	var reserved []string
	for _, e := range events {
		reserved = append(reserved, e.Recipient)
	}
	// A-D consume the permitted probe budget and all fail canonical
	// receipt verification. E is deferred; later warm F must still settle.
	after, until, err := r.settleBatch(ctx, consumer, "", 4)
	if err != nil || !until.IsZero() || after != reserved[3] {
		t.Fatalf("first batch: marker %s, want last actually probed scope %s, throttle=%v err=%v", after, reserved[3], until, err)
	}
	world.assertProbes(t, events[0], events[1], events[2], events[3])
	for i, order := range invoices {
		assertUSDCCashflow(t, ctx, db, order, i == 5)
	}
	// The next round must reach E before returning to A-D, not silently
	// advance over E indefinitely. F did not spend probe budget or move
	// the cursor and must not be credited again.
	after, until, err = r.settleBatch(ctx, consumer, after, 4)
	if err != nil || !until.IsZero() || after != reserved[2] {
		t.Fatalf("second batch: marker %s, want %s, throttle=%v err=%v", after, reserved[2], until, err)
	}
	world.assertProbes(t, events[0], events[1], events[2], events[3], events[4], events[0], events[1], events[2])
	for i, order := range invoices {
		assertUSDCCashflow(t, ctx, db, order, i >= 4)
	}
}

func TestDisposableUSDCColdApplyPinsExactBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := newUSDCFixtureRuntimeDB(t, ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	world := &usdcColdRPC{head: 101, start: uint64(time.Now().Unix()),
		receipts: make(map[string]scanner.Receipt), receiptEntered: entered, receiptRelease: release}
	rpc := httptest.NewServer(http.HandlerFunc(world.serve))
	defer rpc.Close()
	source, err := scanner.NewHTTP(rpc.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	r := newUSDCColdFixtureRuntime(t, db, source)
	invoices, events := prepareUSDCColdFixture(t, ctx, db, world, r.fence, 1, 0, 1)
	done := make(chan error, 1)
	go func() {
		_, _, err := r.settleBatch(ctx, usdcstore.Consumer{DB: db, Fence: r.fence}, "", 4)
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("settlement finished before proving its cold receipt: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	world.mu.Lock()
	world.head = 102
	world.mu.Unlock()
	// Real observation still reaches the planned H+1 scan. Cancellation
	// must abort its wait for the commit gate, not advance the saved H
	// while the settlement's proof is anchored there.
	observe, stop := context.WithTimeout(ctx, 250*time.Millisecond)
	advanced, observeErr := r.observation.Step(observe)
	stop()
	if advanced || !errors.Is(observeErr, context.DeadlineExceeded) {
		t.Errorf("raced H+1 during cold proof: advanced=%v error=%v", advanced, observeErr)
	}
	var h int
	if err := db.QueryRowContext(ctx, "SELECT height FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1", events[0].Recipient).Scan(&h); err != nil || h != 101 {
		t.Errorf("cancelled observer changed the saved H before receipt applied: h=%d err=%v", h, err)
	}
	world.mu.Lock()
	scans := world.logReads
	world.mu.Unlock()
	if scans != 1 {
		t.Errorf("expected an actual USDC log-range probe before the gate, got %d", scans)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertUSDCCashflow(t, ctx, db, invoices[0], true)
	world.assertProbes(t, events[0])

	// A cancelled committer leaves no leaked gate/SQL scope. After the paid
	// transaction released its slot, real same-source observation can move
	// forward and the stored payment/effect/outbox stays unchanged.
	if advanced, err = r.observation.Step(ctx); err != nil || !advanced {
		t.Fatal("healthy H+1 could not advance after cold settlement", advanced, err)
	}
	if err = db.QueryRowContext(ctx, "SELECT height FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1", events[0].Recipient).Scan(&h); err != nil || h != 102 {
		t.Fatal("wrong durable frontier", h, err)
	}
	assertUSDCCashflow(t, ctx, db, invoices[0], true)
}

func newUSDCColdFixtureRuntime(t *testing.T, db *sql.DB, source *scanner.HTTP) *usdcRuntime {
	t.Helper()
	observer, err := NewUSDCObservationWorker(db, source, USDCObservationConfig{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return &usdcRuntime{db: db, source: source, observation: observer, fence: observer.store.Fence}
}

func prepareUSDCColdFixture(t *testing.T, ctx context.Context, db *sql.DB, world *usdcColdRPC,
	fence *usdcstore.SettlementFence, scopes, bad, firstWarm int) ([]usdcstore.Invoice, []scanner.Event) {
	t.Helper()
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	store := usdcstore.Store{DB: db}
	for i := range scopes {
		v := string(rune('a' + i))
		p, addr := "prj_"+strings.Repeat(v, 32), "0x"+strings.Repeat(v, 40)
		run("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", p)
		run("INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,100)", addr, p)
		run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile)
		  VALUES($1,1,$2,$3,$4)`, p, "https://shop-"+v+".example.org/hook", "synthetic-cold-callback-"+v, usdcstore.CallbackProfile)
		run("UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1", p, addr)
		if err := store.Register(ctx, p, addr, world.header(99)); err != nil {
			t.Fatal(err)
		}
	}
	cohort, err := store.Snapshot(ctx)
	if err != nil || len(cohort) != scopes {
		t.Fatal("fixture registration", len(cohort), err)
	}
	if err := store.CommitObservations(ctx, cohort, world.header(100), nil, true); err != nil {
		t.Fatal(err)
	}
	issuer := usdcstore.Issuer{DB: db, CheckoutOrigin: "https://buyer.example.org",
		OpenReadiness: func(context.Context, usdcstore.IssueTarget) (usdcstore.IssueLease, error) {
			return func(usdcstore.IssueBoundary) func() { return func() {} }, nil
		},
		Quote: func(context.Context) (usdcstore.Quote, error) {
			return usdcstore.Quote{RateUSDPerUSDC: "1", SourceVersion: "fixture-cold-rotation", ObservedAt: time.Now()}, nil
		}}
	stamp := world.header(101).Time
	var invoices []usdcstore.Invoice
	for i := range scopes {
		p := "prj_" + strings.Repeat(string(rune('a'+i)), 32)
		order, created, err := issuer.CreateAuthorized(ctx, p, orderstore.Intent{ExternalOrderID: "same-fixture-ref", PriceUSD: "1.00"},
			func(_ context.Context, _ *sql.Tx, actual string) error {
				if actual != p {
					return orderstore.ErrMissing
				}
				return nil
			})
		if err != nil || !created {
			t.Fatal("fixture invoice", p, created, err)
		}
		stamp = max(stamp, uint64(order.CreatedAt.Unix())+1)
		invoices = append(invoices, order)
	}
	world.mu.Lock()
	world.stamp101 = stamp
	var events []scanner.Event
	head := world.header(101)
	from := "0x" + strings.Repeat("9", 40)
	for i, order := range invoices {
		n, ok := new(big.Int).SetString(order.RawAmount, 10)
		if !ok {
			world.mu.Unlock()
			t.Fatal("nondecimal fixture")
		}
		e := scanner.Event{
			ChainID: 56, TxHash: fmt.Sprintf("0x%064x", i+500), Contract: usdcstore.Contract,
			BlockHeight: head.Height, BlockHash: head.Hash, BlockTime: head.Time,
			From: from, Recipient: order.Recipient, RawAmount: order.RawAmount, Data: fmt.Sprintf("0x%064x", n),
			Topics: []string{scanner.Transfer, "0x" + strings.Repeat("0", 24) + from[2:], "0x" + strings.Repeat("0", 24) + order.Recipient[2:]},
		}
		status := "0x1"
		if i < bad {
			status = "0x0"
		}
		log := scanner.Log{Address: e.Contract, Topics: e.Topics, Data: e.Data, Tx: e.TxHash, BlockHash: e.BlockHash,
			Number: sourceQuantity(e.BlockHeight), TxIndex: "0x0", Index: "0x0"}
		world.receipts[e.TxHash] = scanner.Receipt{Tx: e.TxHash, BlockHash: e.BlockHash, Number: log.Number,
			TxIndex: log.TxIndex, Status: status, Logs: []scanner.Log{log}}
		events = append(events, e)
	}
	world.mu.Unlock()

	cohort, err = store.Snapshot(ctx)
	if err != nil || len(cohort) != len(events) {
		t.Fatal("initial checked cohort", len(cohort), err)
	}
	if firstWarm > 0 {
		if err := store.CommitObservations(ctx, cohort[:firstWarm], head, events[:firstWarm], true); err != nil {
			t.Fatal(err)
		}
	}
	if firstWarm < len(events) {
		store.Fence = fence
		if err := store.CommitObservations(ctx, cohort[firstWarm:], head, events[firstWarm:], true); err != nil {
			t.Fatal(err)
		}
	}
	return invoices, events
}

func assertUSDCCashflow(t *testing.T, ctx context.Context, db *sql.DB, invoice usdcstore.Invoice, paid bool) {
	t.Helper()
	var status string
	var effects, callbacks int
	err := db.QueryRowContext(ctx, `SELECT status,
	 (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1),
	 (SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1)
	 FROM huetix_m0.orders WHERE trade_id=$1`, invoice.TradeID).Scan(&status, &effects, &callbacks)
	wantStatus, want := "waiting", 0
	if paid {
		wantStatus, want = "paid", 1
	}
	if err != nil || status != wantStatus || effects != want || callbacks != want {
		t.Fatalf("%s got %s/%d/%d, want %s/%d/%d err=%v", invoice.ProjectID, status, effects, callbacks, wantStatus, want, want, err)
	}
}

type usdcColdRPC struct {
	mu             sync.Mutex
	head, start    uint64
	stamp101       uint64
	receipts       map[string]scanner.Receipt
	probes         []string
	logReads       int
	receiptEntered chan struct{}
	receiptRelease <-chan struct{}
}

func (f *usdcColdRPC) header(h uint64) scanner.Header {
	stamp := f.start + h - 100
	if h >= 101 && f.stamp101 != 0 {
		stamp = f.stamp101 + h - 101
	}
	return scanner.Header{Height: h, Time: stamp, Hash: fmt.Sprintf("0x%064x", h+900)}
}

func (f *usdcColdRPC) assertProbes(t *testing.T, want ...scanner.Event) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.probes) != len(want) {
		t.Fatalf("receipt probes %v, want %d", f.probes, len(want))
	}
	for i := range want {
		if f.probes[i] != want[i].TxHash {
			t.Fatalf("probe %d = %s, want %s", i, f.probes[i], want[i].TxHash)
		}
	}
}

func (f *usdcColdRPC) serve(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var q struct {
		Method string
		Params []json.RawMessage
	}
	if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&q) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var result any
	switch q.Method {
	case "eth_chainId":
		result = "0x38"
	case "eth_getBlockByNumber":
		var tag string
		if len(q.Params) != 2 || json.Unmarshal(q.Params[0], &tag) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		h := f.head
		if tag != "finalized" {
			n, err := strconv.ParseUint(strings.TrimPrefix(tag, "0x"), 16, 64)
			if err != nil || n > f.head {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			h = n
		}
		b := f.header(h)
		result = map[string]string{"number": sourceQuantity(b.Height), "hash": b.Hash, "timestamp": sourceQuantity(b.Time)}
	case "eth_getTransactionReceipt":
		var key string
		if len(q.Params) != 1 || json.Unmarshal(q.Params[0], &key) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.probes = append(f.probes, key)
		r, ok := f.receipts[key]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result = r
		if f.receiptEntered != nil {
			enter, release := f.receiptEntered, f.receiptRelease
			f.receiptEntered = nil
			close(enter)
			f.mu.Unlock() // observation must be able to get H+1 concurrently
			select {
			case <-release:
			case <-req.Context().Done():
			}
			f.mu.Lock()
		}
	case "eth_getLogs":
		f.logReads++
		result = []scanner.Log{}
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
}
