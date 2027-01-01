package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

type legacyEnrollmentFixture struct {
	db                                       *sql.DB
	call                                     func(string, string, string, any, string, int) (map[string]any, string)
	origin, project, token, destination, sql string
	prior                                    map[string]string
	shop                                     mountedUSDCShop
	pending                                  []legacyFixtureDelivery
}

type legacyFixtureDelivery struct {
	method string
	frozen delivery.Message
}

func configureLegacyEnrollmentFixture(p *PaymentServices) {
	p.Ready = func(context.Context, string) (bool, error) { return true, nil }
	p.Quote = func(context.Context) (orderstore.Quote, error) {
		return orderstore.Quote{RateUSDPerUSDT: "0.8", SourceVersion: "legacy-fixture", ObservedAt: time.Now()}, nil
	}
	p.TONCatalog = true
	p.TONReady = func(string) bool { return true }
	p.TONQuote = func(context.Context) (orderstore.TONQuote, error) {
		return orderstore.TONQuote{RateUSDPerAsset: "3", SourceVersion: "legacy-fixture", ObservedAt: time.Now()}, nil
	}
	p.TONUSDTQuote = func(context.Context) (orderstore.TONQuote, error) {
		return orderstore.TONQuote{RateUSDPerAsset: "0.8", SourceVersion: "legacy-fixture", ObservedAt: time.Now()}, nil
	}
}

