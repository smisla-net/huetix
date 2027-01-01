package owner

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestMerchantReportExactPeriodAndAmounts(t *testing.T) {
	for _, q := range []string{
		"", "from=2026-12-01T00:00:00Z", "from=2026-12-01T00:00:00Z&to=2026-12-01T00:00:00Z",
		"from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z&to=2026-12-03T00:00:00Z",
		"from=2026-12-01T00:00:00Z&to=2027-01-02T00:00:00Z", "from=2026-12-01T00:00:00.00000001Z&to=2026-12-02T00:00:00Z",
		"from=2026-12-01T00:00:00%2B00:00&to=2026-12-02T00:00:00Z",
	} {
		if _, _, ok := reportRange(q); ok {
			t.Fatalf("accepted invalid period %q", q)
		}
	}
	for _, q := range []string{
		"from=2026-12-01T00:00:00Z&to=2027-01-01T00:00:00Z",
		"from=2026-12-01T00:00:00.000001Z&to=2026-12-02T00:00:00Z",
	} {
		if _, _, ok := reportRange(q); !ok {
			t.Fatalf("rejected valid UTC period %q", q)
		}
	}
	for _, tc := range []struct {
		raw, want string
		places    int
	}{
		{"0", "0", 6}, {"1", "0.000000000000000001", 18},
		{"9007199254740993000000000000000001", "9007199254740993.000000000000000001", 18},
		{"1234500000", "1234.5", 6}, {"101", "0.000000101", 9},
	} {
		if got, ok := reportDecimal(tc.raw, tc.places); !ok || got != tc.want {
			t.Fatalf("%q: %q %v", tc.raw, got, ok)
		}
	}
	for _, bad := range []string{"", "00", "123.4", "NaN", "+2", "-1", "Infinity", "1e9"} {
		if _, ok := reportDecimal(bad, 6); ok {
			t.Fatalf("accepted bad atomic amount %q", bad)
		}
	}
}

// A clock-independent read fixture. Relations preserve the report's exact
// stock column names; the separate migration test checks the deployed shape.
const reportFixtureSQL = `
CREATE TABLE huetix_m0.orders(
 trade_id text PRIMARY KEY, project_id text NOT NULL, method text NOT NULL,status text NOT NULL,
 payable_raw numeric NOT NULL, created_at timestamptz NOT NULL,token_contract text,recipient text,
 usdc_watch_recipient text,bnb_recipient text,ton_receiving_account text,tron_recipient_hex text,eth_recipient_hex text,
 eth_delegated_enrollment_id text);
CREATE TABLE huetix_m0.payment_effects(
 event_id text PRIMARY KEY,project_id text NOT NULL,trade_id text NOT NULL UNIQUE,chain_id bigint,tx_hash text,ordinal bigint,
 bnb_tx_hash text,bnb_recipient text,bnb_raw_wei numeric,ton_network text,ton_account_raw text,ton_tx_hash bytea,
 tron_network text,tron_tx_id text,tron_event_kind text,tron_event_index integer,tron_raw numeric,
 eth_network text,eth_tx_id text,eth_event_kind text,eth_event_index integer,eth_raw numeric,
 eth_native_tx_id text,eth_native_raw numeric,eth_delegated_tx_id text);
CREATE TABLE huetix_m0.inbox(chain_id bigint,tx_hash text,ordinal bigint,contract text,recipient text,raw_amount numeric,block_time bigint,state text,incident boolean DEFAULT false);
CREATE TABLE huetix_m0.usdc_inbox(chain_id bigint,tx_hash text,ordinal bigint,project_id text,recipient text,raw_amount numeric,block_time bigint,contract text);
CREATE TABLE huetix_m0.bnb_observations(chain_id bigint,method text,tx_hash text,project_id text,recipient text,raw_wei numeric,block_time bigint);
CREATE TABLE huetix_m0.ton_inbox(network text,account_raw text,tx_hash bytea,method text,raw_amount numeric,tx_at timestamptz,review text DEFAULT '');
CREATE TABLE huetix_m0.tron_inbox(network text,tx_id text,event_kind text,event_index integer,method text,recipient_hex text,amount_raw numeric,block_time_ms bigint);
CREATE TABLE huetix_m0.eth_inbox(network text,tx_id text,event_kind text,event_index integer,method text,recipient_hex text,amount_raw numeric,block_time bigint);
CREATE TABLE huetix_m0.eth_native_inbox(tx_id text,recipient_hex text,amount_raw numeric,block_time bigint,verified boolean);
CREATE TABLE huetix_m0.settlement_results(chain_id bigint,tx_hash text,ordinal bigint,disposition text,project_id text,trade_id text,paid_event_id text);
CREATE TABLE huetix_m0.bnb_settlement_results(chain_id bigint,method text,tx_hash text,disposition text,project_id text,trade_id text,paid_event_id text);
CREATE TABLE huetix_m0.ton_dispositions(network text,account_raw text,tx_hash bytea,disposition text,project_id text,trade_id text,paid_event_id text);
CREATE TABLE huetix_m0.tron_dispositions(network text,tx_id text,event_kind text,event_index integer,disposition text,project_id text,trade_id text,paid_event_id text);
CREATE TABLE huetix_m0.eth_dispositions(network text,tx_id text,event_kind text,event_index integer,disposition text,project_id text,trade_id text,paid_event_id text);
CREATE TABLE huetix_m0.eth_native_dispositions(tx_id text,disposition text,project_id text,trade_id text,paid_event_id text);

`

func TestMerchantReportThroughHTTPAndPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	db := isolatedDashboardPostgres(t, ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(SchemaSQL + reportFixtureSQL)
	const user, password = "report-fixture-owner", "synthetic-report-only"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(db, Config{Origin: testOrigin, Username: user, PasswordHash: string(hash)})
	if err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	s.Mount(engine)
	browser := ownerTestBrowser{t: t, router: engine}
	const dir = "/api/admin/projects"
	const period = "?from=2026-12-07T00:00:00Z&to=2026-12-08T00:00:00Z"
	browser.call(http.MethodGet, dir+"/prj_00000000000000000000000000000000/report"+period, nil, "", http.StatusForbidden)
	browser.csrf = browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": user, "password": password}, testOrigin, http.StatusOK).Data["csrf_token"].(string)
	a := browser.call(http.MethodPost, dir, gin.H{"name": "A"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	b := browser.call(http.MethodPost, dir, gin.H{"name": "B"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	report := func(project string) merchantReportData {
		t.Helper()
		res := browser.call(http.MethodGet, dir+"/"+project+"/report"+period, nil, "", http.StatusOK)
		wire, err := json.Marshal(res.Data)
		if err != nil {
			t.Fatal(err)
		}
		var out merchantReportData
		if err = json.Unmarshal(wire, &out); err != nil {
			t.Fatal(err)
		}
		if out.PaymentTimeBasis != "verified_block_inclusion" || out.InvoiceTimeBasis != "created_at" ||
			out.Coverage != "simple_m0_linked_finalized_effects" || len(out.Excludes) != 3 || out.Totals == nil ||
			out.From != "2026-12-07T00:00:00Z" || out.To != "2026-12-08T00:00:00Z" {
			t.Fatalf("bad report contract: %s", res.raw)
		}
		return out
	}
	if got := report(b); len(got.Totals) != 0 || got.DelegatedEthereumEvidence {
		t.Fatalf("bad empty draft on schema16 %+v", got)
	}
	browser.call(http.MethodGet, dir+"/"+a+"/report"+period+"&project_id="+b, nil, "", http.StatusBadRequest)
	const in = "2026-12-07T00:00:00Z"
	const before = "2026-12-06T23:59:59Z"
	const end = "2026-12-08T00:00:00Z"
	const raw = "9007199254740993000000000000000001"
	start, _ := time.Parse(time.RFC3339, in)
	endAt := start.Add(24 * time.Hour).Unix()
	order := func(project, id, method, state, amount, at string) {
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,method,status,payable_raw,created_at,
			token_contract,recipient,usdc_watch_recipient,bnb_recipient,ton_receiving_account,tron_recipient_hex,eth_recipient_hex)
			VALUES($1,$2,$3,$4,$5::numeric,$6::timestamptz,'contract',$2,$2,$2,$2,$2,$2)`, id, project, method, state, amount, at)
	}
	bsc := func(p, id, method, amount string, when int64) {
		exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,chain_id,tx_hash,ordinal)
			VALUES($1,$2,$1,56,$1,0)`, id, p)
		if method == "usdt.bep20" {
			exec("INSERT INTO huetix_m0.inbox VALUES(56,$1,0,'contract',$2,$3::numeric,$4,'settled',false)", id, p, amount, when)
		} else {
			exec("INSERT INTO huetix_m0.usdc_inbox VALUES(56,$1,0,$2,$2,$3::numeric,$4,'contract')", id, p, amount, when)
			exec("INSERT INTO huetix_m0.inbox VALUES(56,$1,0,'contract',$2,$3::numeric,$4,'usdc_recorded',false)", id, p, amount, when)
		}
	}
	order(a, "late", "usdt.bep20", "paid", raw, before)
	bsc(a, "late", "usdt.bep20", raw, start.Unix())
	order(a, "end", "usdt.bep20", "paid", "21", "2026-12-07T23:59:59Z")
	bsc(a, "end", "usdt.bep20", "21", endAt)
	order(a, "waiting", "usdt.bep20", "waiting", "2", in)
	order(a, "manual-legacy", "usdt.bep20", "paid", "3", in) // no effect: invoice only
	order(a, "outside", "usdt.bep20", "waiting", "1000", end)
	order(a, "bsc-usdc", "usdc.bep20", "paid", "1000000000000000000", in)
	bsc(a, "bsc-usdc", "usdc.bep20", "1000000000000000000", start.Unix())
	order(b, "other", "usdt.bep20", "paid", "999", in)
	bsc(b, "other", "usdt.bep20", "999", start.Unix())
	order(a, "gram", "ton.gram", "paid", "123", in)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,ton_network,ton_account_raw,ton_tx_hash)
		VALUES('gram',$1,'gram','ton-mainnet',$1,decode('ab','hex'))`, a)
	exec("INSERT INTO huetix_m0.ton_inbox VALUES('ton-mainnet',$1,decode('ab','hex'),'ton.gram',123,$2::timestamptz)", a, in)
	order(a, "ton-usdt", "usdt.ton", "paid", "123", in)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,ton_network,ton_account_raw,ton_tx_hash)
		VALUES('ton-usdt',$1,'ton-usdt','ton-mainnet',$1,decode('cd','hex'))`, a)
	exec("INSERT INTO huetix_m0.ton_inbox VALUES('ton-mainnet',$1,decode('cd','hex'),'usdt.ton',123,$2::timestamptz)", a, in)
	order(a, "trx", "tron.trx", "paid", "6", in)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,tron_network,tron_tx_id,tron_event_kind,tron_event_index,tron_raw)
		VALUES('trx',$1,'trx','tron-mainnet','trx','native_transfer',0,6)`, a)
	exec("INSERT INTO huetix_m0.tron_inbox VALUES('tron-mainnet','trx','native_transfer',0,'tron.trx',$1,6,$2)", a, endAt*1000-1)
	order(a, "bnb", "bsc.bnb", "paid", "1230000000000000000", in)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,bnb_tx_hash,bnb_recipient,bnb_raw_wei)
		VALUES('bnb',$1,'bnb','bnb',$1,1230000000000000000)`, a)
	exec("INSERT INTO huetix_m0.bnb_observations VALUES(56,'bsc.bnb','bnb',$1,$1,1230000000000000000,$2)", a, start.Unix())
	order(a, "eth", "ethereum.eth", "paid", "1000000000000000000", in)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_native_tx_id,eth_native_raw)
		VALUES('eth',$1,'eth','eth',1000000000000000000)`, a)
	exec("INSERT INTO huetix_m0.eth_native_inbox VALUES('eth',$1,1000000000000000000,$2,true)", a, start.Unix())
	for _, method := range []string{"usdt.erc20", "usdc.erc20"} {
		order(a, method, method, "paid", "17", in)
		exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_network,eth_tx_id,eth_event_kind,eth_event_index,eth_raw)
			VALUES($2,$1,$2,'ethereum-mainnet',$2,'erc20_log',0,17)`, a, method)
		exec("INSERT INTO huetix_m0.eth_inbox VALUES('ethereum-mainnet',$2,'erc20_log',0,$2,$1,17,$3)", a, method, start.Unix())
	}
	order(a, "tron-usdt", "usdt.trc20", "paid", "31", in)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,tron_network,tron_tx_id,tron_event_kind,tron_event_index,tron_raw)
		VALUES('tron-usdt',$1,'tron-usdt','tron-mainnet','tron-usdt','trc20_log',2,31)`, a)
	exec("INSERT INTO huetix_m0.tron_inbox VALUES('tron-mainnet','tron-usdt','trc20_log',2,'usdt.trc20',$1,31,$2)", a, start.Unix()*1000)
	exec(`
