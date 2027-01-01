package orderstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestProjectOrderHistoryPostgres(t *testing.T) {
	ctx := t.Context()
	db := orderstore.OpenIsolatedOrdersPostgres(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(scanner.SchemaSQL + settlement.SchemaSQL + delivery.SchemaSQL)
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const exact = "12.309999999999999999"
	const checkout = "https://buyer.example.test/pay/checkout/"
	const oldCheckout = "https://old-buyer.example.test/pay/checkout/B1"
	const invalidCheckout = "javascript:alert(1)"
	created := time.Now().UTC().Truncate(time.Second).Add(123456 * time.Microsecond)
	seedOrder := func(trade, project, ref, address, status, savedURL string, offset time.Duration) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders (trade_id,project_id,external_order_id,chain_id,token_contract,recipient,
            payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
            payment_url,start_height,callback_version,created_at,expires_at,status)
            VALUES($1,$2,$3,56,$4,$5,12309999999999999999,12.30,1,$6,'historical-test','test',$7,
				   $10,100,1,$7,$8,$9)`,
			trade, project, ref, orderstore.TokenContract, address, exact, created.Add(offset), created.Add(offset+20*time.Minute), status, savedURL)
	}
	seedOrder("A3", "A", "demo-42", addrA, "paid", checkout+"A3", 0)
	seedOrder("A2", "A", "another", addrA, "waiting", checkout+"A2", 0)
	seedOrder("A1", "A", "elapsed", addrA, "waiting", invalidCheckout, -time.Hour)
	seedOrder("B1", "B", "demo-42", addrB, "waiting", oldCheckout, 0)
	exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,
            block_hash,block_height,block_time,tx_index,global_index)
          VALUES(56,'tx-test',0,$1,'[]','test','sender-test',$2,12309999999999999999,'block-test',101,1,0,0)`, orderstore.TokenContract, addrA)
	exec(`INSERT INTO huetix_m0.payment_effects VALUES ('event-a',56,'tx-test',0,'A','A3');
          INSERT INTO huetix_m0.callback_outbox VALUES ('event-a','A','A3','https://receiver.example.test/',
            'key-a','1','synthetic-signed-body');`)
	store := &orderstore.Store{DB: db} // No quote, RPC readiness or delivery worker is available.
	read := func(project string, limit int, before *orderstore.HistoryCursor) ([]orderstore.HistoryOrder, bool) {
		t.Helper()
		page, more, err := store.ListProjectOrders(ctx, project, limit, before)
		if err != nil {
			t.Fatal(err)
		}
		return page, more
	}
	page, more := read("A", 2, nil)
	if !more || len(page) != 2 || page[0] != (orderstore.HistoryOrder{
		ProjectID: "A", ExternalOrderID: "demo-42", TradeID: "A3", Recipient: addrA,
		PriceUSD: "12.30", PayableUSDT: exact, Status: "paid", DeliveryState: "pending", CreatedAt: created,
		ExpiresAt: created.Add(20 * time.Minute), PaymentURL: checkout + "A3",
	}) || page[1].TradeID != "A2" || page[1].DeliveryState != "not_started" || page[1].Status != "waiting" {
		t.Fatalf("first page: %+v, more %t", page, more)
	}
	cursor := &orderstore.HistoryCursor{CreatedAt: page[1].CreatedAt, TradeID: page[1].TradeID}
	seedOrder("A4", "A", "newer", addrA, "cancelled", checkout+"A4", time.Second)
	second, more := read("A", 2, cursor)
	if more || len(second) != 1 || second[0].TradeID != "A1" || second[0].Status != "expired" ||
		second[0].DeliveryState != "not_started" || second[0].PaymentURL != invalidCheckout {
		t.Fatalf("second page: %+v, more %t", second, more)
	}
	foreign, more := read("B", 2, nil)
	if more || len(foreign) != 1 || foreign[0].TradeID != "B1" || foreign[0].Recipient != addrB ||
		foreign[0].DeliveryState != "not_started" || foreign[0].PaymentURL != oldCheckout {
		t.Fatalf("project B: %+v, more %t", foreign, more)
	}
	for _, row := range []orderstore.HistoryOrder{second[0], foreign[0]} {
		detail, err := store.ReadProjectOrder(ctx, row.ProjectID, row.TradeID)
		if err != nil || detail != row {
			t.Fatalf("detail diverges from historical row: %+v, %v", detail, err)
		}
	}
	exec(`INSERT INTO huetix_m0.callback_delivery(event_id,state,lease_token,lease_until)
	         VALUES ('event-a','sending','test-lease',clock_timestamp()+interval '30 seconds')`)
	sending, err := store.ReadProjectOrder(ctx, "A", "A3")
	if err != nil || sending.DeliveryState != "pending" {
		t.Fatalf("sending: %+v, %v", sending, err)
	}
	exec(`UPDATE huetix_m0.callback_delivery SET state='retry', lease_token=NULL, lease_until=NULL WHERE event_id='event-a'`)
	retry, _ := read("A", 4, nil)
	if len(retry) != 4 || retry[0].Status != "cancelled" || retry[1].Status != "paid" || retry[1].DeliveryState != "retry" {
		t.Fatalf("retry: %+v", retry)
	}
	exec(`UPDATE huetix_m0.callback_delivery SET state='delivered', delivered_at=clock_timestamp() WHERE event_id='event-a'`)
	delivered, _ := read("A", 4, nil)
	if len(delivered) != 4 || delivered[1].Status != "paid" || delivered[1].DeliveryState != "acknowledged" {
		t.Fatalf("acknowledged: %+v", delivered)
	}
	detail, err := store.ReadProjectOrder(ctx, "A", "A3")
	if err != nil || detail.TxHash == nil || *detail.TxHash != "tx-test" {
		t.Fatalf("scoped payment evidence: %+v, %v", detail, err)
	}
	detail.TxHash = nil
	if detail != delivered[1] {
		t.Fatalf("detail diverges from saved history row: %+v", detail)
	}
	if _, err := store.ReadProjectOrder(ctx, "B", "A3"); !errors.Is(err, orderstore.ErrMissing) {
		t.Fatalf("foreign trade read: %v", err)
	}
	exec(`ALTER TABLE huetix_m0.callback_delivery RENAME TO callback_delivery_unavailable`)
	if _, _, err := store.ListProjectOrders(ctx, "A", 1, nil); !errors.Is(err, orderstore.ErrUnavailable) {
		t.Fatalf("SQL error became a valid page: %v", err)
	}
}

