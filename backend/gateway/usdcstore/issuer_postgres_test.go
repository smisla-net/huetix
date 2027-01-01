package usdcstore_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// These independent storage tests simulate an admitted source. The mounted
// runtime test exercises the real scoped proof, including revocation races.
func fixtureIssueLease(_ context.Context, target usdcstore.IssueTarget) (usdcstore.IssueLease, error) {
	return func(b usdcstore.IssueBoundary) func() {
		if b.IssueTarget != target || b.Height == 0 || b.BlockHash == "" {
			return nil
		}
		return func() {}
	}, nil
}

func TestDisposablePostgresUSDCIssuance(t *testing.T) {
	md := fixtureDSN(t, "HUETIX_USDC_ISSUANCE_MIGRATION_DSN", mRole)
	rd := fixtureDSN(t, "HUETIX_USDC_ISSUANCE_RUNTIME_DSN", rRole)
	if md.Host != rd.Host {
		t.Fatal("fixture roles must use the same database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	migrate, err := database.Open(ctx, md.String())
	if err != nil {
		t.Fatal(err)
	}
	defer migrate.Close()
	var fixture bool
	err = migrate.QueryRowContext(ctx, `SELECT current_database()='huetix_usdc_disposable' AND
	  current_user='usdc_fixture_migration' AND current_setting('server_version_num')::integer=180006
	  AND to_regnamespace('huetix_m0') IS NULL AND
	  shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:bsc-usdc'`).Scan(&fixture)
	if err != nil || !fixture {
		t.Fatal("expected virgin marked PG18.6", err)
	}
	db, err := database.Open(ctx, rd.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(want int, q string, args ...any) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil || n != want {
			t.Fatalf("want %d got %d (%v): %s", want, n, err, q)
		}
	}
	base := gateway.Migrations()
	if len(base) != 7 {
		t.Fatal("candidate must not alter stock migration list")
	}
	base = append(base, gateway.USDCMigration())
	if err := database.Migrate(ctx, migrate, rRole, base); err != nil {
		t.Fatal(err)
	}
	pA, pB := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32)
	a, b := hx("a", 40), hx("b", 40)
	watches := usdcstore.Store{DB: db}
	for j, p := range []string{pA, pB} {
		addr := []string{a, b}[j]
		run("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", p)
		run("INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,99)", addr, p)
		run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile)
		  VALUES($1,1,'https://merchant.example.org/hook','test-local-callback-only','epusdt-ton-memo-v1')`, p)
		run("UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1", p, addr)
		if err := watches.Register(ctx, p, addr, hdr(99)); err != nil {
			t.Fatal(err)
		}
	}
	cohort, err := watches.Snapshot(ctx)
	if err != nil || len(cohort) != 2 {
		t.Fatal(err)
	}
	if err := watches.CommitObservations(ctx, cohort, hdr(100), nil, true); err != nil {
		t.Fatal(err)
	}

	proj := func(expected string) usdcstore.Authorize {
		return func(_ context.Context, _ *sql.Tx, got string) error {
			if got != expected {
				return errors.New("fixture scope denied")
			}
			return nil
		}
	}
	const origin = "https://checkout.example.org"
	old := orderstore.Store{DB: db, CheckoutOrigin: origin, TONCatalog: true, Ready: func(context.Context, string) (bool, error) { return true, nil },
		Quote: func(context.Context) (orderstore.Quote, error) {
			return orderstore.Quote{RateUSDPerUSDT: "0.8", SourceVersion: "bsc-fixture", ObservedAt: time.Now()}, nil
		},
		TONReady: func(string) bool { return true },
		TONQuote: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "3", SourceVersion: "ton-fixture", ObservedAt: time.Now()}, nil
		},
	}
	intent := func(ref, p string) orderstore.Intent { return orderstore.Intent{ExternalOrderID: ref, PriceUSD: p} }
	usdt, created, err := old.CreateAuthorized(ctx, pA, intent("legacy-usdt", "10.00"), proj(pA))
	if err != nil || !created || usdt.PayableRaw != "12500000000000000000" {
		t.Fatal("stock BSC failed", created, err)
	}

	ownerRaw := "0:" + strings.Repeat("7", 64)
	ownerAccount, err := tonsource.ParseAddress(ownerRaw)
	if err != nil {
		t.Fatal(err)
	}
	ownerFriendly := ownerAccount.Friendly(false)
	run("INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)", ownerRaw, pA, ownerFriendly)
	run("UPDATE huetix_m0.projects SET current_ton_owner_raw=$2 WHERE id=$1", pA, ownerRaw)
	run(`INSERT INTO huetix_m0.ton_watch(account_raw,last_lt,mc_seqno,source_profile,checked_at,receive_ready,source_state)
	  VALUES($1,0,1,'fixture',clock_timestamp(),true,'ready')`, ownerRaw)
	ton, newTON, err := old.CreateTONAuthorized(ctx, pA, intent("legacy-ton", "10.00"), proj(pA))
	if err != nil || !newTON || ton.TON == nil || ton.PayableRaw != "3333333334" {
		t.Fatal("stock TON failed", newTON, err)
	}

	ninth := append(base, gateway.USDCIssuanceMigration())
	for j := 0; j < 2; j++ {
		if err := database.Migrate(ctx, migrate, rRole, ninth); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CheckRuntime(ctx, db, ninth); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, base); err == nil {
		t.Fatal("previous writer accepted nine-step schema")
	}
	var quotes atomic.Int32
	rate := "0.8"
	failure := false
	quoteTime := time.Now()
	issuer := usdcstore.Issuer{DB: db, CheckoutOrigin: origin, OpenReadiness: fixtureIssueLease,
		Quote: func(context.Context) (usdcstore.Quote, error) {
			quotes.Add(1)
			if failure {
				return usdcstore.Quote{}, errors.New("fixture pricing unavailable")
			}
			return usdcstore.Quote{RateUSDPerUSDC: rate, SourceVersion: "actual-usdc-fixture", ObservedAt: quoteTime}, nil
		}}
	for _, ref := range []string{"legacy-usdt", "legacy-ton"} {
		if _, created, err := issuer.CreateAuthorized(ctx, pA, intent(ref, "10.00"), proj(pA)); created ||
			!errors.Is(err, orderstore.ErrIntentConflict) {
			t.Fatal("shared cross-method identity not fenced", ref, err)
		}
	}
	if quotes.Load() != 0 {
		t.Fatal("legacy identity collision fetched a quote")
	}
	if _, made, err := issuer.CreateAuthorized(ctx, pA, intent("not-enrolled", "10"), proj(pA)); made ||
		!errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatal("unqualified old callback accepted", err)
	}
	count(0, "SELECT count(*) FROM huetix_m0.orders WHERE external_order_id='not-enrolled'")
	for _, p := range []string{pA, pB} {
		run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile,ton_profile)
		  VALUES($1,2,'https://merchant.example.org/hook','test-usdc-opt-in-callback',$2,'epusdt-ton-memo-v1')`, p, usdcstore.CallbackProfile)
		run("UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1", p)
	}
	a1, yes, err := issuer.CreateAuthorized(ctx, pA, intent("same-usdc", "10.00"), proj(pA))
	if err != nil || !yes || a1.Amount != "12.50" || a1.RawAmount != "12500000000000000000" ||
		a1.Method != usdcstore.Method || a1.Contract != usdcstore.Contract || a1.ChainID != 56 || a1.Decimals != 18 ||
		a1.Recipient != a || a1.CallbackVersion != 2 || a1.CallbackProfile != usdcstore.CallbackProfile ||
		a1.ExpiresAt.Sub(a1.CreatedAt) != 20*time.Minute {
		t.Fatalf("wrong A: %+v %v", a1, err)
	}
	b1, yes, err := issuer.CreateAuthorized(ctx, pB, intent("same-usdc", "10"), proj(pB))
	if err != nil || !yes || b1.RawAmount != a1.RawAmount || b1.Recipient != b || b1.TradeID == a1.TradeID {
		t.Fatal("A/B shared intent or isolated amount incorrect", err)
	}
	a2, yes, err := issuer.CreateAuthorized(ctx, pA, intent("different-usdc", "10.00"), proj(pA))
	if err != nil || !yes || a2.Amount != "12.51" || a2.Adjustment != "0.01" || a2.RawAmount != "12510000000000000000" {
		t.Fatalf("same rail reserve did not prevent collision: %+v %v", a2, err)
	}
	count(2, `SELECT count(*) FROM huetix_m0.amount_reservations
	  WHERE recipient=$1 AND payable_raw=12500000000000000000 AND token_contract IN ($2,$3)`, a, scanner.USDT, usdcstore.Contract)
	if _, made, err := issuer.CreateAuthorized(ctx, pA, intent("same-usdc", "10"), proj(pB)); made || err == nil {
		t.Fatal("wrong authenticated scope obtained A's replay")
	}

	rate = "0.67"
	failure = true
	before := quotes.Load()
	replay, yes, err := issuer.CreateAuthorized(ctx, pA, intent("same-usdc", "10"), proj(pA))
	if err != nil || yes || replay != a1 || quotes.Load() != before {
		t.Fatalf("framework repriced snapshot: %+v %v", replay, err)
	}
	if _, made, err := issuer.CreateAuthorized(ctx, pA, intent("same-usdc", "11"), proj(pA)); made ||
		!errors.Is(err, orderstore.ErrIntentConflict) {
		t.Fatal("changed price accepted", err)
	}
	if _, made, err := issuer.CreateAuthorized(ctx, pA, intent("outage", "10"), proj(pA)); made ||
		!errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatal("missing quote did not fail closed", err)
	}
	count(0, "SELECT count(*) FROM huetix_m0.orders WHERE external_order_id='outage'")
	failure = false
	rate = "0.80"
	quoteTime = time.Now().Add(-6 * time.Minute)
	if _, made, err := issuer.CreateAuthorized(ctx, pA, intent("stale", "10"), proj(pA)); made ||
		!errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatal("stale quote admitted", err)
	}
	quoteTime = time.Now()

	// Two issuers racing on the same project/external reference have one
	// common database identity, even though old readers do not yet decode USDC.
	var w sync.WaitGroup
	var one, two bool
	var firstErr, secondErr error
	gate := make(chan struct{})
	w.Add(2)
	go func() {
		defer w.Done()
		<-gate
		_, one, firstErr = issuer.CreateAuthorized(ctx, pA, intent("simultaneous-rails", "10"), proj(pA))
	}()
	go func() {
		defer w.Done()
		<-gate
		_, two, secondErr = old.CreateAuthorized(ctx, pA, intent("simultaneous-rails", "10"), proj(pA))
	}()
	close(gate)
	w.Wait()
	if one == two || (one && firstErr != nil) || (two && secondErr != nil) {
		t.Fatalf("shared cross-rail race %t %t: %v / %v", one, two, firstErr, secondErr)
	}
	count(1, "SELECT count(*) FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id='simultaneous-rails'", pA)
	one, two, firstErr, secondErr = false, false, nil, nil
	gate = make(chan struct{})
	w.Add(2)
	go func() {
		defer w.Done()
		<-gate
		_, one, firstErr = issuer.CreateAuthorized(ctx, pA, intent("simultaneous-native", "10"), proj(pA))
	}()
	go func() {
		defer w.Done()
		<-gate
		_, two, secondErr = old.CreateTONAuthorized(ctx, pA, intent("simultaneous-native", "10"), proj(pA))
	}()
	close(gate)
	w.Wait()
	if one == two || (one && firstErr != nil) || (two && secondErr != nil) {
		t.Fatalf("shared TON/USDC race %t %t: %v / %v", one, two, firstErr, secondErr)
	}
	count(1, "SELECT count(*) FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id='simultaneous-native'", pA)
	run("UPDATE huetix_m0.orders SET status='cancelled' WHERE trade_id=$1", a2.TradeID)
	stillHeld, made, err := issuer.CreateAuthorized(ctx, pA, intent("cannot-reuse-cancelled-slot", "10"), proj(pA))
	if err != nil || !made || stillHeld.RawAmount == a2.RawAmount {
		t.Fatal("cancelled original slot was released before original expiry", err)
	}
	rate = "0.67"
	newQuote, made, err := issuer.CreateAuthorized(ctx, pB, intent("fresh-new-price", "10"), proj(pB))
	if err != nil || !made || newQuote.BaseAmount != "14.93" || newQuote.RateUSDPerUSDC != "0.67" {
		t.Fatalf("new intent did not use fresh exact half-up price: %+v %v", newQuote, err)
	}
	prior, err := old.Get(ctx, pA, "legacy-usdt")
	if err != nil || prior.TradeID != usdt.TradeID || prior.PayableRaw != usdt.PayableRaw || prior.CallbackVersion != 1 {
		t.Fatal("old USDT quote mutated", err)
	}
	prior, err = old.Get(ctx, pA, "legacy-ton")
	if err != nil || prior.TradeID != ton.TradeID || prior.TON == nil || !reflect.DeepEqual(prior.TON, ton.TON) || prior.CallbackVersion != 1 {
		t.Fatal("old TON quote mutated", err)
	}
	count(0, "SELECT count(*) FROM huetix_m0.payment_effects")
	count(0, "SELECT count(*) FROM huetix_m0.callback_outbox")
	t.Log("old USDT/TON unchanged; USDC quotes/cent slots frozen by project and asset, callback explicitly accepted; shared cross-method race one winner")
}