INSERT INTO huetix_m0.settlement_results
  SELECT chain_id,tx_hash,ordinal,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects WHERE chain_id IS NOT NULL;
INSERT INTO huetix_m0.bnb_settlement_results
  SELECT 56,'bsc.bnb',bnb_tx_hash,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects WHERE bnb_tx_hash IS NOT NULL;
INSERT INTO huetix_m0.ton_dispositions
  SELECT ton_network,ton_account_raw,ton_tx_hash,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects WHERE ton_tx_hash IS NOT NULL;
INSERT INTO huetix_m0.tron_dispositions
  SELECT tron_network,tron_tx_id,tron_event_kind,tron_event_index,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects WHERE tron_tx_id IS NOT NULL;
INSERT INTO huetix_m0.eth_dispositions
  SELECT eth_network,eth_tx_id,eth_event_kind,eth_event_index,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects WHERE eth_tx_id IS NOT NULL;
INSERT INTO huetix_m0.eth_native_dispositions
  SELECT eth_native_tx_id,'booked',project_id,trade_id,event_id FROM huetix_m0.payment_effects WHERE eth_native_tx_id IS NOT NULL;
`)
	got := report(a)
	if len(got.Totals) != 10 {
		t.Fatalf("wrong rail count: %+v", got.Totals)
	}
	m := map[string]reportTotal{}
	for _, v := range got.Totals {
		m[v.Method] = v
	}
	i := m["usdt.bep20"]
	if i.InvoiceCount != 3 || i.PaymentCount != 1 || i.InvoicedAtomic != "26" || i.PaidAtomic != raw ||
		i.PaidAmount != "9007199254740993.000000000000000001" || i.Decimals != 18 {
		t.Fatalf("BSC invoice/payment time or exact arithmetic: %+v", i)
	}
	for method, want := range map[string]string{"usdc.bep20": "1", "ton.gram": "0.000000123", "usdt.ton": "0.000123",
		"tron.trx": "0.000006", "bsc.bnb": "1.23", "ethereum.eth": "1", "usdt.erc20": "0.000017",
		"usdc.erc20": "0.000017", "usdt.trc20": "0.000031"} {
		if got := m[method]; got.InvoiceCount != 1 || got.PaymentCount != 1 || got.PaidAmount != want || got.Network == "" || got.Asset == "" {
			t.Fatalf("%s %+v", method, got)
		}
	}
	if got := report(b); len(got.Totals) != 1 || got.Totals[0].PaidAtomic != "999" {
		t.Fatalf("B cross-project leak: %+v", got)
	}
	refuse := func(project string) {
		t.Helper()
		res := browser.call(http.MethodGet, dir+"/"+project+"/report"+period, nil, "", http.StatusServiceUnavailable)
		if res.Data != nil {
			t.Fatalf("invalid evidence published partial results: %s", res.raw)
		}
	}
	order(a, "wrong-tenant", "usdt.bep20", "paid", "33", in)
	bsc(b, "wrong-tenant", "usdt.bep20", "33", start.Unix())
	refuse(a) // own trade, foreign effect project
	refuse(b) // own-addressed effect, foreign trade
	exec("DELETE FROM huetix_m0.payment_effects WHERE event_id='wrong-tenant'")
	exec("DELETE FROM huetix_m0.orders WHERE trade_id='wrong-tenant'")
	exec("UPDATE huetix_m0.inbox SET state='pending' WHERE tx_hash='late'")
	refuse(a)
	exec("UPDATE huetix_m0.inbox SET state='settled', incident=true WHERE tx_hash='late'")
	if got := report(a); len(got.Totals) != 10 {
		t.Fatalf("post-booking incident erased an existing payment: %+v", got)
	}
	exec("UPDATE huetix_m0.inbox SET contract='foreign-token' WHERE tx_hash='bsc-usdc'")
	refuse(a)
	exec("UPDATE huetix_m0.inbox SET contract='contract' WHERE tx_hash='bsc-usdc'")
	exec("UPDATE huetix_m0.ton_dispositions SET disposition='invalid_execution', paid_event_id=NULL WHERE trade_id='gram'")
	refuse(a)
	exec("UPDATE huetix_m0.ton_dispositions SET disposition='booked', paid_event_id='gram' WHERE trade_id='gram'")
	exec("UPDATE huetix_m0.projects SET owner_username='other-owner' WHERE id=$1", b)
	browser.call(http.MethodGet, dir+"/"+b+"/report"+period, nil, "", http.StatusNotFound)
	// A broken own effect must not be normalized to a zero/partial report.
	exec("DELETE FROM huetix_m0.eth_inbox WHERE tx_id='usdc.erc20'")
	failed := browser.call(http.MethodGet, dir+"/"+a+"/report"+period, nil, "", http.StatusServiceUnavailable)
	if failed.Data != nil {
		t.Fatalf("incomplete evidence leaked a partial report: %s", failed.raw)
	}
	exec("INSERT INTO huetix_m0.eth_inbox VALUES('ethereum-mainnet','usdc.erc20','erc20_log',0,'usdc.erc20',$1,17,$2)", a, start.Unix())
	// Optional schema17 evidence is consumed only if both known relations exist.
	exec(`CREATE TABLE huetix_m0.eth_delegated_positive(tx_id text,trade_id text,project_id text,recipient_hex text,raw numeric);
	     CREATE TABLE huetix_m0.eth_delegated_fact(tx_id text,trade_id text,project_id text,raw numeric,block_time bigint,enrollment_id text);
         CREATE TABLE huetix_m0.eth_delegated_disposition(tx_id text,disposition text,project_id text,trade_id text,paid_event_id text);`)
	order(a, "delegated", "ethereum.eth", "paid", "25", in)
	exec("UPDATE huetix_m0.orders SET eth_delegated_enrollment_id='fixture' WHERE trade_id='delegated'")
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_delegated_tx_id) VALUES('delegate',$1,'delegated','delegate')`, a)
	exec("INSERT INTO huetix_m0.eth_delegated_positive VALUES('delegate','delegated',$1,$1,25)", a)
	exec("INSERT INTO huetix_m0.eth_delegated_fact VALUES('delegate','delegated',$1,25,$2,'fixture')", a, start.Unix())
	exec("INSERT INTO huetix_m0.eth_delegated_disposition VALUES('delegate','booked',$1,'delegated','delegate')", a)
	got = report(a)
	if !got.DelegatedEthereumEvidence {
		t.Fatalf("optional delegated evidence not selected")
	}
	for _, r := range got.Totals {
		if r.Method == "ethereum.eth" {
			if r.PaidAtomic != "1000000000000000025" || r.PaymentCount != 2 {
				t.Fatalf("delegated aggregation: %+v", r)
			}
			return
		}
	}
	t.Fatal("ETH row missing")
}