func TestLegacyOrderReadersScopeBeforePagingPostgres(t *testing.T) {
	ctx := t.Context()
	db := orderstore.OpenIsolatedOrdersPostgres(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(scanner.SchemaSQL + settlement.SchemaSQL + delivery.SchemaSQL)
	// Only the disposable fixture admits future/unsupported record shapes.
	// The readers must not consume the USDT slots of a different BSC asset.
	exec(`ALTER TABLE huetix_m0.orders
	  DROP CONSTRAINT orders_token_contract_check,
	  ALTER COLUMN chain_id DROP NOT NULL, ALTER COLUMN token_contract DROP NOT NULL,
	  ALTER COLUMN recipient DROP NOT NULL, ALTER COLUMN rate_usd_per_usdt DROP NOT NULL,
	  ALTER COLUMN payable_usdt DROP NOT NULL, ALTER COLUMN start_height DROP NOT NULL,
	  ADD COLUMN method text DEFAULT 'usdt.bep20' NOT NULL, ADD COLUMN ton_owner_raw text,
	  ADD COLUMN ton_friendly text, ADD COLUMN ton_payable_amount numeric, ADD COLUMN ton_memo text,
	  ADD COLUMN ton_rate_usd_per_asset numeric, ADD COLUMN ton_payment_uri text,
	  ADD COLUMN ton_start_lt numeric, ADD COLUMN ton_start_hash bytea,
	  ADD COLUMN ton_jetton_wallet_raw text, ADD COLUMN ton_jetton_master_raw text;
	  ALTER TABLE huetix_m0.payment_effects ADD COLUMN ton_tx_hash bytea`)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	const addr = "0x1111111111111111111111111111111111111111"
	const usdc = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"
	const unknown = "0x3333333333333333333333333333333333333333"
	seedBSC := func(trade, method, token string, offset time.Duration) {
		t.Helper()
		created := at.Add(offset)
		exec(`INSERT INTO huetix_m0.orders (trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,
		  payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
		  payment_url,start_height,callback_version,created_at,expires_at,status)
		  VALUES($1,'A',$1,$2,56,$3,$4,12500000000000000000,10,
		      CASE WHEN $3=$7 THEN 0.8 END,CASE WHEN $3=$7 THEN 12.5 END,'fixture','fixture',$5,
		      'https://buyer.example.test/checkout/'||$1,100,1,$5,$6,'waiting')`,
			trade, method, token, addr, created, created.Add(20*time.Minute), orderstore.TokenContract)
	}
	seedTON := func(trade, method, memo string, offset time.Duration) {
		t.Helper()
		created := at.Add(offset)
		exec(`INSERT INTO huetix_m0.orders (trade_id,project_id,external_order_id,method,payable_raw,price_usd,
		  amount_policy,quote_source_version,quote_observed_at,payment_url,callback_version,
		  created_at,expires_at,status,ton_owner_raw,ton_friendly,ton_payable_amount,ton_memo,
		  ton_rate_usd_per_asset,ton_payment_uri,ton_start_lt)
		  VALUES($1,'A',$1,$2,1250000000,10,'fixture','fixture',$3,'https://buyer.example.test/checkout/'||$1,
		      1,$3,$4,'waiting','0:fixture','ton-owner-fixture',1.25,$5,8,'ton://transfer/fixture',0)`,
			trade, method, created, created.Add(20*time.Minute), memo)
	}
	seedBSC("old-bsc-newer", "usdt.bep20", orderstore.TokenContract, 5*time.Second)
	seedBSC("old-bsc-older", "usdt.bep20", orderstore.TokenContract, 1*time.Second)
	seedBSC("future-usdc-newest", "usdc.bep20", usdc, 9*time.Second)
	seedBSC("future-usdc-middle", "usdc.bep20", usdc, 4500*time.Millisecond)
	seedBSC("fake-usdt-contract", "usdt.bep20", unknown, 8*time.Second)
	seedBSC("future-other-bsc", "bsc.other", unknown, 6*time.Second)
	seedTON("old-native", orderstore.TONNativeMethod, "34289651", 4*time.Second)
	seedTON("old-ton-usdt", orderstore.TONUSDTMethod, "34289652", 3*time.Second)
	seedTON("future-other-ton", "ton.future", "34289653", 7*time.Second)
	// Method alone is not an admitted network: never decode this as TON.
	seedBSC("foreign-shape-of-ton", orderstore.TONNativeMethod, unknown, 5500*time.Millisecond)

	for _, mixed := range []bool{false, true} {
		s := &orderstore.Store{DB: db, TONCatalog: mixed}
		for _, denied := range []string{"future-usdc-newest", "future-usdc-middle", "fake-usdt-contract", "future-other-bsc", "future-other-ton", "foreign-shape-of-ton"} {
			if _, err := s.ReadProjectOrder(ctx, "A", denied); !errors.Is(err, orderstore.ErrMissing) {
				t.Fatalf("catalog=%t leaked/unavailable detail for %s: %v", mixed, denied, err)
			}
			want := orderstore.ErrMissing
			// Impossible under installed rail constraints: the old TON
			// decoder still must fail closed if a corrupted row is present.
			if mixed && denied == "foreign-shape-of-ton" {
				want = orderstore.ErrUnavailable
			}
			if _, err := s.Get(ctx, "A", denied); !errors.Is(err, want) {
				t.Fatalf("catalog=%t project reference %s: %v", mixed, denied, err)
			}
			if _, err := s.GetByTradeID(ctx, denied); !errors.Is(err, want) {
				t.Fatalf("catalog=%t buyer reference %s: %v", mixed, denied, err)
			}
		}
		first, more, err := s.ListProjectOrders(ctx, "A", 2, nil)
		if err != nil || len(first) != 2 || first[0].TradeID != "old-bsc-newer" || more != mixed {
			t.Fatalf("catalog=%t first page: %+v %t %v", mixed, first, more, err)
		}
		wantSecond := "old-bsc-older"
		if mixed {
			wantSecond = "old-native"
		}
		if first[1].TradeID != wantSecond || first[0].PayableUSDT != "12.5" {
			t.Fatalf("catalog=%t first page skipped/renamed old rail: %+v", mixed, first)
		}
		second, more, err := s.ListProjectOrders(ctx, "A", 2, &orderstore.HistoryCursor{CreatedAt: first[1].CreatedAt, TradeID: first[1].TradeID})
		if err != nil || more {
			t.Fatalf("catalog=%t cursor: %+v %t %v", mixed, second, more, err)
		}
		if mixed {
			if len(second) != 2 || second[0].TON == nil || second[0].TON.Method != orderstore.TONUSDTMethod ||
				second[0].TradeID != "old-ton-usdt" || second[1].TradeID != "old-bsc-older" || second[1].TON != nil {
				t.Fatalf("approved mixed tail: %+v", second)
			}
		} else if len(second) != 0 {
			t.Fatalf("USDT-only tail included unsupported orders: %+v", second)
		}
		if got, err := s.GetByTradeID(ctx, "old-bsc-newer"); err != nil || got.PayableUSDT != "12.5" || got.TON != nil {
			t.Fatalf("legacy checkout regressed: %+v %v", got, err)
		}
	}
}
