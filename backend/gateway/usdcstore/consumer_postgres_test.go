package usdcstore_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
)

type testReceiver func(context.Context, delivery.Message) delivery.Result

func (f testReceiver) Send(ctx context.Context, m delivery.Message) delivery.Result { return f(ctx, m) }

func TestDisposablePostgresUSDCSettlement(t *testing.T) {
	md := fixtureDSN(t, "HUETIX_USDC_SETTLE_MIGRATION_DSN", mRole)
	rd := fixtureDSN(t, "HUETIX_USDC_SETTLE_RUNTIME_DSN", rRole)
	if md.Host != rd.Host {
		t.Fatal("fixture roles must share the same loopback database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	mig, err := database.Open(ctx, md.String())
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	var fixture bool
	err = mig.QueryRowContext(ctx, `SELECT current_database()='huetix_usdc_disposable' AND
	  current_user='usdc_fixture_migration' AND current_setting('server_version_num')::integer=180006
	  AND to_regnamespace('huetix_m0') IS NULL AND
	  shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:bsc-usdc'`).Scan(&fixture)
	if err != nil || !fixture {
		t.Fatal("expected untouched marked PG18.6", err)
	}
	steps := append(gateway.Migrations(), gateway.USDCMigration(), gateway.USDCIssuanceMigration())
	if err = database.Migrate(ctx, mig, rRole, steps); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(ctx, rd.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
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
	now := time.Now().UTC().Truncate(time.Second)
	head := func(n uint64, delta int) scanner.Header {
		h := hdr(n)
		h.Time = uint64(now.Add(time.Duration(delta) * time.Second).Unix())
		return h
	}
	key := func(e scanner.Event) settlement.Key {
		return settlement.Key{ChainID: e.ChainID, TxHash: e.TxHash, Ordinal: e.Ordinal}
	}
	makeEvent := func(addr, raw string, h scanner.Header) scanner.Event {
		e := transfer(addr, h.Height, 4, raw)
		e.BlockHash, e.BlockTime = h.Hash, h.Time
		return e
	}
	watch := usdcstore.Store{DB: db}
	promoteRange := func(h scanner.Header, events ...scanner.Event) {
		t.Helper()
		cohort, err := watch.Snapshot(ctx)
		if err != nil || len(cohort) == 0 {
			t.Fatal("no USDC cohort", err)
		}
		if err := watch.CommitObservations(ctx, cohort, h, events, true); err != nil {
			t.Fatal(err)
		}
	}
	pA, pB, pC := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32), "prj_"+strings.Repeat("c", 32)
	a, b, c := hx("a", 40), hx("b", 40), hx("c", 40)
	secret := map[string]string{pA: "synthetic-shop-a-key", pB: "synthetic-shop-b-key", pC: "synthetic-shop-c-key"}
	dest := map[string]string{pA: "https://shop-a.example.org/hook", pB: "https://shop-b.example.org/hook", pC: "https://shop-c.example.org/hook"}
	for j, p := range []string{pA, pB, pC} {
		addr := []string{a, b, c}[j]
		run("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", p)
		run("INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,100)", addr, p)
		run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile)
		  VALUES($1,1,$2,$3,$4)`, p, dest[p], secret[p], usdcstore.CallbackProfile)
		run("UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1", p, addr)
		run("INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,100,$2,true)", addr, head(100, 0).Hash)
		if err = watch.Register(ctx, p, addr, head(99, -1)); err != nil {
			t.Fatal(err)
		}
	}
	promoteRange(head(100, 0))
	auth := func(_ context.Context, _ *sql.Tx, project string) error {
		if secret[project] == "" {
			return errors.New("unknown fixture scope")
		}
		return nil
	}
	issuer := usdcstore.Issuer{DB: db, CheckoutOrigin: "https://checkout.example.org",
		OpenReadiness: fixtureIssueLease,
		Quote: func(context.Context) (usdcstore.Quote, error) {
			return usdcstore.Quote{RateUSDPerUSDC: "0.8", SourceVersion: "synthetic-quote", ObservedAt: time.Now()}, nil
		}}
	intent := orderstore.Intent{ExternalOrderID: "same-shop-ref", PriceUSD: "10.00"}
	A, _, err := issuer.CreateAuthorized(ctx, pA, intent, auth)
	if err != nil {
		t.Fatal(err)
	}
	B, _, err := issuer.CreateAuthorized(ctx, pB, intent, auth)
	if err != nil {
		t.Fatal(err)
	}
	C, _, err := issuer.CreateAuthorized(ctx, pC, intent, auth)
	if err != nil {
		t.Fatal(err)
	}
	oldIssuer := orderstore.Store{DB: db, CheckoutOrigin: "https://checkout.example.org",
		Ready: func(context.Context, string) (bool, error) { return true, nil },
		Quote: func(context.Context) (orderstore.Quote, error) {
			return orderstore.Quote{RateUSDPerUSDT: "0.8", SourceVersion: "synthetic-original", ObservedAt: time.Now()}, nil
		}}
	old, _, err := oldIssuer.CreateAuthorized(ctx, pA, orderstore.Intent{ExternalOrderID: "old-usdt", PriceUSD: "10"}, auth)
	if err != nil || old.PayableRaw != A.RawAmount {
		t.Fatal("old USDT fixture did not reserve the same amount independently", err)
	}
	consumer := usdcstore.Consumer{DB: db}
	n, _ := new(big.Int).SetString(A.RawAmount, 10)
	wrong := makeEvent(a, n.Add(n, big.NewInt(1)).String(), head(101, 5))
	promoteRange(head(101, 5), wrong)
	r, err := consumer.Process(ctx, key(wrong))
	if err != nil || r.Disposition != settlement.Unmatched {
		t.Fatal("wrong units matched an order", r, err)
	}
	count(0, "SELECT count(*) FROM huetix_m0.payment_effects")

	// Preserve original callback key/version if the project later opts to send
	// new orders somewhere else. Expired status does not discard timely receipt.
	run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile)
	  VALUES($1,2,'https://rotated.example.org/next','rotated-fixture-key',$2)`, pA, usdcstore.CallbackProfile)
	run("UPDATE huetix_m0.projects SET callback_version=2 WHERE id=$1", pA)
	run("UPDATE huetix_m0.orders SET status='expired' WHERE trade_id=$1", A.TradeID)
	eA := makeEvent(a, A.RawAmount, head(102, 7))
	promoteRange(head(102, 7), eA)
	var racers sync.WaitGroup
	var results [2]settlement.Result
	var errs [2]error
	for j := range results {
		racers.Add(1)
		go func(j int) { defer racers.Done(); results[j], errs[j] = consumer.Process(ctx, key(eA)) }(j)
	}
	racers.Wait()
	for j := range results {
		if errs[j] != nil || results[j].Disposition != settlement.Booked || results[j].TradeID != A.TradeID {
			t.Fatal("A booked/replayed without exact result", results[j], errs[j])
		}
	}
	count(1, "SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1", A.TradeID)
	count(0, "SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id IN($1,$2)", B.TradeID, old.TradeID)
	count(2, "SELECT count(*) FROM huetix_m0.orders WHERE trade_id IN($1,$2) AND status='waiting'", B.TradeID, old.TradeID)

	eB := makeEvent(b, B.RawAmount, head(103, 9))
	promoteRange(head(103, 9), eB)
	// Fail only at the shared outbox INSERT, after the candidate transaction
	// has marked Paid and inserted the effect. Both must roll back.
	_, err = mig.ExecContext(ctx, `CREATE FUNCTION huetix_m0.usdc_fixture_outbox_fail() RETURNS trigger
	  LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture outbox rejected'; END $$;
	  CREATE TRIGGER usdc_fixture_outbox_fail BEFORE INSERT ON huetix_m0.callback_outbox
	  FOR EACH ROW EXECUTE FUNCTION huetix_m0.usdc_fixture_outbox_fail();`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = consumer.Process(ctx, key(eB)); err == nil {
		t.Fatal("outbox rejection improperly reported successful settlement")
	}
	count(1, "SELECT count(*) FROM huetix_m0.orders WHERE trade_id=$1 AND status='waiting'", B.TradeID)
	count(0, "SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1", B.TradeID)
	count(0, "SELECT count(*) FROM huetix_m0.inbox WHERE (tx_hash,ordinal)=($1,$2)", eB.TxHash, eB.Ordinal)
	if _, err = mig.ExecContext(ctx, `DROP TRIGGER usdc_fixture_outbox_fail ON huetix_m0.callback_outbox;
	  DROP FUNCTION huetix_m0.usdc_fixture_outbox_fail();`); err != nil {
		t.Fatal(err)
	}
	r, err = consumer.Process(ctx, key(eB))
	if err != nil || r.Disposition != settlement.Booked || r.TradeID != B.TradeID {
		t.Fatal("B was not correctly scoped", r, err)
	}
	count(0, "SELECT count(*) FROM huetix_m0.inbox WHERE contract=$1 AND state='pending'", usdcstore.Contract)

	// Stage C, then let the independently existing legacy store claim the
	// key before this consumer. The older row must survive without mutation.
	eC := makeEvent(c, C.RawAmount, head(104, 11))
	promoteRange(head(104, 11), eC)
	legacy := scanner.PGStore{DB: db}
	oldClaim := eC
	oldClaim.Contract = scanner.USDT
	if err = legacy.CommitRange(ctx, []scanner.Cursor{{Recipient: c, Height: 100, Hash: head(100, 0).Hash}}, head(104, 11), []scanner.Event{oldClaim}); err != nil {
		t.Fatal("stock legacy claim failed", err)
	}
	r, err = consumer.Process(ctx, key(eC))
	if err != nil || r.Disposition != settlement.Incident {
		t.Fatal("cross-asset key was not held", r, err)
	}
	count(1, `SELECT count(*) FROM huetix_m0.inbox WHERE (tx_hash,ordinal)=($1,$2) AND contract=$3
	  AND state='pending' AND NOT incident`, eC.TxHash, eC.Ordinal, scanner.USDT)
	count(1, "SELECT count(*) FROM huetix_m0.orders WHERE trade_id=$1 AND status='waiting'", C.TradeID)
	count(2, "SELECT count(*) FROM huetix_m0.callback_outbox")

	orderA, _ := key(eA).ID()
	orderB, _ := key(eB).ID()
	credits := map[string][]byte{}
	attempts := map[string]int{}
	receiver := testReceiver(func(_ context.Context, m delivery.Message) delivery.Result {
		var fields map[string]any
		d := json.NewDecoder(bytes.NewReader(m.Body))
		d.UseNumber()
		err := d.Decode(&fields)
		id, _ := fields["event_id"].(string)
		which := map[string]string{pA: orderA, pB: orderB}
		trades := map[string]string{pA: A.TradeID, pB: B.TradeID}
		addresses := map[string]string{pA: a, pB: b}
		if err != nil || id == "" || which[m.ProjectID] != id || m.Destination != dest[m.ProjectID] || m.KeyVersion != "1" ||
			!merchanttest.VerifyFlatSignature(fields, secret[m.ProjectID], fields["signature"]) ||
			fields["network"] != "bsc" || fields["crypto"] != "USDC" || fields["trade_type"] != usdcstore.Method ||
			fields["trade_id"] != trades[m.ProjectID] || fields["token"] != addresses[m.ProjectID] || fields["chain_id"] != json.Number("56") || fields["decimals"] != json.Number("18") ||
			fields["token_contract"] != usdcstore.Contract || fields["actual_amount_raw"] != A.RawAmount {
			t.Error("invalid typed, scoped, frozen callback", err)
			return delivery.Rejected
		}
		attempts[id]++
		if first, ok := credits[id]; ok {
			if !bytes.Equal(first, m.Body) {
				t.Error("retry rewrote signed bytes")
				return delivery.Rejected
			}
			return delivery.ACK
		}
		credits[id] = append([]byte(nil), m.Body...)
		return delivery.TransportFailure // receiver already credited; transport ACK lost
	})
	q := delivery.PGQueue{DB: db}
	w := delivery.Worker{Queue: q, Sender: receiver}
	if did, err := w.Step(ctx); !did || err != nil {
		t.Fatal("first claim", did, err)
	}
	if did, err := w.Step(ctx); !did || err != nil {
		t.Fatal("second claim", did, err)
	}
	for p, id := range map[string]string{pA: orderA, pB: orderB} {
		if ok, err := q.Retry(ctx, p, id); !ok || err != nil {
			t.Fatal("cannot resume ACK-lost delivery", err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = database.Open(ctx, rd.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	w = delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: receiver}
	for range 2 {
		if did, err := w.Step(ctx); !did || err != nil {
			t.Fatal("reopened queue", did, err)
		}
	}
	if len(credits) != 2 || attempts[orderA] != 2 || attempts[orderB] != 2 {
		t.Fatal("expected two independent credits and exact retransmission")
	}
	count(2, "SELECT count(*) FROM huetix_m0.callback_delivery WHERE state='delivered' AND attempts=2")
	// Reverse conflict via the unchanged scanner: no second canonical event
	// or effect. Its cross-contract incident flags still need isolation
	// before a shared scanner/settler can be activated.
	legacy.DB = db
	reverse := eA
	reverse.Contract = scanner.USDT
	if err = legacy.CommitRange(ctx, []scanner.Cursor{{Recipient: a, Height: 100, Hash: head(100, 0).Hash}}, head(102, 7), []scanner.Event{reverse}); !errors.Is(err, scanner.ErrInvalid) || errors.Is(err, scanner.ErrFinality) {
		t.Fatal("old scanner did not reject a cross-asset key without finality incident", err)
	}
	count(1, "SELECT count(*) FROM huetix_m0.inbox WHERE (tx_hash,ordinal,contract)=($1,$2,$3) AND state='usdc_recorded' AND NOT incident",
		eA.TxHash, eA.Ordinal, usdcstore.Contract)
	count(1, "SELECT count(*) FROM huetix_m0.scan_cursors WHERE recipient=$1 AND height=100 AND NOT incident", a)
	count(1, "SELECT count(*) FROM huetix_m0.inbox WHERE (tx_hash,ordinal,contract)=($1,$2,$3)", eA.TxHash, eA.Ordinal, usdcstore.Contract)
	count(2, "SELECT count(*) FROM huetix_m0.payment_effects")
	count(1, "SELECT count(*) FROM huetix_m0.orders WHERE trade_id=$1 AND status='waiting'", old.TradeID)
	t.Log("USDC A and B each one effect and two identical signed attempts; legacy-first collision holds only USDC, reverse cannot duplicate canonical effect")
}