func newLegacyEnrollmentFixture(t *testing.T, ctx context.Context, db *sql.DB,
	call func(string, string, string, any, string, int) (map[string]any, string),
	ownerOrigin, buyerOrigin, project, token, recipient, destination, arm string) *legacyEnrollmentFixture {
	t.Helper()
	rawOwner := "0:" + strings.Repeat(arm, 64)
	wallet := "0:" + strings.Repeat("c"+arm, 32)
	master, err := tonsource.ParseAddress(orderstore.TONUSDTMaster)
	if err != nil {
		t.Fatal(err)
	}
	call(ownerOrigin, "PUT", "/api/admin/projects/"+project+"/ton-address", map[string]string{"address": rawOwner}, "", 200)
	if _, err := db.ExecContext(ctx, "UPDATE huetix_m0.recipients SET start_height=100 WHERE address=$1", recipient); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
		VALUES($1,100,$2,true) ON CONFLICT(recipient) DO NOTHING`, recipient, "0x"+strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_usdt_bindings
      (owner_raw,wallet_raw,master_raw,lookup_mc_seqno,lookup_root,source_profile)
      VALUES($1,$2,$3,1,decode(repeat('61',32),'hex'),'toncenter-v3-finalized-v1')`, rawOwner, wallet, master.Raw()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_watch
      (account_raw,last_lt,mc_seqno,source_profile,checked_at,receive_ready,source_state,method,jetton_owner_raw)
      VALUES($1,0,1,'toncenter-v3-finalized-v1',clock_timestamp(),true,'ready','ton.gram',NULL),
            ($2,0,1,'toncenter-v3-finalized-v1',clock_timestamp(),true,'ready','usdt.ton',$1)`, rawOwner, wallet); err != nil {
		t.Fatal(err)
	}
	wire, err := os.ReadFile("../../tools/operations/legacy-enrollment-after-usdc.psql")
	if err != nil {
		t.Fatal(err)
	}
	// Execute the checked-in operator query with driver parameters on the
	// disposable database. The transaction below enforces read-only access.
	query := strings.NewReplacer("BEGIN READ ONLY;", "", "ROLLBACK;", "",
		":'project'", "$1", ":'destination'", "$2", ":'prior_version'", "$3", ":'new_version'", "$4",
		":'trade'", "$5", ":'method'", "$6", ":'order_json'", "$7").Replace(string(wire))
	return &legacyEnrollmentFixture{db: db, call: call, origin: buyerOrigin, project: project, token: token,
		destination: destination, sql: query, prior: make(map[string]string)}
}

func (f *legacyEnrollmentFixture) issue(t *testing.T, ctx context.Context, afterOptIn bool) {
	t.Helper()
	for _, method := range []string{"usdt.bep20", "ton.gram", "usdt.ton"} {
		external := "old-" + method
		if afterOptIn {
			external = "new-" + method
		}
		intent := map[string]string{"external_order_id": external, "trade_type": method, "money": "10.00", "fiat": "USD"}
		if method != "usdt.bep20" {
			intent["payment_contract"] = "ton-memo-v1"
		}
		out, _ := f.call(f.origin, "POST", "/api/merchant/v1/order", intent, f.token, 201)
		order := out["data"].(map[string]any)
		trade := order["trade_id"].(string)
		if !afterOptIn {
			f.prior[method] = trade
			f.freezePending(t, ctx, order, trade, method, "1")
			continue
		}
		f.call(f.origin, "GET", "/pay/checkout/"+trade, nil, "", 200)
		var old, next int
		err := f.db.QueryRowContext(ctx, `SELECT prior.callback_version, issued.callback_version
        FROM huetix_m0.orders prior, huetix_m0.orders issued
        WHERE prior.project_id=$1 AND issued.project_id=$1 AND prior.trade_id=$2 AND issued.trade_id=$3`,
			f.project, f.prior[method], trade).Scan(&old, &next)
		if err != nil || old != 1 || next != 2 {
			t.Fatalf("%s versions old=%d new=%d: %v", method, old, next, err)
		}
		f.prove(t, ctx, order, f.project, f.destination, old, next, trade, method, true)
		f.prove(t, ctx, order, f.project+"-different", f.destination, old, next, trade, method, false)
		f.prove(t, ctx, order, f.project, f.destination+"-different", old, next, trade, method, false)
		f.prove(t, ctx, order, f.project, f.destination, old, next+1, trade, method, false)
		f.prove(t, ctx, order, f.project, f.destination, old, next, trade, "usdc.bep20", false)
		f.prove(t, ctx, order, f.project, f.destination, old, next, f.prior[method], method, false)
		amount := order["amount"]
		order["amount"] = "9.99"
		f.prove(t, ctx, order, f.project, f.destination, old, next, trade, method, false)
		order["amount"] = amount
		f.freezePending(t, ctx, order, trade, method, "2")
	}
}

func (f *legacyEnrollmentFixture) freezePending(t *testing.T, ctx context.Context, order map[string]any, trade, method, version string) {
	t.Helper()
	wire, err := json.Marshal(order)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.shop.EnrollLegacy(ctx, method, wire); err != nil {
		t.Fatalf("%s legacy enrollment: %v", method, err)
	}
	// The synthetic observation enters the normal settlement code after
	// authenticated creation, while there is no running delivery worker.
	hash := sha256.Sum256([]byte(trade))
	if method == "usdt.bep20" {
		txHash := "0x" + hex.EncodeToString(hash[:])
		if _, err := f.db.ExecContext(ctx, `INSERT INTO huetix_m0.inbox
          (chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
          SELECT chain_id,$2,0,token_contract,'[]','0x',recipient,recipient,payable_raw,$2,start_height+1,
            extract(epoch FROM created_at)::bigint,0,0 FROM huetix_m0.orders WHERE trade_id=$1`, trade, txHash); err != nil {
			t.Fatal(err)
		}
		worker, err := settlement.NewWorker(f.db, freezeCallback)
		if err != nil {
			t.Fatal(err)
		}
		r, err := worker.Process(ctx, settlement.Key{ChainID: 56, TxHash: txHash})
		if err != nil || r.Disposition != settlement.Booked || r.TradeID != trade || r.ProjectID != f.project {
			t.Fatalf("BSC settlement did not book its fixture order: %v", err)
		}
	} else {
		if _, err := f.db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_inbox
          (network,account_raw,tx_hash,lt,prev_lt,prev_hash,inbound_hash,tx_at,mc_seqno,shard,block_seqno,raw_amount,memo,mode,review,
           source_profile,decoder_version,original,fingerprint,method,jetton_owner_raw,jetton_master_raw,
           jetton_code_hash,jetton_verified_mc,jetton_query_id,jetton_forward_ton)
          SELECT 'ton-mainnet',w.account_raw,$2,w.last_lt+1,w.last_lt,w.last_hash,$2,o.created_at,1,'8000000000000000',1,o.payable_raw,
            convert_to(o.ton_memo,'UTF8'), CASE WHEN o.method='ton.gram' THEN $3 ELSE 'jetton_internal_transfer' END,'',
            'toncenter-v3-finalized-v1',CASE WHEN o.method='ton.gram' THEN $4 ELSE $5 END,'{}',$2,o.method,
            CASE WHEN o.method='usdt.ton' THEN o.ton_owner_raw END,o.ton_jetton_master_raw,
            CASE WHEN o.method='usdt.ton' THEN $2::bytea END,
            CASE WHEN o.method='usdt.ton' THEN 1 END,
            CASE WHEN o.method='usdt.ton' THEN 0 END,CASE WHEN o.method='usdt.ton' THEN 0 END
          FROM huetix_m0.orders o JOIN huetix_m0.ton_watch w ON w.account_raw=o.ton_receiving_account WHERE o.trade_id=$1`,
			trade, hash[:], tonsource.NativeUninit, tonsource.NativeDecoderVersion, tonsource.USDTDecoderVersion); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch w
          SET last_lt=w.last_lt+1,last_hash=$2,last_fingerprint=$2
          FROM huetix_m0.orders o WHERE o.trade_id=$1 AND w.account_raw=o.ton_receiving_account`, trade, hash[:]); err != nil {
			t.Fatal(err)
		}
		if moved, err := settlement.SettleTONNext(ctx, f.db); err != nil || !moved {
			t.Fatalf("%s settlement did not advance: %v", method, err)
		}
	}
	frozen := delivery.Message{TradeID: trade}
	err = f.db.QueryRowContext(ctx, `SELECT project_id,destination,key_ref,key_version,signed_body
      FROM huetix_m0.callback_outbox WHERE trade_id=$1`, trade).
		Scan(&frozen.ProjectID, &frozen.Destination, &frozen.KeyRef, &frozen.KeyVersion, &frozen.Body)
	if err != nil || frozen.ProjectID != f.project || frozen.Destination != f.destination || frozen.KeyVersion != version {
		t.Fatalf("%s signed pending version differs: %v", method, err)
	}
	f.pending = append(f.pending, legacyFixtureDelivery{method: method, frozen: frozen})
}

func deliverLegacyEnrollmentFixtures(t *testing.T, ctx context.Context, db *sql.DB, shops [2]*legacyEnrollmentFixture) {
	t.Helper()
	sent := make(map[string]bool)
	worker := delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: usdcProductFixtureSender(
		func(ctx context.Context, message delivery.Message) delivery.Result {
			for _, shop := range shops {
				for _, entry := range shop.pending {
					frozen := entry.frozen
					if message.TradeID != frozen.TradeID {
						continue
					}
					if sent[message.TradeID] || message.KeyVersion != frozen.KeyVersion || !bytes.Equal(message.Body, frozen.Body) {
						t.Error("legacy outbox changed or duplicated before delivery")
						return delivery.Rejected
					}
					result := shop.shop.SendLegacy(ctx, message)
					sent[message.TradeID] = result == delivery.ACK
					return result
				}
			}
			t.Error("unknown outbox invoice")
			return delivery.Rejected
		})}
	for range len(shops[0].pending) + len(shops[1].pending) {
		if worked, err := worker.Step(ctx); err != nil || !worked {
			t.Fatalf("legacy outbox was not processed: %v", err)
		}
	}
	for _, shop := range shops {
		for _, entry := range shop.pending {
			var attempts int
			err := db.QueryRowContext(ctx, `SELECT d.attempts
              FROM huetix_m0.callback_delivery d JOIN huetix_m0.callback_outbox o USING(event_id)
              WHERE o.trade_id=$1 AND d.state='delivered'`, entry.frozen.TradeID).Scan(&attempts)
			if err != nil || attempts != 1 || !sent[entry.frozen.TradeID] ||
				shop.shop.SendLegacy(ctx, entry.frozen) != delivery.ACK {
				t.Fatalf("legacy %s original or exact replay was not ACKed: %v", entry.method, err)
			}
			if err := shop.shop.ObserveLegacy(ctx, entry.method, entry.frozen); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Log("A/B BSC USDT, GRAM and TON USDT retained old signed outbox version 1 and delivered new version 2; exact replays ACKed")
}

func (f *legacyEnrollmentFixture) prove(t *testing.T, ctx context.Context, invoice map[string]any,
	project, destination string, prior, next int, trade, method string, want bool) {
	t.Helper()
	wire, err := json.Marshal(invoice)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var result int
	err = tx.QueryRowContext(ctx, f.sql, project, destination, prior, next, trade, method, string(wire)).Scan(&result)
	if (want && (err != nil || result != 1)) || (!want && !errors.Is(err, sql.ErrNoRows)) {
		t.Fatalf("alias %s got %d, err %v, expect admitted %t", method, result, err, want)
	}
}
