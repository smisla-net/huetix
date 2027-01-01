package usdcstore_test

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

const fixtureDatabase = "huetix_usdc_disposable"
const mRole = "usdc_fixture_migration"
const rRole = "usdc_fixture_runtime"

func fixtureDSN(t *testing.T, env, role string) *url.URL {
	t.Helper()
	raw := os.Getenv(env)
	if raw == "" {
		t.Skip("dedicated disposable PostgreSQL 18.6 is not configured")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "postgresql" || u.User == nil || u.User.String() != role ||
		u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/"+fixtureDatabase ||
		u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("requires explicit fixture role on literal loopback database")
	}
	return u
}

func TestDisposablePostgresUSDCObservation(t *testing.T) {
	md := fixtureDSN(t, "HUETIX_USDC_QA_MIGRATION_DSN", mRole)
	rd := fixtureDSN(t, "HUETIX_USDC_QA_RUNTIME_DSN", rRole)
	if md.Host != rd.Host {
		t.Fatal("both roles must target the same disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	migrator, err := database.Open(ctx, md.String())
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close()
	var justFixture bool
	err = migrator.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND
	  current_setting('server_version_num')::integer=180006 AND to_regnamespace('huetix_m0') IS NULL AND
	  shobj_description((SELECT oid FROM pg_database WHERE datname=current_database()),'pg_database')='huetix-test:bsc-usdc'`,
		fixtureDatabase, mRole).Scan(&justFixture)
	if err != nil || !justFixture {
		t.Fatal("requires untouched marked PostgreSQL 18.6 fixture", err)
	}
	db, err := database.Open(ctx, rd.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := func(q string, a ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	assertCount := func(expected int, q string, a ...any) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(ctx, q, a...).Scan(&got); err != nil || got != expected {
			t.Fatalf("wanted %d rows, got %d, %v: %s", expected, got, err, q)
		}
	}
	legacy := gateway.Migrations()
	if len(legacy) != 7 {
		t.Fatal("new USDC step must not be installed by the current app")
	}
	if err := database.Migrate(ctx, migrator, rRole, legacy); err != nil {
		t.Fatal(err)
	}
	projA, projB := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32)
	addrA, addrB := hx("a", 40), hx("b", 40)
	for _, p := range []string{projA, projB} {
		run("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','named fixture')", p)
	}
	run("INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,99),($3,$4,99)", addrA, projA, addrB, projB)
	run(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
	  VALUES($1,105,$2,true),($3,105,$2,true)`, addrA, hdr(105).Hash, addrB)
	run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
	  VALUES($1,1,'https://fixture.example.org/callback','purely-test-signing-secret')`, projA)

	old := transfer(addrA, 100, 1, "2000000000000000000")
	key := settlement.Key{ChainID: old.ChainID, TxHash: old.TxHash, Ordinal: old.Ordinal}
	oldID, err := key.ID()
	if err != nil {
		t.Fatal(err)
	}
	// Existing worker/wire identity, preserving original signed bytes and
	// a previously attempted but not yet acknowledged legacy callback.
	frozen, err := delivery.Freeze(delivery.Snapshot{ProjectID: projA, TradeID: "t-fixture-old", OrderID: "ref",
		Destination: "https://fixture.example.org/callback", KeyRef: "project-callback", KeyVersion: "1", USD: "2", USDT: "2", Recipient: addrA},
		old.TxHash, delivery.SigningKey{ProjectID: projA, Ref: "project-callback", Version: "1", Secret: []byte("purely-test-signing-secret")})
	if err != nil {
		t.Fatal(err)
	}
	run(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,
	  price_usd,rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
	  payment_url,start_height,callback_version,created_at,expires_at,status)
	  VALUES('t-fixture-old',$1,'ref',56,$2,$3,2000000000000000000,2,1,2,0,2,'m0-usdt-cent-allocation-v1','fixture',
	  to_timestamp(1700000000),'https://checkout.example.org/pay/t-fixture-old',99,1,to_timestamp(1700000000),
	  to_timestamp(1700001200),'paid')`, projA, scanner.USDT, addrA)
	run(`INSERT INTO huetix_m0.amount_reservations(chain_id,token_contract,recipient,payable_raw,trade_id,expires_at)
	  VALUES(56,$1,$2,2000000000000000000,'t-fixture-old',to_timestamp(1700001200))`, scanner.USDT, addrA)
	run(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
	  block_hash,block_height,block_time,tx_index,global_index,state)
	  VALUES(56,$1,1,$2,to_jsonb(ARRAY[$3::text,$4::text,$5::text]),$6,$7,$8,2000000000000000000,$9,100,$10,0,42,'settled')`,
		old.TxHash, scanner.USDT, old.Topics[0], old.Topics[1], old.Topics[2], old.Data, old.From, addrA, old.BlockHash, old.BlockTime)
	run(`INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
	  VALUES($1,56,$2,1,$3,'t-fixture-old')`, oldID, old.TxHash, projA)
	run(`INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
	  VALUES($1,$2,'t-fixture-old',$3,$4,$5,$6)`, oldID, projA, frozen.Destination, frozen.KeyRef, frozen.KeyVersion, frozen.Body)
	run(`INSERT INTO huetix_m0.callback_delivery(event_id,state,attempts,last_error)
	  VALUES($1,'retry',1,'transport_error')`, oldID)

	tonRaw, tonFriendly := "0:"+strings.Repeat("b", 64), strings.Repeat("A", 48)
	run("INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)", tonRaw, projB, tonFriendly)
	run(`INSERT INTO huetix_m0.ton_watch(account_raw,last_lt,last_hash,last_fingerprint,mc_seqno,source_profile,checked_at,receive_ready,source_state)
	  VALUES($1,897,decode(repeat('11',32),'hex'),decode(repeat('22',32),'hex'),817,'fixture',to_timestamp(1700000000),true,'ready')`, tonRaw)
	run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile)
	  VALUES($1,1,'https://other.example.org/callback','purely-test-ton-signing-key','epusdt-ton-memo-v1')`, projB)
	memo := "83916274"
	run(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,payable_raw,price_usd,amount_policy,quote_source_version,quote_observed_at,
	  payment_url,callback_version,created_at,expires_at,status,method,ton_owner_raw,ton_friendly,ton_memo,
	  ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,ton_payment_uri,ton_start_lt,ton_start_hash)
	  VALUES('t-fixture-ton',$1,'ref',1000000000,2,'ton-invoice-exact-v1','fixture',to_timestamp(1700000000),
	  'https://checkout.example.org/pay/t-fixture-ton',1,to_timestamp(1700000000),to_timestamp(1700001200),'waiting',
	  'ton.gram',$2,$3,$4,2,1,'ton-memo-v1',$5,897,decode(repeat('11',32),'hex'))`,
		projB, tonRaw, tonFriendly, memo, "ton://transfer/"+tonFriendly+"?amount=1000000000&text="+memo)

	snapshot := func() string {
		t.Helper()
		var out string
		err := db.QueryRowContext(ctx, `SELECT jsonb_build_object(
		  'migrations',(SELECT jsonb_agg(to_jsonb(x) ORDER BY version) FROM huetix_m0.schema_migrations x WHERE version<=7),
		  'cursors',(SELECT jsonb_agg(to_jsonb(x) ORDER BY recipient) FROM huetix_m0.scan_cursors x),
		  'orders',(SELECT jsonb_agg(to_jsonb(x) ORDER BY trade_id) FROM huetix_m0.orders x),
		  'reserve',(SELECT jsonb_agg(to_jsonb(x) ORDER BY trade_id) FROM huetix_m0.amount_reservations x),
		  'inbox',(SELECT jsonb_agg(to_jsonb(x) ORDER BY tx_hash,ordinal) FROM huetix_m0.inbox x),
		  'effects',(SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.payment_effects x),
		  'outbox',(SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.callback_outbox x),
		  'delivery',(SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.callback_delivery x),
		  'ton_watch',(SELECT jsonb_agg(to_jsonb(x) ORDER BY account_raw) FROM huetix_m0.ton_watch x)
		)::text`).Scan(&out)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	steps := append(legacy, gateway.USDCMigration())
	for i := 0; i < 2; i++ {
		if err := database.Migrate(ctx, migrator, rRole, steps); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, legacy); err == nil {
		t.Fatal("pre-USDC seven-step binary erroneously accepts staged eight-step schema")
	}
	if before != snapshot() {
		t.Fatal("migration changed an installed digest or previous payment data")
	}

	p := usdcstore.Store{DB: db}
	if err := p.Register(ctx, projB, addrA, hdr(99)); !errors.Is(err, scanner.ErrCursor) {
		t.Fatal("mis-scoped recipient registered", err)
	}
	if err := p.Register(ctx, projA, addrA, hdr(99)); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(ctx, projB, addrB, hdr(99)); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(ctx, projA, addrA, hdr(105)); err != nil {
		t.Fatal(err)
	}
	assertCount(2, "SELECT count(*) FROM huetix_m0.usdc_scan_cursors WHERE height=99 AND start_height=100 AND NOT checked")
	cohort, err := p.Snapshot(ctx)
	if err != nil || len(cohort) != 2 || cohort[0].Hash != hdr(99).Hash || cohort[1].Hash != hdr(99).Hash {
		t.Fatal("saved independent USDC cohort absent", cohort, err)
	}

	a := old
	a.Ordinal, a.GlobalIndex = 4, 45 // same BSC tx, different absolute receipt ordinal
	for _, adjust := range []func(*scanner.Event){
		func(e *scanner.Event) { e.Contract = scanner.USDT },
		func(e *scanner.Event) { e.ChainID = 1 },
		func(e *scanner.Event) { e.RawAmount = "02" },
		func(e *scanner.Event) { e.RawAmount = "2000000" }, // 6-decimal lookalike cannot replace 18-decimal data
		func(e *scanner.Event) { e.Topics[2] = topic(addrB) },
		func(e *scanner.Event) { e.BlockTime++ },
	} {
		bad := a
		bad.Topics = append([]string(nil), a.Topics...)
		adjust(&bad)
		if err := p.CommitObservations(ctx, cohort, hdr(100), []scanner.Event{bad}, true); !errors.Is(err, scanner.ErrInvalid) {
			t.Fatal("accepted wrong asset/network/value/scope/time", err)
		}
	}
	assertCount(0, "SELECT count(*) FROM huetix_m0.usdc_inbox")
	if err := p.CommitObservations(ctx, cohort, hdr(100), []scanner.Event{a}, true); err != nil {
		t.Fatal(err)
	}
	aID, err := (settlement.Key{ChainID: a.ChainID, TxHash: a.TxHash, Ordinal: a.Ordinal}).ID()
	if err != nil || aID == oldID {
		t.Fatal("not receipt-order identity", err)
	}
	assertCount(1, `SELECT count(*) FROM huetix_m0.usdc_inbox WHERE project_id=$1 AND recipient=$2 AND
	  contract=$3 AND raw_amount=2000000000000000000 AND ordinal=4 AND global_index=45 AND event_id=$4`, projA, addrA, usdcstore.Contract, aID)
	assertCount(0, "SELECT count(*) FROM huetix_m0.usdc_inbox WHERE project_id=$1", projB)
	// Reconnect as the runtime, not as schema owner, and reuse saved cursors.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = database.Open(ctx, rd.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p = usdcstore.Store{DB: db}
	if err := p.CommitObservations(ctx, cohort, hdr(100), []scanner.Event{a}, true); !errors.Is(err, scanner.ErrStale) {
		t.Fatal("replay did not read the committed cursor", err)
	}
	cohort, err = p.Snapshot(ctx)
	if err != nil || len(cohort) != 2 || cohort[0].Height != 100 || cohort[1].Height != 100 {
		t.Fatal("lost durable frontier", cohort, err)
	}

	b := transfer(addrB, 101, 0, "2000000000000000000")
	conflict := b
	conflict.TxHash, conflict.Ordinal = old.TxHash, old.Ordinal
	bCursor := cohort[1:]
	if err := p.CommitObservations(ctx, bCursor, hdr(101), []scanner.Event{b, conflict}, false); !errors.Is(err, scanner.ErrAdmissionContradiction) {
		t.Fatal("candidate conflict should roll back without permanently holding B", err)
	}
	assertCount(0, "SELECT count(*) FROM huetix_m0.usdc_inbox WHERE project_id=$1", projB)
	assertCount(0, "SELECT count(*) FROM huetix_m0.usdc_scan_incidents")
	if err := p.CommitObservations(ctx, bCursor, hdr(101), []scanner.Event{b}, true); err != nil {
		t.Fatal("healthy distinct B transfer did not follow failed candidate", err)
	}
	assertCount(1, "SELECT count(*) FROM huetix_m0.usdc_inbox WHERE project_id=$1 AND NOT incident", projB)
	fresh := transfer(addrB, 102, 0, "3000000000000000000")
	conflict = fresh
	conflict.TxHash, conflict.Ordinal = old.TxHash, old.Ordinal
	bCursor = []scanner.Cursor{{Recipient: addrB, Height: 101, Hash: hdr(101).Hash}}
	if err := p.CommitObservations(ctx, bCursor, hdr(102), []scanner.Event{fresh, conflict}, true); !errors.Is(err, scanner.ErrFinality) {
		t.Fatal("established source conflict should be held", err)
	}
	assertCount(1, "SELECT count(*) FROM huetix_m0.usdc_inbox WHERE project_id=$1 AND NOT incident", projB)
	assertCount(1, "SELECT count(*) FROM huetix_m0.usdc_scan_incidents WHERE recipient=$1 AND tx_hash=$2 AND ordinal=$3", addrB, old.TxHash, old.Ordinal)
	assertCount(1, "SELECT count(*) FROM huetix_m0.usdc_scan_cursors WHERE incident AND recipient=$1 AND height=101", addrB)
	assertCount(1, "SELECT count(*) FROM huetix_m0.usdc_inbox WHERE NOT incident AND event_id=$1", aID)
	if before != snapshot() {
		t.Fatal("USDC replay/hold changed prior BSC/TON records, signature, or reserve")
	}
	t.Log("seven existing steps, preserved signed BSC outbox and TON quote/watch; USDC A durable once, staged B collision held only on trusted path")
}

func hx(digit string, n int) string { return "0x" + strings.Repeat(digit, n) }
func topic(addr string) string      { return "0x" + strings.Repeat("0", 24) + addr[2:] }

func hdr(height uint64) scanner.Header {
	return scanner.Header{Height: height, Hash: fmt.Sprintf("0x%064x", height), Time: 1700000000 + height}
}

func transfer(addr string, height, ordinal uint64, raw string) scanner.Event {
	from := hx("f", 40)
	n, ok := new(big.Int).SetString(raw, 10)
	if !ok {
		panic("fixture integer")
	}
	h := hdr(height)
	return scanner.Event{ChainID: 56, TxHash: fmt.Sprintf("0x%064x", height+1000), Ordinal: ordinal, GlobalIndex: 41 + ordinal,
		Contract: usdcstore.Contract, From: from, Recipient: addr, RawAmount: raw, BlockHash: h.Hash,
		BlockHeight: height, BlockTime: h.Time, Topics: []string{scanner.Transfer, topic(from), topic(addr)}, Data: fmt.Sprintf("0x%064x", n)}
}
