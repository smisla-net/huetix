package owner

import (
	"context"
	"testing"
	"time"
)

func TestWorkspaceOverviewDailyPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := isolatedDashboardPostgres(t, ctx)
	_, err := db.ExecContext(ctx, SchemaSQL+reportFixtureSQL+`
INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES
 ('prj_00000000000000000000000000000001','daily-owner','Shop A'),
 ('prj_00000000000000000000000000000002','daily-owner','Shop B'),
 ('prj_00000000000000000000000000000003','other-owner','Shop C');
INSERT INTO huetix_m0.orders(trade_id,project_id,method,status,payable_raw,created_at,token_contract,recipient) VALUES
 ('a','prj_00000000000000000000000000000001','usdt.bep20','paid',9007199254740993000000000000000001,'2026-12-01','contract','wallet-a'),
 ('b','prj_00000000000000000000000000000002','usdt.bep20','paid',99,'2026-12-02','contract','wallet-b'),
 ('c','prj_00000000000000000000000000000003','usdt.bep20','paid',1000,'2026-12-03','contract','wallet-c'),
 ('outside','prj_00000000000000000000000000000002','usdt.bep20','paid',777,'2026-12-02','contract','wallet-b'),
 ('no-effect','prj_00000000000000000000000000000001','usdt.bep20','paid',5,'2026-12-03','contract','wallet-a');
INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,chain_id,tx_hash,ordinal)
 SELECT trade_id,project_id,trade_id,56,trade_id,0 FROM huetix_m0.orders WHERE trade_id<>'no-effect';
INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,recipient,raw_amount,block_time,state,incident)
 SELECT 56,trade_id,0,token_contract,recipient,payable_raw,
   extract(epoch FROM (CASE WHEN trade_id='outside' THEN '2026-12-05' ELSE '2026-12-04' END)::timestamptz)::bigint,'settled',false
 FROM huetix_m0.orders WHERE trade_id<>'no-effect';
INSERT INTO huetix_m0.settlement_results
 SELECT chain_id,tx_hash,ordinal,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects;
CREATE SCHEMA huetix_utxo;
CREATE TABLE huetix_utxo.invoices(trade_id text,project_id text,network text,script bytea,method text,atoms bigint,created_at timestamptz);
CREATE TABLE huetix_utxo.callback_outbox(trade_id text,project_id text,network text,txid text,vout bigint);
CREATE TABLE huetix_utxo.observations(trade_id text,network text,txid text,vout bigint,script bytea,atoms bigint,block_time timestamptz);
INSERT INTO huetix_utxo.invoices VALUES('btc','prj_00000000000000000000000000000001','bitcoin:main','x','bitcoin.btc',12345,'2026-12-01 11:00:00+00');
INSERT INTO huetix_utxo.callback_outbox VALUES('btc','prj_00000000000000000000000000000001','bitcoin:main','block',1);
INSERT INTO huetix_utxo.observations VALUES('btc','bitcoin:main','block',1,'x',12345,'2026-12-04 03:00:00+03');
`)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db, config: Config{Username: "daily-owner"}}
	from, _ := time.Parse(time.DateOnly, "2026-12-03")
	to, _ := time.Parse(time.DateOnly, "2026-12-05")
	projects, days, _, hasUTXO, err := s.readWorkspaceOverview(ctx, from, to, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 || !hasUTXO || len(days) != 2 {
		t.Fatalf("incorrect overview scope: %+v %+v %v", projects, days, hasUTXO)
	}
	if days[0] != (overviewReceiptDay{"2026-12-04", "bitcoin.btc", 1, "12345"}) ||
		days[1] != (overviewReceiptDay{"2026-12-04", "usdt.bep20", 2, "9007199254740993000000000000000100"}) {
		t.Fatalf("incorrect verified daily receipts: %+v", days)
	}
	const shopA = "prj_00000000000000000000000000000001"
	scoped, daily, _, _, err := s.readWorkspaceOverview(ctx, from, to, shopA)
	if err != nil || len(scoped) != 1 || scoped[0].ID != shopA || len(daily) != 2 || daily[1] != (overviewReceiptDay{"2026-12-04", "usdt.bep20", 1, "9007199254740993000000000000000001"}) {
		t.Fatalf("scoped payments by inclusion: %+v %+v %v", scoped, daily, err)
	}
	if _, _, _, _, err := s.readWorkspaceOverview(ctx, from, to, "prj_00000000000000000000000000000003"); err != errReportEvidence {
		t.Fatalf("foreign report: %v", err)
	}
	_, err = db.ExecContext(ctx, `UPDATE huetix_m0.inbox SET raw_amount=1 WHERE tx_hash='b'`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err = s.readWorkspaceOverview(ctx, from, to, ""); err != errReportEvidence {
		t.Fatalf("corrupt linked evidence did not close the report: %v", err)
	}
	if _, _, _, _, err := s.readWorkspaceOverview(ctx, from, to, shopA); err != nil {
		t.Fatalf("unrelated project prevented report: %v", err)
	}
}

func TestWorkspaceOverviewActivityPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := isolatedDashboardPostgres(t, ctx)
	_, err := db.ExecContext(ctx, SchemaSQL+reportFixtureSQL+`
ALTER TABLE huetix_m0.orders ALTER COLUMN payable_raw SET DEFAULT 1, ADD expires_at timestamptz, ADD price_usd numeric, ADD fixed_fiat_terms_v1 jsonb,
 ADD payable_usdt numeric, ADD usdc_payable_amount numeric, ADD bnb_payable_amount numeric, ADD ton_payable_amount numeric,
 ADD tron_amount numeric, ADD eth_amount numeric;
INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES
 ('prj_00000000000000000000000000000001','activity-owner','Shop A'),
 ('prj_00000000000000000000000000000002','other-owner','Shop B');
INSERT INTO huetix_m0.orders(trade_id,project_id,method,status,created_at,expires_at,price_usd,payable_usdt) VALUES
 ('pending','prj_00000000000000000000000000000001','usdt.bep20','waiting',now()-interval '10 minutes',now()+interval '10 minutes',1,1),
 ('due','prj_00000000000000000000000000000001','usdt.bep20','waiting',now()-interval '30 minutes',now()-interval '10 minutes',2,2),
 ('elsewhere','prj_00000000000000000000000000000002','usdt.bep20','waiting',now()-interval '10 minutes',now()+interval '10 minutes',3,3);
CREATE SCHEMA huetix_utxo;
CREATE TABLE huetix_utxo.invoices(trade_id text,project_id text,network text,method text,atoms bigint,created_at timestamptz,price_usd numeric,
 after_height bigint,last_eligible_height bigint,script bytea);
CREATE TABLE huetix_utxo.callback_outbox(trade_id text,project_id text,network text,txid text,vout bigint);
CREATE TABLE huetix_utxo.observations(trade_id text,height bigint,network text,txid text,vout bigint,script bytea,atoms bigint,block_time timestamptz);
CREATE TABLE huetix_utxo.cursor(network text,height bigint);
INSERT INTO huetix_utxo.cursor VALUES('bitcoin:main',112),('litecoin:main',110);
INSERT INTO huetix_utxo.invoices VALUES
 ('inside','prj_00000000000000000000000000000001','bitcoin:main','bitcoin.btc',12345,now(),1,100,106),
 ('outside','prj_00000000000000000000000000000001','bitcoin:main','bitcoin.btc',12345,now(),1,100,106),
 ('block-wait','prj_00000000000000000000000000000001','litecoin:main','litecoin.ltc',12345,now()-interval '2 hours',1,100,124);
INSERT INTO huetix_utxo.observations VALUES('inside',106),('outside',107);
`)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db, config: Config{Username: "activity-owner"}}
	read := func() workspaceActivity {
		t.Helper()
		result, err := s.readWorkspaceActivity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	execute := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	data := read()
	if data.Waiting != "3" || data.LastPaid != nil {
		t.Fatalf("unexpected empty payment snapshot: %+v", data)
	}
	states := map[string]string{}
	for _, row := range data.Recent {
		if row.Name != "Shop A" {
			t.Fatal("foreign order in activity")
		}
		states[row.Trade] = row.State
	}
	if len(states) != 5 || states["inside"] != "waiting" || states["outside"] != "expired" ||
		states["pending"] != "waiting" || states["due"] != "expired" || states["block-wait"] != "waiting" {
		t.Fatalf("wrong invoice states: %+v", states)
	}
	// The latest transfer was included before expiry on an older invoice.
	// Neither a bare status nor another tenant's later inclusion can replace it.
	execute(`
INSERT INTO huetix_m0.orders(trade_id,project_id,method,status,created_at,expires_at,price_usd,payable_usdt,payable_raw,token_contract,recipient)
 SELECT trade,project,'usdt.bep20','paid','2026-01-01 23:55:00+00','2026-01-02 00:10:00+00',1,1.000000000000000009,1000000000000000009,'contract','wallet'
 FROM (VALUES ('booked','prj_00000000000000000000000000000001'),
 ('without-effect','prj_00000000000000000000000000000001'),('after-window','prj_00000000000000000000000000000001'),
 ('other-paid','prj_00000000000000000000000000000002')) AS t(trade,project);
INSERT INTO huetix_m0.orders(trade_id,project_id,method,status,created_at,expires_at,price_usd,payable_usdt)
 SELECT 'newer-'||n,'prj_00000000000000000000000000000001','usdt.bep20','expired',
  '2026-01-03'::timestamptz+n*interval '1 minute','2026-01-04',1,1 FROM generate_series(1,9) n;
INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,chain_id,tx_hash,ordinal)
 SELECT trade_id,project_id,trade_id,56,trade_id,0 FROM huetix_m0.orders WHERE status='paid' AND trade_id<>'without-effect';
INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,recipient,raw_amount,block_time,state)
 SELECT 56,trade_id,0,token_contract,recipient,payable_raw,
  extract(epoch FROM '2026-01-02 00:00:00+00'::timestamptz)::bigint+
  CASE trade_id WHEN 'booked' THEN 60 WHEN 'after-window' THEN 600 ELSE 180 END,'settled'
 FROM huetix_m0.orders WHERE status='paid';
INSERT INTO huetix_m0.settlement_results
 SELECT chain_id,tx_hash,ordinal,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects;
`)
	data = read()
	if len(data.Recent) != 8 || data.LastPaid == nil || data.LastPaid.Trade != "booked" || data.LastPaid.At != "2026-01-02T00:01:00Z" || data.LastPaid.Amount != "1.000000000000000009" {
		t.Fatalf("latest verified payment: %+v", data.LastPaid)
	}
	for _, row := range data.Recent {
		if row.Trade == "booked" {
			t.Fatal("older payment displaced a recent invoice")
		}
	}
	execute(`
INSERT INTO huetix_utxo.invoices VALUES('coin','prj_00000000000000000000000000000001','bitcoin:main','bitcoin.btc',12345,'2026-01-01',1,100,106,'x');
INSERT INTO huetix_utxo.callback_outbox VALUES('coin','prj_00000000000000000000000000000001','bitcoin:main','block',1);
INSERT INTO huetix_utxo.observations VALUES('coin',106,'bitcoin:main','block',1,'x',12345,'2026-01-02 03:02:00+03');
`)
	data = read()
	if data.LastPaid == nil || data.LastPaid.Trade != "coin" || data.LastPaid.At != "2026-01-02T00:02:00Z" || data.LastPaid.Amount != "0.00012345" {
		t.Fatalf("latest UTXO payment: %+v", data.LastPaid)
	}
	execute("UPDATE huetix_utxo.observations SET atoms=1 WHERE trade_id='coin'")
	if last := read().LastPaid; last == nil || last.Trade != "booked" {
		t.Fatal("unmatched transfer displaced a verified payment")
	}
	execute(`
UPDATE huetix_m0.orders SET price_usd=NULL,fixed_fiat_terms_v1='{"original_money":{"currency":"JPY","decimal":"1500"}}',payable_usdt=10,payable_raw=10000000000000000000 WHERE trade_id='booked';
UPDATE huetix_m0.inbox SET raw_amount=10000000000000000000 WHERE tx_hash='booked';`)
	if last := read().LastPaid; last == nil || !last.OriginalCurrency || last.Money != "" || last.Amount != "10" || last.At != "2026-01-02T00:01:00Z" {
		t.Fatalf("verified original-currency receipt not retained: %+v", last)
	}
	s.config.Username = "empty-owner"
	if empty := read(); empty.Waiting != "0" || len(empty.Recent) != 0 || empty.LastPaid != nil {
		t.Fatalf("unexpected owner activity: %+v", empty)
	}
}
