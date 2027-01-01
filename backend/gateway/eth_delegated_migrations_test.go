package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
)

func TestEthereumDelegatedMigrationPrefix(t *testing.T) {
	old := EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	off := EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, false)
	next := EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if len(old) != 16 || len(next) != 17 || !reflect.DeepEqual(old, off) || !reflect.DeepEqual(old, next[:16]) {
		t.Fatal("schema 17 must append after byte-for-byte unchanged schema 16")
	}
	for _, flags := range [][6]bool{
		{false, true, true, true, true, true}, {true, false, true, true, true, true},
		{true, true, false, true, true, true}, {true, true, true, false, true, true},
		{true, true, true, true, false, true}, {true, true, true, true, true, false},
	} {
		if EthereumDelegatedRuntimeMigrations(flags[0], flags[1], flags[2], flags[3], flags[4], flags[5], true) != nil {
			t.Fatal("delegated schema requires complete previous profile", flags)
		}
	}
}

func TestEthereumDelegatedPopulatedUpgradePG(t *testing.T) {
	testEthereumDelegatedPopulatedUpgradePG(t, false, false)
}

func TestEthereumDelegatedGoProofQueuePG(t *testing.T) {
	testEthereumDelegatedPopulatedUpgradePG(t, true, false)
}

func TestEthereumDelegatedAtomicSettlementPG(t *testing.T) {
	testEthereumDelegatedPopulatedUpgradePG(t, true, true)
}

