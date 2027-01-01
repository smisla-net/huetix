package gateway

import (
	"context"
	"database/sql"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestEthereumDelegatedOrderAdmissionPG(t *testing.T) {
	ctx, m, db := ethereumFixturePG(t)
	if err := database.Migrate(ctx, m, "eth_fixture_runtime", EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	rt := &ethRuntime{db: db, cfg: EthereumRuntimeConfig{Schema: true, USDC: true, Native: true, NativeIssuance: true}, epoch: "order-delegated-fixture",
		nativeSource: &nativeBoundariesSource{head: nativeBoundaryHead(now), plain: true},
		quoteNative: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "2000", SourceVersion: ethrail.NativeQuote, ObservedAt: now}, nil
		}}
	setupNativeBoundaryProject(t, ctx, db, rt)
	if _, err := rt.scanNativeOnce(ctx); err != nil {
		t.Fatal(err)
	}
	s := rt.store("https://checkout.example.test")
	s.DelegatedSchema = true
	auth := func(_ context.Context, _ *sql.Tx, p string) error {
		if p != nativeBoundaryProject {
			return orderstore.ErrInvalid
		}
		return nil
	}
	issue := func(id, method string) (orderstore.EthereumInvoice, bool, error) {
		return s.CreateAuthorized(ctx, nativeBoundaryProject, method, orderstore.Intent{ExternalOrderID: id, PriceUSD: "0.10"}, auth)
	}
	plain, newPlain, err := issue("legacy-plain", ethrail.Native)
	if err != nil || !newPlain {
		t.Fatalf("plain fixture issuance: %t %v", newPlain, err)
	}
	run := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	const enrollment = "actual-delegated-issue"
	const otherEnrollment = "wrong-delegated-issue"
	code := "0xef0100" + strings.Repeat("d", 40)
	run(`INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code) VALUES($1,$2,$3,$4)`, enrollment, nativeBoundaryProject, nativeBoundaryAddress, code)
	run(`INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time,checked_at)
 VALUES($1,150,150,$2,$3,clock_timestamp())`, enrollment, ethFixtureHash(150), now.Add(-5*time.Minute).Unix())
	route := orderstore.EthereumNativeRoute{EnrollmentID: enrollment, LatestHeight: 200, FinalizedHeight: 150, LatestTime: now.Unix(), FinalizedTime: now.Add(-5 * time.Minute).Unix(), PendingLimit: 1}
	allow := true
	s.NativeRoute = func(_ context.Context, project, recipient string) (orderstore.EthereumNativeRoute, bool, error) {
		return route, allow && project == nativeBoundaryProject && recipient == nativeBoundaryAddress, nil
	}
	s.Ready = func(context.Context, *sql.Tx, string, string, time.Time) (bool, error) {
		t.Fatal("ordinary readiness must not authorize an opted-in delegated account")
		return false, nil
	}
	allow = false
	if _, c, e := issue("not-enrolled", ethrail.Native); c || !errors.Is(e, orderstore.ErrPaymentNotReady) {
		t.Fatalf("route authorization not enforced %t %v", c, e)
	}
	allow = true
	route.EnrollmentID = otherEnrollment
	if _, c, e := issue("wrong-enrollment", ethrail.Native); c || !errors.Is(e, orderstore.ErrPaymentNotReady) {
		t.Fatalf("wrong enrollment not denied %t %v", c, e)
	}
	route.EnrollmentID = enrollment
	route.FinalizedHeight = 153
	if _, c, e := issue("watch-behind", ethrail.Native); c || !errors.Is(e, orderstore.ErrPaymentNotReady) {
		t.Fatalf("stale delegated watch was allowed %t %v", c, e)
	}
	route.FinalizedHeight = 150
	firstRoute := s.NativeRoute
	calls := 0
	s.NativeRoute = func(ctx context.Context, project, recipient string) (orderstore.EthereumNativeRoute, bool, error) {
		calls++
		r, ok, err := firstRoute(ctx, project, recipient)
		return r, ok && calls == 1, err
	}
	if _, created, ex := issue("revoked-before-commit", ethrail.Native); created || !errors.Is(ex, orderstore.ErrPaymentNotReady) || calls != 2 {
		t.Fatalf("revoked source terms reached commit: created=%t checks=%d error=%v", created, calls, ex)
	}
	if _, ex := s.Get(ctx, nativeBoundaryProject, "revoked-before-commit"); !errors.Is(ex, orderstore.ErrMissing) {
		t.Fatal("revoked invoice escaped rolled-back transaction", ex)
	}
	s.NativeRoute = firstRoute
	paid, newPaid, e := issue("delegated-actual-order", "ethereum.erc20")
	if e != nil || !newPaid || paid.Method != ethrail.Native || paid.Raw == plain.Raw || paid.RecipientHex != nativeBoundaryAddress || !strings.HasSuffix(paid.PaymentURL, "/pay/checkout/"+paid.TradeID) {
		t.Fatalf("delegated order shape or shared reservation: %+v %t %v", paid, newPaid, e)
	}
	var marked string
	var start, reserve int
	if e = db.QueryRowContext(ctx, `SELECT o.eth_delegated_enrollment_id,o.eth_start_height,
 (SELECT count(*) FROM huetix_m0.eth_amount_reservations r WHERE r.trade_id=o.trade_id AND r.payable_raw=o.payable_raw)
 FROM huetix_m0.orders o JOIN huetix_m0.eth_delegated_order d USING(trade_id) WHERE o.trade_id=$1 AND d.raw=o.payable_raw`, paid.TradeID).Scan(&marked, &start, &reserve); e != nil || marked != enrollment || start != 200 || reserve != 1 {
		t.Fatal("order marker, sidecar, reserve, and new inclusion boundary", marked, start, reserve, e)
	}
	allow = false
	prior, replayed, e := issue("delegated-actual-order", ethrail.Native)
	if e != nil || replayed || prior.TradeID != paid.TradeID || prior.Raw != paid.Raw {
		t.Fatalf("immutable replay with admission OFF: %+v %t %v", prior, replayed, e)
	}
	allow = true
	txid, block := ethFixtureHash(2400), ethFixtureHash(201)
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_delegated_fact(tx_id,enrollment_id,trade_id,project_id,sender,recipient_hex,raw,
block_number,block_time,block_hash,tx_index,tx_type,gas_limit,finalized_height,finalized_hash,finalized_time)
 SELECT $1,enrollment_id,trade_id,project_id,$2,recipient_hex,raw,201,$3,$4,0,2,30000,201,$4,$3
 FROM huetix_m0.eth_delegated_order WHERE trade_id=$5`, txid, "0x"+strings.Repeat("a", 40), paid.CreatedAt.Unix(), block, paid.TradeID); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_delegated_job(tx_id) VALUES($1)`, txid); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	if _, c, e := issue("backlogged", ethrail.Native); c || !errors.Is(e, orderstore.ErrPaymentNotReady) {
		t.Fatalf("scope backlog admitted new order: %t %v", c, e)
	}
	q := ethdelegated.PGProofQueue{DB: db}
	claim, found, e := q.Claim(ctx, 45*time.Second)
	if e != nil || !found || claim.Tx.TxHash != txid {
		t.Fatal("claim", found, e)
	}
	delta, _ := new(big.Int).SetString(paid.Raw, 10)
	applied, e := q.Complete(ctx, claim, ethdelegated.Completion{Outcome: ethdelegated.Positive, SourceGeneration: "fixture-source",
		Proof: &ethnative.DelegatedNetCredit{PreWei: "0", PostWei: delta.String(), GasUsed: 22000}})
	if e != nil || !applied {
		t.Fatal("positive", applied, e)
	}
	if _, c, e := issue("verified-but-unsettled", ethrail.Native); c || !errors.Is(e, orderstore.ErrPaymentNotReady) {
		t.Fatalf("unsettled verified backlog admitted new order: %t %v", c, e)
	}
	if ok, e := settlement.SettleEthereumDelegatedNext(ctx, db); !ok || e != nil {
		t.Fatal("settle", ok, e)
	}
	got, e := s.GetByTrade(ctx, paid.TradeID)
	if e != nil || got.TxID != txid || got.Status != "paid" {
		t.Fatal("buyer paid tx readback", got.Status, got.TxID, e)
	}
	own, e := s.Get(ctx, nativeBoundaryProject, "delegated-actual-order")
	if e != nil || own.TxID != txid || own.Status != "paid" {
		t.Fatal("owner paid tx readback", own.Status, own.TxID, e)
	}
	if _, e = s.GetByProjectTrade(ctx, "prj_"+strings.Repeat("2", 32), paid.TradeID); !errors.Is(e, orderstore.ErrMissing) {
		t.Fatal("cross-project lookup", e)
	}
	if next, c, e := issue("after-settlement", ethrail.Native); !c || e != nil || next.TradeID == paid.TradeID {
		t.Fatalf("scope did not reopen after settlement: %t %v", c, e)
	}
	waiting, e := s.GetByTrade(ctx, plain.TradeID)
	if e != nil || waiting.Status != "waiting" || waiting.TxID != "" {
		t.Fatal("old ordinary invoice was changed", waiting.Status, e)
	}
	t.Log("stock Create route, scoped fresh entry/sidecar and shared amount reservation; prior replay OFF; backlog hold; delegated Paid exact tx readback and ordinary Waiting preserved")
	const delegatedOnly = "delegated-only-order"
	addrOnly := "0x" + strings.Repeat("c", 40)
	txo, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer txo.Rollback()
	if e = rt.setProjectEthereum(ctx, txo, nativeBoundaryProject, addrOnly, true); e != nil {
		t.Fatal(e)
	}
	if e = txo.Commit(); e != nil {
		t.Fatal(e)
	}
	run(`INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code) VALUES($1,$2,$3,$4)`, delegatedOnly, nativeBoundaryProject, addrOnly, code)
	run(`INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time,checked_at)
VALUES($1,150,150,$2,$3,clock_timestamp())`, delegatedOnly, ethFixtureHash(150), now.Add(-5*time.Minute).Unix())
	route.EnrollmentID = delegatedOnly
	s.NativeRoute = func(_ context.Context, project, recipient string) (orderstore.EthereumNativeRoute, bool, error) {
		return route, project == nativeBoundaryProject && recipient == addrOnly, nil
	}
	fresh, c, e := issue("new-address-no-legacy-watch", ethrail.Native)
	if e != nil || !c || fresh.RecipientHex != addrOnly {
		t.Fatalf("delegated-only stock Create: %+v %t %v", fresh, c, e)
	}
	var legacyWatches int
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.eth_scan_watch WHERE recipient_hex=$1`, addrOnly).Scan(&legacyWatches); e != nil || legacyWatches != 0 {
		t.Fatal("new route secretly required creating ordinary watch", legacyWatches, e)
	}
	t.Log("first delegated-only Create succeeds without any ordinary ETH, USDT or USDC watch")

}
