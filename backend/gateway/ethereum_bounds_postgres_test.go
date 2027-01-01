package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

type ethBoundsSource struct {
	head   ethsource.Heads
	denied bool
}

func (s *ethBoundsSource) VerifyToken(context.Context, string) error {
	if s.denied {
		return ethsource.ErrEvidence
	}
	return nil
}
func (s *ethBoundsSource) Heads(context.Context) (ethsource.Heads, error) { return s.head, nil }
func (s *ethBoundsSource) Header(context.Context, int64) (ethsource.Header, error) {
	return s.head.Finalized, nil
}
func (s *ethBoundsSource) Scan(context.Context, ethsource.Header, int64, int64, []ethsource.Scope) ([]ethsource.Event, error) {
	return nil, errors.New("unexpected history request")
}
func TestEthereumIssuanceFinancialBoundariesPG(t *testing.T) {
	ctx, m, db := ethereumFixturePG(t)
	db.SetMaxOpenConns(12)
	if e := database.Migrate(ctx, m, "eth_fixture_runtime", EthereumRuntimeMigrations(true, true, true, true)); e != nil {
		t.Fatal(e)
	}
	const pa = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const pb = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	raw := "0x" + strings.Repeat("a", 40)
	const method = ethrail.USDT
	ex := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	for _, p := range []string{pa, pb} {
		ex("insert into huetix_m0.projects(id,owner_username,name)values($1,'owner','fixture')", p)
		ex("insert into huetix_m0.callback_versions(project_id,version,destination,signing_key)values($1,1,'https://merchant.example.test/hook','fixture-eth-merchant-secret')", p)
		ex("update huetix_m0.projects set callback_version=1 where id=$1", p)
	}
	now := time.Now().UTC().Truncate(time.Second)
	src := &ethBoundsSource{head: ethsource.Heads{Latest: ethsource.Header{Height: 200, Time: now.Unix(), Hash: "0x" + strings.Repeat("1", 64)}, Finalized: ethsource.Header{Height: 150, Time: now.Add(-10 * time.Minute).Unix(), Hash: "0x" + strings.Repeat("2", 64)}}}
	mk := func(epoch string, src ethSource) *ethRuntime {
		return &ethRuntime{db: db, source: src, span: 128, cfg: EthereumRuntimeConfig{Schema: true, USDTIssuance: true}, epoch: epoch, quote: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "1", ObservedAt: now, SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1"}, nil
		}}
	}
	rt := mk("fixture-one", src)
	setup := func(project, addr string) error {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		var id string
		if e = tx.QueryRowContext(ctx, "select id from huetix_m0.projects where id=$1 for update", project).Scan(&id); e != nil {
			return e
		}
		if e = rt.setProjectEthereum(ctx, tx, project, addr, true); e != nil {
			return e
		}
		return tx.Commit()
	}
	ex("insert into huetix_m0.recipients(address,project_id) values($1,$2)", raw, pa)
	if e := setup(pb, raw); !errors.Is(e, errEthereumRecipientTaken) {
		t.Fatal("BSC A -> ETH B conflict", e)
	}
	if e := setup(pa, raw); e != nil {
		t.Fatal(e)
	}
	ethOnly := "0x" + strings.Repeat("b", 40)
	if e := setup(pb, ethOnly); e != nil {
		t.Fatal(e)
	}
	if _, e := db.ExecContext(ctx, "insert into huetix_m0.recipients(address,project_id) values($1,$2)", ethOnly, pa); e == nil {
		t.Fatal("ETH B overwritten by BSC A")
	}
	if _, e := rt.scanOnce(ctx); e != nil {
		t.Fatal("qualification", e)
	}
	auth := func(context.Context, *sql.Tx, string) error { return nil }
	issue := func(rt *ethRuntime, id string) (orderstore.EthereumInvoice, bool, error) {
		return rt.store("https://checkout.example.test").CreateAuthorized(ctx, pa, method, orderstore.Intent{ExternalOrderID: id, PriceUSD: "0.10"}, auth)
	}
	first, created, e := issue(rt, "first")
	if e != nil || !created || first.Raw != "100000" || first.Method != method {
		t.Fatal("first", first.Raw, created, e)
	}
	var fence int64
	var until time.Time
	e = db.QueryRowContext(ctx, `select o.eth_start_height,r.reserved_until from huetix_m0.orders o join huetix_m0.eth_amount_reservations r using(trade_id) where trade_id=$1`, first.TradeID).Scan(&fence, &until)
	if e != nil || fence != 200 || !until.Equal(first.ExpiresAt.Add(30*time.Minute)) {
		t.Fatalf("fence/cooldown %v %v %v", fence, until, e)
	}
	cold := mk("fixture-restart", &ethBoundsSource{head: src.head, denied: true})
	if _, e = cold.scanOnce(ctx); !errors.Is(e, ethsource.ErrEvidence) {
		t.Fatal("wrong-source qualification succeeded", e)
	}
	if _, _, e = issue(cold, "no-new"); !errors.Is(e, orderstore.ErrPaymentNotReady) {
		t.Fatal("cold-source issuance", e)
	}
	replay, fresh, e := issue(cold, "first")
	if e != nil || fresh || replay.TradeID != first.TradeID {
		t.Fatal("frozen prior replay", e)
	}
	ex("update huetix_m0.orders set status='cancelled' where trade_id=$1", first.TradeID)
	const n = 100
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for k := 0; k < n; k++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, b, e := issue(rt, fmt.Sprintf("capacity-%d", i))
			if e == nil && (!b || v.Raw == first.Raw) {
				e = errors.New("slot collision/reuse")
			}
			errs <- e
		}(k)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal("concurrent reserve", e)
		}
	}
	if _, _, e := issue(rt, "full"); !errors.Is(e, orderstore.ErrAmountCapacity) {
		t.Fatal("expected 101-slot exhaustion:", e)
	}
	var count int
	e = db.QueryRowContext(ctx, `select count(distinct payable_raw) from huetix_m0.eth_amount_reservations where project_id=$1`, pa).Scan(&count)
	if e != nil || count != 101 {
		t.Fatal(count, e)
	}

	// Reconstruct two expired immutable stock order snapshots with the same external id,
	// at the two actual registered recipients. Real PG; time/chain events below are fixtures.
	old := now.Add(-time.Hour)
	for i, target := range []struct{ p, r string }{{pa, raw}, {pb, ethOnly}} {
		_, display, e := ethrail.Recipient(target.r)
		if e != nil {
			t.Fatal(e)
		}
		ex(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,eth_recipient_hex,eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile)
  SELECT $1,$2,'historical-fixture',method,payable_raw,price_usd,amount_policy,quote_source_version,$3,$4,2,$3,$3::timestamptz+interval '20 minutes','expired',$5,$6,200,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile FROM huetix_m0.orders where trade_id=$7`, fmt.Sprintf("HISTORICALETH0000%d", i), target.p, old, "https://checkout.example.test/pay/checkout/"+fmt.Sprintf("HISTORICALETH0000%d", i), target.r, display, first.TradeID)
	}
	txID := "0x" + strings.Repeat("7", 64)
	incHash := "0x" + strings.Repeat("4", 64)
	endHash := "0x" + strings.Repeat("9", 64)
	h := ethsource.Heads{Latest: ethsource.Header{Height: 260, Hash: src.head.Latest.Hash, Time: now.Unix()}, Finalized: ethsource.Header{Height: 250, Hash: endHash, Time: now.Add(-time.Minute).Unix()}}
	c := ethCohort{height: 150, hash: src.head.Finalized.Hash, recipients: []string{raw, ethOnly}}
	event := func(id, to string, ord int, blk, ts int64) ethsource.Event {
		return ethsource.Event{TxHash: id, BlockHash: incHash, Contract: ethrail.USDTContract, From: "0x" + strings.Repeat("8", 40), To: to, Raw: first.Raw, Height: blk, Time: ts, TxIndex: 0, LogIndex: int64(ord), Ordinal: ord}
	}
	// Timely A ordinal 1 plus another timely A ordinal 2 in the very same tx.
	// B is mined at original expiry and does not match; a transfer at the saved fence does not qualify.
	a := event(txID, raw, 1, 201, old.Unix()+10)
	dup := event(txID, raw, 2, 201, old.Unix()+10)
	b := event("0x"+strings.Repeat("b", 64), ethOnly, 0, 230, old.Add(20*time.Minute).Unix())
	b.BlockHash = "0x" + strings.Repeat("3", 64)
	pre := event("0x"+strings.Repeat("c", 64), raw, 0, 200, old.Unix())
	pre.BlockHash = "0x" + strings.Repeat("6", 64)
	if e := rt.commitRange(ctx, c, h, h.Finalized, []ethsource.Event{a, dup, b, pre}); e != nil {
		t.Fatal("book canonical range", e)
	}
	for i := 0; i < 4; i++ {
		worked, e := settlement.SettleEthereumNext(ctx, db)
		if e != nil || !worked {
			t.Fatal("settle", i, worked, e)
		}
	}
	if worked, e := settlement.SettleEthereumNext(ctx, db); e != nil || worked {
		t.Fatal("replay", worked, e)
	}
	var paidA, paidB, totalEffects, outbox, booked, extra, unmatched int
	e = db.QueryRowContext(ctx, `select (select count(*) from huetix_m0.orders where eth_typed and status='paid' and project_id=$1),(select count(*) from huetix_m0.orders where eth_typed and status='paid' and project_id=$2),(select count(*) from huetix_m0.payment_effects where eth_typed),(select count(*) from huetix_m0.callback_outbox),(select count(*) from huetix_m0.eth_dispositions where disposition='booked'),(select count(*) from huetix_m0.eth_dispositions where disposition='already_paid'),(select count(*) from huetix_m0.eth_dispositions where disposition='unmatched')`, pa, pb).Scan(&paidA, &paidB, &totalEffects, &outbox, &booked, &extra, &unmatched)
	if e != nil || paidA != 1 || paidB != 0 || totalEffects != 1 || outbox != 1 || booked != 1 || extra != 1 || unmatched != 2 {
		t.Fatal("late finality/tenant proof", paidA, paidB, totalEffects, outbox, booked, extra, unmatched, e)
	}
	// A contradictory finalized replay in a later range may neither overwrite identity nor advance.
	c.height = 250
	c.hash = endHash
	a.Height = 251
	a.BlockHash = "0x" + strings.Repeat("5", 64)
	a.Time = now.Unix()
	h.Finalized = ethsource.Header{Height: 251, Hash: a.BlockHash, Time: a.Time}
	if e = rt.commitRange(ctx, c, h, h.Finalized, []ethsource.Event{a}); !errors.Is(e, errEthContradiction) {
		t.Fatal("contradictory identity", e)
	}
	var minCursor, maxCursor int64
	if e = db.QueryRowContext(ctx, `select min(cursor_height),max(cursor_height) from huetix_m0.eth_scan_watch`).Scan(&minCursor, &maxCursor); e != nil || minCursor != 250 || maxCursor != 250 {
		t.Fatal("contradictory range advanced", minCursor, maxCursor, e)
	}
}
