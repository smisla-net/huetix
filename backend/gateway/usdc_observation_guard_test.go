package gateway_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// This stands on a separate virgin, marked network-none PG18.6 fixture;
// migration and runtime identities must be independent. Never call it on a
// live or shared database.
func TestUSDCScopedReadinessAndDurableHeaderHold(t *testing.T) {
	socket := os.Getenv("HUETIX_USDC_GUARD_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("dedicated Unix-socket-only PG18.6 not configured")
	}
	if !filepath.IsAbs(socket) || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-usdc-guard.") {
		t.Fatal("invalid disposable guard socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const dbName = "usdc_guard_fixture"
	const migrateRole = "usdc_guard_migrate"
	const runtimeRole = "usdc_guard_runtime"
	baseDSN := "host=" + socket + " dbname=" + dbName + " sslmode=disable user="
	mig, err := database.Open(ctx, baseDSN+migrateRole)
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	var isolated bool
	err = mig.QueryRowContext(ctx, "SELECT current_database()=$1 AND current_user=$2 AND current_setting('server_version_num')='180006' AND inet_server_addr() IS NULL AND current_setting('listen_addresses')='' AND to_regnamespace('huetix_m0') IS NULL AND shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:usdc-observation-guard'", dbName, migrateRole).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatal("expected fresh marked network-none PostgreSQL 18.6", err)
	}
	steps := append(gateway.Migrations(), gateway.USDCMigration(), gateway.USDCIssuanceMigration())
	if err := database.Migrate(ctx, mig, runtimeRole, steps); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(ctx, baseDSN+runtimeRole)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	execute := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	fact := func(q string, args ...any) string {
		t.Helper()
		var result string
		if err := db.QueryRowContext(ctx, q, args...).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	a, b := "0x"+strings.Repeat("a", 40), "0x"+strings.Repeat("b", 40)
	projectA, projectB := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32)
	for _, v := range []struct{ project, address string }{{projectA, a}, {projectB, b}} {
		execute("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", v.project)
		execute("INSERT INTO huetix_m0.recipients(address,project_id) VALUES($1,$2)", v.address, v.project)
		execute("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile) VALUES($1,1,'https://merchant.example.org/paid','fixture-observation-guard-key',$2)", v.project, usdcstore.CallbackProfile)
		execute("UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1", v.project, v.address)
	}
	rpc := &usdcWorkerRPC{t: t, head: 203, base: uint64(time.Now().Unix()), recipient: b}
	h200, h201, h202 := rpc.header(200), rpc.header(201), rpc.header(202)
	if err := (scanner.PGStore{DB: db}).RegisterNew(ctx, h200); err != nil {
		t.Fatal(err)
	}
	store := usdcstore.Store{DB: db}
	if err := store.Register(ctx, projectB, b, h202); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rpc)
	defer srv.Close()
	source, err := scanner.NewHTTP(srv.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	cfg := gateway.USDCObservationConfig{Enabled: true, MaxBlocks: 8, GroupSize: 16}
	w, err := gateway.NewUSDCObservationWorker(db, source, cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkReady := func(worker *gateway.USDCObservationWorker, addr string, want bool) {
		t.Helper()
		if ready, err := worker.Ready(ctx, addr); err != nil || ready != want {
			t.Fatalf("readiness for %s want %v, got %v (%v)", addr, want, ready, err)
		}
	}
	checkReady(w, b, false)
	if ok, err := w.Step(ctx); !ok || err != nil {
		t.Fatal("independent B qualification", ok, err)
	}
	checkReady(w, b, true)

	// A is a previously enrolled project with earlier legitimate USDC
	// evidence. Seed a previously verified range using exactly the staged
	// store, issue a real invoice, and settle only one of two observations.
	if err := store.Register(ctx, projectA, a, h200); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitObservations(ctx, []scanner.Cursor{{Recipient: a, Height: h200.Height, Hash: h200.Hash}}, h201, nil, true); err != nil {
		t.Fatal(err)
	}
	issuer := usdcstore.Issuer{DB: db, CheckoutOrigin: "https://checkout.example.org",
		Quote: func(context.Context) (usdcstore.Quote, error) {
			return usdcstore.Quote{RateUSDPerUSDC: "1", SourceVersion: "fixture-approved", ObservedAt: time.Now()}, nil
		},
		OpenReadiness: func(_ context.Context, target usdcstore.IssueTarget) (usdcstore.IssueLease, error) {
			if target.Recipient != a {
				return nil, nil
			}
			return func(b usdcstore.IssueBoundary) func() {
				if b.IssueTarget != target {
					return nil
				}
				return func() {}
			}, nil
		}}
	inv, issued, err := issuer.CreateAuthorized(ctx, projectA, orderstore.Intent{ExternalOrderID: "durable-guard-a", PriceUSD: "12.30"},
		func(_ context.Context, _ *sql.Tx, id string) error {
			if id != projectA {
				return errors.New("fixture scope denied")
			}
			return nil
		})
	if err != nil || !issued {
		t.Fatal("seed a real A invoice", issued, err)
	}
	amount, ok := new(big.Int).SetString(inv.RawAmount, 10)
	if !ok || int64(h202.Time) < inv.CreatedAt.Unix() {
		t.Fatal("invalid fixture amount or receiving time")
	}
	makeEvent := func(key string, index uint64) scanner.Event {
		from := "0x" + strings.Repeat("c", 40)
		return scanner.Event{ChainID: 56, TxHash: "0x" + strings.Repeat(key, 64), Contract: usdcstore.Contract,
			Topics: []string{scanner.Transfer, topicUSDCWorker(from), topicUSDCWorker(a)}, Data: fmt.Sprintf("0x%064x", amount),
			From: from, Recipient: a, RawAmount: inv.RawAmount, BlockHash: h202.Hash, BlockHeight: h202.Height, BlockTime: h202.Time,
			TxIndex: index, GlobalIndex: index}
	}
	paid, queued := makeEvent("1", 1), makeEvent("2", 2)
	if err := store.CommitObservations(ctx, []scanner.Cursor{{Recipient: a, Height: h201.Height, Hash: h201.Hash}}, h202, []scanner.Event{paid, queued}, true); err != nil {
		t.Fatal(err)
	}
	key := func(e scanner.Event) settlement.Key {
		return settlement.Key{ChainID: 56, TxHash: e.TxHash, Ordinal: e.Ordinal}
	}
	consumer := usdcstore.Consumer{DB: db}
	result, err := consumer.Process(ctx, key(paid))
	if err != nil || result.Disposition != settlement.Booked || result.TradeID != inv.TradeID {
		t.Fatal("expected a genuine prior Paid with outbox", result, err)
	}
	capture := func() [3]string {
		return [3]string{
			fact("SELECT to_jsonb(o)::text FROM huetix_m0.orders o WHERE trade_id=$1 AND status='paid'", inv.TradeID),
			fact("SELECT to_jsonb(e)::text FROM huetix_m0.payment_effects e WHERE trade_id=$1", inv.TradeID),
			fact("SELECT to_jsonb(o)::text FROM huetix_m0.callback_outbox o WHERE trade_id=$1", inv.TradeID),
		}
	}
	before := capture()

	rpc.set(203, 202)
	if ok, err := w.Step(ctx); ok || !errors.Is(err, scanner.ErrFinality) {
		t.Fatal("positive repeated contradiction should durably hold only A", ok, err)
	}
	checkReady(w, a, false)
	checkReady(w, b, true)
	checkCount := func(want string, q string, args ...any) {
		t.Helper()
		if got := fact(q, args...); got != want {
			t.Fatalf("want %s got %s (%s)", want, got, q)
		}
	}
	checkCount("1", "SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1 AND height=202 AND block_hash=$2 AND incident", a, h202.Hash)
	checkCount("1", "SELECT count(*)::text FROM huetix_m0.usdc_scan_incidents WHERE recipient=$1 AND cursor_height=202 AND kind='finalized_header_changed'", a)
	checkCount("2", "SELECT count(*)::text FROM huetix_m0.usdc_inbox WHERE recipient=$1 AND incident", a)
	checkCount("1", "SELECT count(*)::text FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1 AND height=203 AND checked AND NOT incident", b)
	checkCount("0", "SELECT count(*)::text FROM huetix_m0.usdc_scan_incidents WHERE recipient=$1", b)
	checkCount("2", "SELECT count(*)::text FROM huetix_m0.scan_cursors WHERE height=200 AND NOT incident")
	if result, err := consumer.Process(ctx, key(queued)); err != nil || result.Disposition != settlement.Incident {
		t.Fatal("pending staged money is not quarantined", result, err)
	}
	if before != capture() {
		t.Fatal("header hold rewrote A Paid, effect or frozen outbox")
	}

	// Reopen both the process and PostgreSQL. B verifies the same healthy
	// tip again, without shifting A's incident cursor or changing address.
	db.Close()
	db, err = database.Open(ctx, baseDSN+runtimeRole)
	if err != nil {
		t.Fatal(err)
	}
	src2, err := scanner.NewHTTP(srv.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer src2.Close()
	w2, err := gateway.NewUSDCObservationWorker(db, src2, cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkReady(w2, b, false)
	rpc.set(203, 203)
	if ok, err := w2.Step(ctx); ok || !errors.Is(err, scanner.ErrAdmissionContradiction) {
		t.Fatal("cold incoherent read manufactured readiness", ok, err)
	}
	checkReady(w2, b, false)
	rpc.set(203, 202)
	if ok, err := w2.Step(ctx); ok || err != nil {
		t.Fatal("restart shifted exact healthy checkpoint", ok, err)
	}
	checkReady(w2, b, true)
	checkReady(w2, a, false)
	if result, err := (usdcstore.Consumer{DB: db}).Process(ctx, key(queued)); err != nil || result.Disposition != settlement.Incident {
		t.Fatal("restart lost scoped durable hold", result, err)
	}
	if before != capture() {
		t.Fatal("restart/incident processing rewrote prior A outbox or Paid")
	}
	rpc.set(202, 202)
	if ok, err := w2.Step(ctx); ok || !errors.Is(err, scanner.ErrSourceBehind) {
		t.Fatal("regressed finalized view was treated as fresh", ok, err)
	}
	checkReady(w2, b, false)
}