func testEthereumDelegatedPopulatedUpgradePG(t *testing.T, withGoQueue, withSettlement bool) {
	ctx, m, db := ethereumFixturePG(t)
	const role = "eth_fixture_runtime"
	old := EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	next := EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if e := database.Migrate(ctx, m, role, old); e != nil {
		t.Fatal("schema 16", e)
	}
	run := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(q, e)
		}
	}
	reject := func(q, code string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("expected PG error %s, got %v", code, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	runtime := &ethRuntime{db: db, cfg: EthereumRuntimeConfig{Schema: true, USDC: true, Native: true, NativeIssuance: true},
		nativeSource: &nativeBoundariesSource{head: nativeBoundaryHead(now), plain: true}, epoch: "fixture-7702-schema",
		quoteNative: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "2000", SourceVersion: ethrail.NativeQuote, ObservedAt: now}, nil
		}}
	setupNativeBoundaryProject(t, ctx, db, runtime)
	if _, err := runtime.scanNativeOnce(ctx); err != nil {
		t.Fatal(err)
	}
	store := runtime.store("https://checkout.example.test")
	auth := func(context.Context, *sql.Tx, string) error { return nil }
	makeOrder := func(id string) orderstore.EthereumInvoice {
		t.Helper()
		v, created, err := store.CreateAuthorized(ctx, nativeBoundaryProject, ethrail.Native, orderstore.Intent{ExternalOrderID: id, PriceUSD: "0.10"}, auth)
		if err != nil || !created {
			t.Fatal("ordinary stock create", created, err)
		}
		return v
	}
	paid, waiting := makeOrder("native-before-paid"), makeOrder("native-before-waiting")
	oldTx, oldBlock, sender := ethFixtureHash(2011), ethFixtureHash(201), "0x"+strings.Repeat("a", 40)
	nativeInsert := `INSERT INTO huetix_m0.eth_native_inbox(tx_id,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,tx_type,gas_limit,gas_used,disposition,reason)
 VALUES($1,$2,$3,$4::text::numeric,201,$5,$6,0,2,21000,21000,'verified','')`
	run(db, nativeInsert, oldTx, sender, nativeBoundaryAddress, paid.Raw, paid.CreatedAt.Unix(), oldBlock)
	if done, err := settlement.SettleEthereumNativeNext(ctx, db); err != nil || !done {
		t.Fatal("ordinary native before upgrade", done, err)
	}

	snapshot := func(schema17 bool) []string {
		t.Helper()
		orderExpr, effectExpr := "to_jsonb(o)", "to_jsonb(o)"
		if schema17 {
			orderExpr += " - ARRAY['eth_delegated_enrollment_id','eth_legacy_watch_method']"
			effectExpr += " - 'eth_delegated_tx_id'"
		}
		var out []string
		for _, q := range []string{
			"SELECT jsonb_agg(" + orderExpr + " ORDER BY trade_id)::text FROM huetix_m0.orders o",
			"SELECT jsonb_agg(" + effectExpr + " ORDER BY trade_id)::text FROM huetix_m0.payment_effects o",
			"SELECT jsonb_agg(to_jsonb(o) ORDER BY trade_id)::text FROM huetix_m0.callback_outbox o",
			"SELECT jsonb_agg(to_jsonb(o) ORDER BY trade_id)::text FROM huetix_m0.eth_amount_reservations o",
			"SELECT jsonb_agg(to_jsonb(o) ORDER BY recipient_hex)::text FROM huetix_m0.eth_scan_watch o",
		} {
			var v string
			if err := db.QueryRowContext(ctx, q).Scan(&v); err != nil {
				t.Fatal(q, err)
			}
			out = append(out, v)
		}
		return out
	}
	before := snapshot(false)
	broken := append([]database.Step(nil), next...)
	broken[16].DDL += "; SELECT 1/0;"
	if err := database.Migrate(ctx, m, role, broken); err == nil {
		t.Fatal("injected fault did not roll back")
	}
	if err := database.CheckRuntime(ctx, db, old); err != nil || !reflect.DeepEqual(before, snapshot(false)) {
		t.Fatal("stock schema16 not preserved on failed migration", err)
	}
	for range 2 {
		if err := database.Migrate(ctx, m, role, next); err != nil {
			t.Fatal("16→17 or replay", err)
		}
	}
	if err := database.CheckRuntime(ctx, db, next); err != nil || !reflect.DeepEqual(before, snapshot(true)) {
		t.Fatal("successful append modified old data", err)
	}
	if err := database.CheckRuntime(ctx, db, old); err == nil {
		t.Fatal("old runtime must reject new schema version")
	}
	var oldMarked int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.orders WHERE eth_delegated_enrollment_id IS NOT NULL`).Scan(&oldMarked); err != nil || oldMarked != 0 {
		t.Fatal("old order reclassified", oldMarked, err)
	}

	const enrollment = "fixture-delegated"
	code := "0xef0100" + strings.Repeat("d", 40)
	run(db, `INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code) VALUES($1,$2,$3,$4)`, enrollment, nativeBoundaryProject, nativeBoundaryAddress, code)
	run(db, `INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time) VALUES($1,150,150,$2,$3)`, enrollment, ethFixtureHash(150), now.Add(-5*time.Minute).Unix())
	sidecar := `INSERT INTO huetix_m0.eth_delegated_order(trade_id,project_id,recipient_hex,raw,enrollment_id)
 SELECT trade_id,project_id,eth_recipient_hex,payable_raw,$2 FROM huetix_m0.orders WHERE trade_id=$1`
	reject(sidecar, "23503", waiting.TradeID, enrollment)
	reject(`UPDATE huetix_m0.orders SET eth_delegated_enrollment_id=$2 WHERE trade_id=$1`, "42501", waiting.TradeID, enrollment)

	clone := `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
 quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,eth_recipient_hex,
 eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile,eth_delegated_enrollment_id)
 SELECT $2,project_id,$2,method,payable_raw,price_usd,amount_policy,quote_source_version,quote_observed_at,payment_url,callback_version,
 created_at,expires_at,'waiting',eth_recipient_hex,eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,
 eth_callback_profile,$3 FROM huetix_m0.orders WHERE trade_id=$1`
	const delegatedTrade = "delegated-test-only"
	reject(clone, "23503", waiting.TradeID, delegatedTrade, enrollment)
	atomic := func(fn func(*sql.Tx)) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		fn(tx)
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	txRun := func(tx *sql.Tx, q string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	atomic(func(tx *sql.Tx) {
		txRun(tx, clone, waiting.TradeID, delegatedTrade, enrollment)
		txRun(tx, sidecar, delegatedTrade, enrollment)
	})
	canonical := ethFixtureHash(2021)
	fact := `INSERT INTO huetix_m0.eth_delegated_fact(tx_id,enrollment_id,trade_id,project_id,sender,recipient_hex,raw,block_number,
 block_time,block_hash,tx_index,tx_type,gas_limit,finalized_height,finalized_hash,finalized_time)
 SELECT $1,enrollment_id,trade_id,project_id,$2,recipient_hex,raw,201,$3,$4,2,2,30000,202,$5,$3::bigint+12
 FROM huetix_m0.eth_delegated_order WHERE trade_id=$6`
	factArgs := []any{canonical, sender, waiting.CreatedAt.Unix(), oldBlock, ethFixtureHash(202), delegatedTrade}
	if withGoQueue {
		q := ethdelegated.PGProofQueue{DB: db}
		putDue := func(txID string) {
			t.Helper()
			atomic(func(tx *sql.Tx) {
				txRun(tx, fact, txID, sender, waiting.CreatedAt.Unix(), oldBlock, ethFixtureHash(202), delegatedTrade)
				txRun(tx, "INSERT INTO huetix_m0.eth_delegated_job(tx_id) VALUES($1)", txID)
			})
		}
		claim := func(want string) ethdelegated.Claim {
			t.Helper()
			got, hired, err := q.Claim(ctx, 45*time.Second)
			if err != nil || !hired || got.Tx.TxHash != want || got.Tx.Raw != waiting.Raw ||
				got.Tx.To != nativeBoundaryAddress || got.PinnedCode != code || got.ObservedFinal.Hash != ethFixtureHash(202) || got.LeaseEpoch != 1 || got.Attempts != 1 {
				t.Fatalf("unexpected exact leased candidate: %+v,%t,%v", got, hired, err)
			}
			return got
		}
		first, second, third := ethFixtureHash(2022), ethFixtureHash(2023), ethFixtureHash(2024)
		putDue(first)
		jobA := claim(first)
		retry := ethdelegated.Completion{Outcome: ethdelegated.Retry, RetryAt: now.Add(5 * time.Minute), Category: "evidence_unavailable", SourceGeneration: "fixture-source"}
		if ok, e := q.Complete(ctx, jobA, retry); !ok || e != nil {
			t.Fatalf("failed to persist retry: %t %v", ok, e)
		}
		putDue(second)
		jobB := claim(second)
		w, ok := new(big.Int).SetString(waiting.Raw, 10)
		if !ok {
			t.Fatal("invalid exact fixture units")
		}
		after := new(big.Int).Add(w, big.NewInt(10)).String()
		okProof := ethdelegated.Completion{Outcome: ethdelegated.Positive, SourceGeneration: "fixture-source", Proof: &ethnative.DelegatedNetCredit{PreWei: "10", PostWei: after, GasUsed: 27000}}
		if ok, e := q.Complete(ctx, jobA, okProof); ok || e != nil {
			t.Fatalf("old retry lease must not commit: %t %v", ok, e)
		}
		stale := jobB
		stale.LeaseEpoch++
		if ok, e := q.Complete(ctx, stale, okProof); ok || e != nil {
			t.Fatalf("wrong lease epoch must not commit: %t %v", ok, e)
		}
		wrongReceiver := jobB
		wrongReceiver.Tx.To = "0x" + strings.Repeat("b", 40)
		if ok, e := q.Complete(ctx, wrongReceiver, okProof); ok || e != nil {
			t.Fatalf("proof bound to the wrong receiver must not commit: %t %v", ok, e)
		}
		wrongFinal := jobB
		wrongFinal.ObservedFinal.Hash = ethFixtureHash(909)
		if ok, e := q.Complete(ctx, wrongFinal, okProof); ok || e != nil {
			t.Fatalf("proof bound to the wrong finalized anchor must not commit: %t %v", ok, e)
		}
		if ok, e := q.Complete(ctx, jobB, okProof); !ok || e != nil {
			t.Fatalf("exact proof commit: %t %v", ok, e)
		}
		if ok, e := q.Complete(ctx, jobB, okProof); ok || e != nil {
			t.Fatalf("duplicate proof result must not commit: %t %v", ok, e)
		}
		putDue(third)
		jobC := claim(third)
		if ok, e := q.Complete(ctx, jobC, ethdelegated.Completion{Outcome: ethdelegated.Reverted, SourceGeneration: "fixture-source"}); !ok || e != nil {
			t.Fatalf("canonical revert persistence: %t %v", ok, e)
		}
		var statuses, proofs int
		if e := db.QueryRowContext(ctx, `SELECT
		  (SELECT count(*) FROM huetix_m0.eth_delegated_job WHERE
		  (tx_id=$1 AND state='due' AND last_error='evidence_unavailable') OR
		  (tx_id=$2 AND state='positive' AND last_error='') OR
		  (tx_id=$3 AND state='negative' AND last_error='reverted')),
		  (SELECT count(*) FROM huetix_m0.eth_delegated_positive WHERE tx_id=$2 AND pre_wei=10 AND post_wei=$4::text::numeric AND gas_used=27000)`,
			first, second, third, after).Scan(&statuses, &proofs); e != nil || statuses != 3 || proofs != 1 {
			t.Fatalf("wrong retry/positive/negative proof storage: %d %d %v", statuses, proofs, e)
		}
		t.Log("Go stock PG proof queue: deferred retry does not block another claim, stale and duplicate leases cannot write, exact immutable positive and reverted terminal negative persisted")
		if withSettlement {
			if ok, e := settlement.SettleEthereumDelegatedNext(ctx, db); !ok || e != nil {
				t.Fatalf("delegated atomic settlement: %t %v", ok, e)
			}
			eid := ethrail.Network + ":" + second + ":native_transfer"
			var delegatedStatus, plainStatus, persistedStatus, body string
			var delegatedEffect, depositOutbox int
			if e := db.QueryRowContext(ctx, `SELECT
 (SELECT status FROM huetix_m0.orders WHERE trade_id=$1),
 (SELECT status FROM huetix_m0.orders WHERE trade_id=$2),
 (SELECT disposition FROM huetix_m0.eth_delegated_disposition WHERE tx_id=$3),
 (SELECT count(*) FROM huetix_m0.payment_effects WHERE eth_delegated_tx_id=$3 AND event_id=$4 AND trade_id=$1),
 (SELECT count(*) FROM huetix_m0.callback_outbox WHERE event_id=$4 AND trade_id=$1),
 (SELECT convert_from(signed_body,'UTF8') FROM huetix_m0.callback_outbox WHERE event_id=$4)`,
				delegatedTrade, waiting.TradeID, second, eid).Scan(&delegatedStatus, &plainStatus, &persistedStatus, &delegatedEffect, &depositOutbox, &body); e != nil ||
				delegatedStatus != "paid" || plainStatus != "waiting" || persistedStatus != "booked" || delegatedEffect != 1 || depositOutbox != 1 {
				t.Fatalf("delegated/legacy outcomes: %s %s %s %d %d %v", delegatedStatus, plainStatus, persistedStatus, delegatedEffect, depositOutbox, e)
			}
			j := json.NewDecoder(strings.NewReader(body))
			j.UseNumber()
			var fields map[string]any
			if e := j.Decode(&fields); e != nil || fields["event_id"] != eid || fields["trade_id"] != delegatedTrade || fields["actual_amount_raw"] != waiting.Raw || fields["project_id"] != nativeBoundaryProject || !merchanttest.VerifyFlatSignature(fields, "fixture-eth-merchant-secret", fields["signature"]) {
				t.Fatal("byte-frozen signed callback not exact", e)
			}
			putDue(ethFixtureHash(2025))
			againJob := claim(ethFixtureHash(2025))
			if ok, e := q.Complete(ctx, againJob, okProof); !ok || e != nil {
				t.Fatalf("second proof setup: %t %v", ok, e)
			}
			if ok, e := settlement.SettleEthereumDelegatedNext(ctx, db); !ok || e != nil {
				t.Fatalf("duplicate-order finalize: %t %v", ok, e)
			}
			if ok, e := settlement.SettleEthereumDelegatedNext(ctx, db); ok || e != nil {
				t.Fatalf("replayed delegated settlement: %t %v", ok, e)
			}
			var duplicate string
			var effects int
			if e := db.QueryRowContext(ctx, `SELECT (SELECT disposition FROM huetix_m0.eth_delegated_disposition WHERE tx_id=$1),
 (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$2)`, ethFixtureHash(2025), delegatedTrade).Scan(&duplicate, &effects); e != nil || duplicate != "already_paid" || effects != 1 {
				t.Fatalf("duplicate order credit: %s %d %v", duplicate, effects, e)
			}
			t.Log("Go delegated atomic settlement: valid exact proof paid one tagged invoice and froze signed native callback; legacy Waiting unchanged and another proof did not double credit")
			return
		}
	}
	reject(fact, "23503", factArgs...) // no matching job in the transaction
	atomic(func(tx *sql.Tx) {
		txRun(tx, fact, factArgs...)
		txRun(tx, `INSERT INTO huetix_m0.eth_delegated_job(tx_id) VALUES($1)`, canonical)
	})
	reject(`UPDATE huetix_m0.eth_delegated_watch SET cursor_height=149 WHERE enrollment_id=$1`, "23514", enrollment)
	reject(`UPDATE huetix_m0.eth_delegated_job SET state='positive' WHERE tx_id=$1`, "23514", canonical)
	run(db, `UPDATE huetix_m0.eth_delegated_job SET state='leased',attempts=1,lease_epoch=1,lease_until=clock_timestamp()+interval '45 seconds' WHERE tx_id=$1`, canonical)
	reject(`UPDATE huetix_m0.eth_delegated_job SET state='positive',lease_until=NULL WHERE tx_id=$1`, "23514", canonical) // no proof
	proof := `INSERT INTO huetix_m0.eth_delegated_positive(tx_id,trade_id,project_id,recipient_hex,raw,pinned_code,pre_wei,post_wei,gas_used,source_generation)
 SELECT tx_id,trade_id,project_id,recipient_hex,raw,$2,10,10+raw+$3::bigint,27000,'fixture-source' FROM huetix_m0.eth_delegated_fact WHERE tx_id=$1`
	reject(proof, "23514", canonical, code, 1)
	reject(proof, "23514", canonical, "0xef0100"+strings.Repeat("e", 40), 0)
	atomic(func(tx *sql.Tx) {
		txRun(tx, `UPDATE huetix_m0.eth_delegated_job SET state='positive',lease_until=NULL WHERE tx_id=$1 AND lease_epoch=1`, canonical)
		txRun(tx, proof, canonical, code, 0)
	})
	event := ethrail.Network + ":" + canonical + ":native_transfer"
	run(db, nativeInsert, canonical, sender, nativeBoundaryAddress, waiting.Raw, waiting.CreatedAt.Unix(), oldBlock)
	reject(`INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_native_tx_id,eth_native_recipient,eth_native_raw)
 SELECT $1,project_id,trade_id,$2,recipient_hex,raw FROM huetix_m0.eth_delegated_order WHERE trade_id=$3`, "23514", event, canonical, delegatedTrade)
	effect := `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_delegated_tx_id) VALUES($1,$2,$3,$4)`
	reject(effect, "23503", event, nativeBoundaryProject, waiting.TradeID, canonical)
	run(db, effect, event, nativeBoundaryProject, delegatedTrade, canonical)
	reject(effect, "23505", event, nativeBoundaryProject, delegatedTrade, canonical)
	t.Log("schema 16→17 rollback/replay, original Paid + Waiting, frozen signed bytes and cursor unchanged; order/fact/job/proof identity, ordinary-lane guard and once-only delegated effect verified on restricted stock role")
}
