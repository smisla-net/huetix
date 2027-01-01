package gateway

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

// Seed persisted projection input under stock constraints in the disposable
// fixture. Scanner verification, settlement, and live funds are outside this
// read regression. The existing mounted test covers real settlement for BSC USDT.
func checkDemoTypedReceipts(t *testing.T, ctx context.Context, db *sql.DB, priorTrade, owner, checkout string,
	read, readOther func() map[string]any,
) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const project = "prj_ffffffffffffffffffffffffffffffff"
	const recipient = "Typed receipt fixture"
	const bnbTrade, ethTrade, tronTrade = "FixtureBNB00000001", "FixtureETH00000001", "FixtureTRX00000001"
	const bnbAmount, ethAmount, tronAmount = "0.00001667", "0.0001", "0.13"
	const evmUSD, bnbUSD, tronUSD = "0.10", "0.01", "0.13"
	created := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	included := created.Add(3 * time.Second)
	tronIncluded := included.Add(123 * time.Millisecond)
	hex := func(ch string, size int) string { return "0x" + strings.Repeat(ch, size) }
	bnbAddress, ethAddress, sender := hex("4", 40), hex("5", 40), hex("6", 40)
	bnbHash, ethHash, tronHash := hex("2", 64), hex("3", 64), strings.Repeat("7", 64)
	tronRaw, tronAddress := "41"+strings.Repeat("31", 20), "TETK3PZ6nXV39WT7PwfviU9beWm95cwKRo"
	destination := checkout + "/api/portal/demo-local/" + project

	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,$3)`, project, owner, recipient)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile,tron_profile)
 VALUES($1,1,$2,'synthetic-typed-receipt-key','epusdt-ethereum-v1','epusdt-tron-amount-v1')`, project, destination)
	exec(`INSERT INTO huetix_coss.demo_local_projects(project_id) VALUES($1)`, project)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,100)`, bnbAddress, project)
	exec(`INSERT INTO huetix_m0.bnb_watch(recipient,project_id,start_height,start_parent_hash)
 VALUES($1,$2,101,$3)`, bnbAddress, project, hex("8", 64))
	exec(`INSERT INTO huetix_coss.bsc_methods(project_id,bnb_address,bnb_version,bnb_enabled) VALUES($1,$2,1,true)`,
		project, bnbAddress)
	exec(`INSERT INTO huetix_m0.bnb_gross_pilot(singleton,profile,project_id,recipient,callback_version,callback_profile,source_digest)
 VALUES(true,'bsc-bnb-gross-direct-v1',$1,$2,1,$3,repeat('8',64))`, project, bnbAddress, bnbstore.NativeCallbackProfile)
	exec(`INSERT INTO huetix_m0.eth_recipients(recipient_hex,project_id,recipient_display) VALUES($1,$2,$1)`, ethAddress, project)
	exec(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash)
 VALUES('ethereum.eth',$1,100,101,$2)`, ethAddress, hex("5", 64))
	exec(`INSERT INTO huetix_m0.tron_recipients(recipient_hex,project_id,recipient_base58) VALUES($1,$2,$3)`, tronRaw, project, tronAddress)
	exec(`INSERT INTO huetix_m0.tron_scan_watch(method,recipient_hex,start_height,start_id,start_ms,frontier_ms,head_height,head_ms,head_id)
 VALUES('tron.trx',$1,100,$2,$3,$3,100,$3,$2)`, tronRaw, strings.Repeat("9", 64), created.UnixMilli())
	exec(`INSERT INTO huetix_m0.tron_receipt_jobs(method,recipient_hex,tx_id,windows,state,checked_at,check_time_ms,result_hash)
 VALUES('tron.trx',$1,$2,int8multirange(int8range($3::bigint-100,$3::bigint+100,'[)')),'verified',clock_timestamp(),$3,decode(repeat('a',64),'hex'))`,
		tronRaw, tronHash, tronIncluded.UnixMilli())

	exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,chain_id,recipient,payable_raw,price_usd,
 amount_policy,quote_source_version,quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status,
 bnb_callback_profile,bnb_rate_usd_per_asset,bnb_base_amount,bnb_adjustment_amount,bnb_payable_amount)
 VALUES($1,$2,$1,'bsc.bnb',56,$3,16670000000000,0.01,$4,$5,$6,$7,101,1,$6,$6::timestamptz+interval '1200 seconds','paid',
 $8,600,0.00001667,0,0.00001667)`, bnbTrade, project, bnbAddress, bnbstore.NativeAmountPolicy, bnbstore.NativeQuoteSource,
		created, checkout+"/pay/checkout/"+bnbTrade, bnbstore.NativeCallbackProfile)
	exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
 quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
 eth_recipient_hex,eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile)
 VALUES($1,$2,$1,'ethereum.eth',100000000000000,0.10,'ethereum-native-micro-allocation-v1',
 $3,$4,$5,1,$4,$4::timestamptz+interval '1200 seconds','paid',$6,$6,100,1000,0.0001,0,0.0001,'epusdt-ethereum-v1')`,
		ethTrade, project, ethrail.NativeQuote, created, checkout+"/pay/checkout/"+ethTrade, ethAddress)
	exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
 quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
 tron_recipient_hex,tron_recipient_base58,tron_start_height,tron_rate,tron_base,tron_adjustment,tron_amount,tron_callback_profile)
 VALUES($1,$2,$1,'tron.trx',130000,0.13,'tron-asset-cent-allocation-v1',
 'synthetic',$3,$4,1,$3,$3::timestamptz+interval '1200 seconds','paid',$5,$6,100,1,0.13,0,0.13,'epusdt-tron-amount-v1')`,
		tronTrade, project, created, checkout+"/pay/checkout/"+tronTrade, tronRaw, tronAddress)

	// BNB has an exact typed effect and observation, with no booked disposition
	// to attest the inclusion timestamp. The hash still belongs to the saved order.
	exec(`INSERT INTO huetix_m0.bnb_observations(chain_id,method,tx_hash,block_height,block_hash,block_time,tx_index,sender,recipient,project_id,raw_wei)
 VALUES(56,'bsc.bnb',$1,102,$2,$3,0,$4,$5,$6,16670000000000)`, bnbHash, hex("9", 64), included.Unix(), sender, bnbAddress, project)
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,bnb_tx_hash,bnb_recipient,bnb_raw_wei)
 VALUES('bsc.bnb:56:'||$1,$2,$3,$1,$4,16670000000000)`, bnbHash, project, bnbTrade, bnbAddress)

	exec(`INSERT INTO huetix_m0.eth_native_inbox(tx_id,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,
 tx_index,tx_type,gas_limit,gas_used,disposition,reason)
 VALUES($1,$2,$3,100000000000000,101,$4,$5,0,2,21000,21000,'verified','')`, ethHash, sender, ethAddress, included.Unix(), hex("5", 64))
	ethEvent := "ethereum-mainnet:" + ethHash + ":native_transfer"
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_native_tx_id,eth_native_recipient,eth_native_raw)
 VALUES($1,$2,$3,$4,$5,100000000000000)`, ethEvent, project, ethTrade, ethHash, ethAddress)
	exec(`INSERT INTO huetix_m0.tron_inbox(network,tx_id,event_kind,event_index,method,recipient_hex,sender_hex,amount_raw,
 block_number,block_id,block_time_ms,source_profile)
 VALUES('tron-mainnet',$1,'native_transfer',0,'tron.trx',$2,$3,130000,101,$4,$5,'trongrid-account-solidified-v1')`,
		tronHash, tronRaw, "41"+strings.Repeat("62", 20), strings.Repeat("8", 64), tronIncluded.UnixMilli())
	tronEvent := "tron-mainnet:" + tronHash + ":native_transfer:0"
	exec(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,tron_network,tron_tx_id,tron_method,tron_event_kind,tron_event_index,tron_recipient_hex,tron_raw)
 VALUES($1,$2,$3,'tron-mainnet',$4,'tron.trx','native_transfer',0,$5,130000)`, tronEvent, project, tronTrade, tronHash, tronRaw)
	outbox := func(event, trade string) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
 VALUES($1,$2,$3,$4,'project-callback','1',$5)`, event, project, trade, destination, []byte("synthetic readback fixture"))
	}
	outbox(ethEvent, ethTrade)
	exec(`INSERT INTO huetix_m0.eth_native_dispositions(tx_id,disposition,project_id,trade_id,paid_event_id)
 VALUES($1,'booked',$2,$3,$4)`, ethHash, project, ethTrade, ethEvent)
	outbox(tronEvent, tronTrade)
	exec(`INSERT INTO huetix_m0.tron_dispositions(network,tx_id,event_kind,event_index,disposition,project_id,trade_id,paid_event_id)
 VALUES('tron-mainnet',$1,'native_transfer',0,'booked',$2,$3,$4)`, tronHash, project, tronTrade, tronEvent)

	want := []struct {
		trade, method, assetAmount, usd, address, tx string
		blockTime                                    time.Time
	}{
		{bnbTrade, "bsc.bnb", bnbAmount, bnbUSD, bnbAddress, bnbHash, time.Time{}},
		{ethTrade, "ethereum.eth", ethAmount, evmUSD, ethAddress, ethHash, included},
		{tronTrade, "tron.trx", tronAmount, tronUSD, tronAddress, tronHash, tronIncluded},
	}
	for i, v := range want {
		exec(`INSERT INTO huetix_coss.demo_orders(external_id,project_id,guest,peer,request_id,method,amount_usd,address,recipient,callback_version)
 SELECT $1,$2,saved.guest,saved.peer,$3,$4,$5::text::numeric,$6,$7,1
 FROM huetix_coss.demo_orders saved JOIN huetix_m0.orders o
 ON (o.project_id,o.external_order_id)=(saved.project_id,saved.external_id) WHERE o.trade_id=$8`,
			v.trade, project, fmt.Sprintf("11111111-2222-4333-8444-%012d", i), v.method, v.usd, v.address, recipient, priorTrade)
	}
	wallet := read()
	rows := wallet["invoices"].([]any)
	if len(rows) != 4 {
		t.Fatalf("mounted guest wallet returned %d invoices, want original and three typed receipts", len(rows))
	}
	byTrade := map[string]map[string]any{}
	for _, raw := range rows {
		row := raw.(map[string]any)
		byTrade[row["id"].(string)] = row
	}
	ref := byTrade[want[0].trade]["recipient_ref"]
	if ref == nil || ref == "" || ref == project || ref == byTrade[priorTrade]["recipient_ref"] {
		t.Fatal("different saved recipients share a project or expose its private ID")
	}
	for _, v := range want {
		t.Run(v.method, func(t *testing.T) {
			got := byTrade[v.trade]
			if got["recipient_ref"] != ref || got["method"] != v.method || got["status"] != "paid" || got["address"] != v.address ||
				got["amount_usd"] != v.usd || got["amount"] != v.assetAmount || got["recipient"] != recipient ||
				got["checkout_url"] != checkout+"/pay/checkout/"+v.trade {
				t.Fatalf("mounted receipt did not preserve saved terms for %s", v.trade)
			}
			if got["tx_hash"] != v.tx {
				t.Errorf("tx_hash = %v, want %s", got["tx_hash"], v.tx)
			}
			if v.blockTime.IsZero() {
				if _, exposed := got["included_at"]; exposed {
					t.Errorf("unconfirmed block time was exposed: %v", got["included_at"])
				}
			} else {
				raw, _ := got["included_at"].(string)
				at, err := time.Parse(time.RFC3339Nano, raw)
				if err != nil || !at.Equal(v.blockTime) {
					t.Errorf("included_at = %v, want %s", got["included_at"], v.blockTime.Format(time.RFC3339Nano))
				}
			}
		})
	}
	other := readOther()["invoices"].([]any)
	if len(other) != 1 {
		t.Fatalf("another guest should retain only its own invoice, got %d", len(other))
	}
	if byTrade[other[0].(map[string]any)["id"].(string)] != nil {
		t.Fatal("guest wallets exposed a shared invoice")
	}
}
