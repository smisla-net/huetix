package gateway

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

type nativeBoundariesSource struct {
	head     ethsource.Heads
	plain    bool
	proofErr error
}

func (s *nativeBoundariesSource) Heads(context.Context) (ethsource.Heads, error) { return s.head, nil }
func (s *nativeBoundariesSource) Header(context.Context, int64) (ethsource.Header, error) {
	return s.head.Finalized, nil
}
func (s *nativeBoundariesSource) VerifyRecipient(context.Context, string, ethsource.Header) (bool, error) {
	return s.plain, s.proofErr
}
func (s *nativeBoundariesSource) Scan(context.Context, ethsource.Header, ethsource.Header, int64, []string) (ethnative.Range, error) {
	return ethnative.Range{}, nil
}

const nativeBoundaryProject = "prj_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

var nativeBoundaryAddress = "0x" + strings.Repeat("e", 40)

func setupNativeBoundaryProject(t *testing.T, ctx context.Context, db *sql.DB, rt *ethRuntime) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')`,
		`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,'https://receiver.example.test/hook','fixture-eth-merchant-secret')`,
		`UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1`,
	} {
		if _, e := db.ExecContext(ctx, q, nativeBoundaryProject); e != nil {
			t.Fatal(e)
		}
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if e = rt.setProjectEthereum(ctx, tx, nativeBoundaryProject, nativeBoundaryAddress, true); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
}
func nativeBoundaryHead(now time.Time) ethsource.Heads {
	return ethsource.Heads{Latest: ethsource.Header{Height: 200, Hash: "0x" + strings.Repeat("1", 64), Time: now.Unix()},
		Finalized: ethsource.Header{Height: 150, Hash: "0x" + strings.Repeat("2", 64), Time: now.Add(-5 * time.Minute).Unix()}}
}
func TestEthereumNativeQualificationFaultPG(t *testing.T) {
	ctx, m, db := ethereumFixturePG(t)
	if e := database.Migrate(ctx, m, "eth_fixture_runtime", EthereumNativeRuntimeMigrations(true, true, true, true, true, true)); e != nil {
		t.Fatal(e)
	}
	source := &nativeBoundariesSource{head: nativeBoundaryHead(time.Now()), plain: true}
	rt := &ethRuntime{db: db, cfg: EthereumRuntimeConfig{Schema: true, USDC: true, Native: true, NativeIssuance: true}, nativeSource: source, epoch: "native-fault-fixture"}
	setupNativeBoundaryProject(t, ctx, db, rt)
	scanReady := func(phase string, want bool) {
		t.Helper()
		if _, err := rt.scanNativeOnce(ctx); err != nil {
			t.Fatal(phase, err)
		}
		if ok, err := rt.ready(ctx, db, ethrail.Native, nativeBoundaryAddress, time.Now()); err != nil || ok != want {
			t.Fatalf("%s: ready=%v, want %v, err=%v", phase, ok, want, err)
		}
	}
	refreshDue := func() {
		t.Helper()
		// Refresh is due after 30s, while the prior stamp remains fresh for 60s.
		if _, err := db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET native_code_checked_at=clock_timestamp()-interval '32 seconds' WHERE method=$1`, ethrail.Native); err != nil {
			t.Fatal(err)
		}
	}
	scanReady("initial proof", true)
	refreshDue()
	// No other address or open invoice can wake the scanner after this failure.
	source.proofErr = ethsource.ErrUnavailable
	scanReady("failed refresh", false)
	source.proofErr = nil
	source.plain = false
	scanReady("address with code", false)
	source.plain = true
	// Any unnecessary call to Heads would now fail validation.
	head := source.head
	source.head = ethsource.Heads{}
	rt.cfg.NativeIssuance = false
	scanReady("issuance disabled", false)
	rt.cfg.NativeIssuance = true
	if _, err := db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET held=true WHERE method=$1`, ethrail.Native); err != nil {
		t.Fatal(err)
	}
	scanReady("held watch", false)
	if _, err := db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET held=false WHERE method=$1`, ethrail.Native); err != nil {
		t.Fatal(err)
	}
	source.head = head
	scanReady("sole recipient requalified", true)

	refreshDue()
	_, e := m.ExecContext(ctx, `CREATE FUNCTION huetix_m0.test_fail_native_code() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture code-write failure'; END $$;
 CREATE TRIGGER test_fail_native_code BEFORE UPDATE OF native_code_attempted_at ON huetix_m0.eth_scan_watch FOR EACH ROW EXECUTE FUNCTION huetix_m0.test_fail_native_code();`)
	if e != nil {
		t.Fatal(e)
	}
	source.plain = false
	if _, e = rt.scanNativeOnce(ctx); e == nil || !strings.Contains(e.Error(), "fixture code-write failure") {
		t.Fatal("expected saved evidence failure", e)
	}
	if ok, e := rt.ready(ctx, db, ethrail.Native, nativeBoundaryAddress, time.Now()); e != nil || ok {
		t.Fatal("old ready leaked after failed invalidation", ok, e)
	}
	var count int
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.eth_scan_watch WHERE method=$1 AND native_code_checked_at>clock_timestamp()-interval '60 seconds'`, ethrail.Native).Scan(&count); e != nil || count != 1 {
		t.Fatal("fixture must leave old DB stamp fresh", count, e)
	}
}

func TestEthereumNativePopulatedUpgradePG(t *testing.T) {
	testEthereumNativePopulatedUpgradePG(t, true)
}

func TestEthereumBothOFFPopulatedUpgradePG(t *testing.T) {
	testEthereumNativePopulatedUpgradePG(t, false)
}

func testEthereumNativePopulatedUpgradePG(t *testing.T, oldUSDC bool) {
	t.Helper()
	ctx, m, db := ethereumFixturePG(t)
	const role = "eth_fixture_runtime"
	old, desired := EthereumNativeRuntimeMigrations(true, true, true, true, oldUSDC, false), EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	if e := database.Migrate(ctx, m, role, old); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC().Truncate(time.Second)
	source := &ethBoundsSource{head: nativeBoundaryHead(now)}
	quote := func(id string) func(context.Context) (orderstore.TONQuote, error) {
		return func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: id, ObservedAt: now}, nil
		}
	}
	rt := &ethRuntime{db: db, cfg: EthereumRuntimeConfig{Schema: true, USDC: oldUSDC, USDTIssuance: true, USDCIssuance: oldUSDC}, source: source, quote: quote(ethrail.USDTQuote), quoteUSDC: quote(ethrail.USDCQuote), epoch: "upgrade-old-token"}
	setupNativeBoundaryProject(t, ctx, db, rt)
	if _, e := rt.scanOnce(ctx); e != nil {
		t.Fatal(e)
	}
	stock := rt.store("https://checkout.example.test")
	auth := func(context.Context, *sql.Tx, string) error { return nil }
	a, ok, e := stock.CreateAuthorized(ctx, nativeBoundaryProject, ethrail.USDT, orderstore.Intent{ExternalOrderID: "legacy-paid-token", PriceUSD: "0.10"}, auth)
	if e != nil || !ok {
		t.Fatal("old USDT", e)
	}
	waitingMethod := ethrail.USDT
	if oldUSDC {
		waitingMethod = ethrail.USDC
	}
	b, ok, e := stock.CreateAuthorized(ctx, nativeBoundaryProject, waitingMethod, orderstore.Intent{ExternalOrderID: "legacy-waiting-token", PriceUSD: "0.10"}, auth)
	if e != nil || !ok || (a.Raw == b.Raw) != oldUSDC {
		t.Fatal("old waiting token", e)
	}
	txID := "0x" + strings.Repeat("9", 64)
	_, e = db.ExecContext(ctx, `INSERT INTO huetix_m0.eth_inbox(network,tx_id,event_kind,event_index,method,contract,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,log_index)
 VALUES($1,$2,'erc20_log',2,$3,$4,$5,$6,$7::text::numeric,201,$8,$9,1,5)`, ethrail.Network, txID, ethrail.USDT, ethrail.USDTContract, "0x"+strings.Repeat("f", 40), nativeBoundaryAddress, a.Raw, a.CreatedAt.Unix(), "0x"+strings.Repeat("8", 64))
	if e != nil {
		t.Fatal(e)
	}
	if worked, e := settlement.SettleEthereumNext(ctx, db); e != nil || !worked {
		t.Fatal("old settlement", worked, e)
	}
	snapshots := func(schema16 bool) []string {
		t.Helper()
		queries := []string{
			"select jsonb_agg(to_jsonb(o) ORDER BY trade_id)::text from huetix_m0.orders o",
			"select jsonb_agg(to_jsonb(i) ORDER BY tx_id)::text from huetix_m0.eth_inbox i",
			"select jsonb_agg(to_jsonb(r) ORDER BY trade_id)::text from huetix_m0.eth_amount_reservations r",
			"select jsonb_agg(to_jsonb(o) ORDER BY trade_id)::text from huetix_m0.callback_outbox o",
			"select jsonb_agg(to_jsonb(e)%effect% ORDER BY trade_id)::text from huetix_m0.payment_effects e",
			"select jsonb_agg(to_jsonb(w)%watch% ORDER BY method,recipient_hex)::text from huetix_m0.eth_scan_watch w",
		}
		e, w := "", ""
		if schema16 {
			e = " - ARRAY['eth_native_tx_id','eth_native_recipient','eth_native_raw','eth_native_method','eth_native_verified']"
			w = " - ARRAY['native_code_attempted_at','native_code_checked_at','native_code_epoch','native_cursor_time']"
		}
		var out []string
		for _, q := range queries {
			var row string
			query := strings.NewReplacer("%effect%", e, "%watch%", w).Replace(q)
			if e := db.QueryRowContext(ctx, query).Scan(&row); e != nil {
				t.Fatal(query, e)
			}
			out = append(out, row)
		}
		return out
	}
	before := snapshots(false)
	if !oldUSDC {
		// Fault injection solely inside the disposable fixture: prove a step-16
		// failure rolls back already-applied step-15 DDL, grants and history.
		broken := append([]database.Step(nil), desired...)
		broken[15].DDL += "; SELECT 1 / 0;"
		if err := database.Migrate(ctx, m, role, broken); err == nil {
			t.Fatal("expected isolated step-16 fault")
		}
		if err := database.CheckRuntime(ctx, db, old); err != nil || !reflect.DeepEqual(snapshots(false), before) {
			t.Fatal("atomic rollback did not preserve populated schema14", err)
		}
		t.Log("schema16 fault rolled back step15 and step16 in one transaction without altering original history or rows")
	}
	if e = database.Migrate(ctx, m, role, desired); e != nil {
		t.Fatalf("%d→16 populated: %v", len(old), e)
	}
	if e = database.Migrate(ctx, m, role, desired); e != nil {
		t.Fatal("16 replay", e)
	}
	if !reflect.DeepEqual(snapshots(true), before) {
		t.Fatal("migration modified pre-existing invoice, inbox, reservations, signed callback, effect or cursor")
	}
	if e = database.CheckRuntime(ctx, db, old); e == nil {
		t.Fatalf("old schema%d binary accepted schema16", len(old))
	}
	if e = database.CheckRuntime(ctx, db, desired); e != nil {
		t.Fatal(e)
	}
	rt.cfg.Native = true
	rt.cfg.USDC = true
	rt.cfg.NativeIssuance = false
	rt.cfg.USDCIssuance = false
	newer := rt.store("https://checkout.example.test")
	paid, e := newer.Get(ctx, nativeBoundaryProject, a.ExternalOrderID)
	if e != nil || paid.TxID != txID || paid.Status != "paid" {
		t.Fatal("old paid USDT path", paid.Status, e)
	}
	wait, e := newer.Get(ctx, nativeBoundaryProject, b.ExternalOrderID)
	if e != nil || wait.Status != "waiting" {
		t.Fatal("old waiting token path", wait.Status, e)
	}
	if !oldUSDC {
		for _, method := range []string{ethrail.USDC, ethrail.Native} {
			if _, _, err := newer.CreateAuthorized(ctx, nativeBoundaryProject, method, orderstore.Intent{ExternalOrderID: "must-stay-off", PriceUSD: "0.1"}, auth); !errors.Is(err, orderstore.ErrPaymentNotReady) {
				t.Fatalf("%s issued with canary OFF: %v", method, err)
			}
		}
		t.Log("14→16 single commit: original Paid and Waiting USDT, reservations, inbox, cursors, effect and signed callback unchanged; schema14 writer rejected and USDC/native issuance OFF")
	}
}
