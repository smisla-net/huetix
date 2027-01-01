//go:build linux

package gateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
)

type delegatedTestProject struct{ id, recipient, watch, dest, key string }
type delegatedTestOrder struct {
	delegatedTestProject
	trade, raw string
}

func TestEthereumDelegatedConcurrentSettlementCommitPG(t *testing.T) {
	if os.Getenv("HUETIX_ETH_PG_FIXTURE") != "loopback-only-v1" {
		t.Skip("requires disposable Ethereum PostgreSQL runner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const role = "eth_fixture_runtime"
	dsn := func(role string) string {
		return "postgres://" + role + "@127.0.0.1:5432/huetix_ethereum_fixture?sslmode=disable"
	}
	open := func(name string) *sql.DB {
		t.Helper()
		conn, err := database.Open(ctx, dsn(name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		var isolated bool
		if err = conn.QueryRowContext(ctx, `SELECT current_user=$1 AND current_setting('server_version_num')='180006'
		 AND current_database()='huetix_ethereum_fixture' AND inet_server_addr()='127.0.0.1'::inet
		 AND coalesce(shobj_description(d.oid,'pg_database')='huetix-test:ethereum:isolated-v1',false)
		 AND to_regnamespace('huetix_m0') IS NULL FROM pg_database d WHERE d.datname=current_database()`, name).Scan(&isolated); err != nil || !isolated {
			t.Fatal("refusing nonvirgin or unmarked PostgreSQL", err)
		}
		return conn
	}
	migrator, db := open("eth_fixture_migrate"), open(role)
	steps := gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if err := database.Migrate(ctx, migrator, role, steps); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn(role))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	hash := func(n int) string { return fmt.Sprintf("0x%064x", n) }
	sqlExec := func(t *testing.T, q interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}, stmt string, args ...any) {
		t.Helper()
		if _, err := q.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	pin := "0xef0100" + strings.Repeat("d", 40)
	makeProject := func(name string) delegatedTestProject {
		t.Helper()
		p := delegatedTestProject{"prj_" + strings.Repeat(name, 32), "0x" + strings.Repeat(name, 40), "test-watch-" + name, "https://merchant.example.org/" + name, "isolated-test-only-key-" + name}
		sqlExec(t, db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')`, p.id)
		sqlExec(t, db, `INSERT INTO huetix_m0.eth_recipients(project_id,recipient_hex,recipient_display) VALUES($1,$2,$2)`, p.id, p.recipient)
		sqlExec(t, db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile) VALUES($1,2,$2,$3,'epusdt-ethereum-v1')`, p.id, p.dest, p.key)
		// On schema 17 an order still references the shared watch parent.
		sqlExec(t, db, `INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash)
		 VALUES('ethereum.eth',$1,100,100,$2)`, p.recipient, hash(100))
		sqlExec(t, db, `INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code) VALUES($1,$2,$3,$4)`, p.watch, p.id, p.recipient, pin)
		sqlExec(t, db, `INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time) VALUES($1,100,100,$2,$3)`, p.watch, hash(100), now.Unix()-12)
		return p
	}
	withTx := func(t *testing.T, fn func(*sql.Tx)) {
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
	// Schema17 constraints remain on. Only creation/chain provenance are
	// fixtures: this draft has no mounted delegated Create/discovery path.
	newOrder := func(t *testing.T, p delegatedTestProject, trade, usd, amount, raw string) delegatedTestOrder {
		t.Helper()
		withTx(t, func(tx *sql.Tx) {
			sqlExec(t, tx, `INSERT INTO huetix_m0.orders(
			 trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,quote_observed_at,
			 payment_url,callback_version,created_at,expires_at,status,eth_recipient_hex,eth_recipient_display,eth_start_height,
			 eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile,eth_delegated_enrollment_id)
			 VALUES($1,$2,$1,'ethereum.eth',$3::numeric,$4::numeric,'ethereum-native-micro-allocation-v1','kraken-spot-eth-usd-eth-v1',$5::timestamptz,
			 'https://pay.example.org/',2,$5::timestamptz,$5::timestamptz+interval '1200 seconds','waiting',$6,$6,100,2000,$7::numeric,0,$7::numeric,'epusdt-ethereum-v1',$8)`,
				trade, p.id, raw, usd, now, p.recipient, amount, p.watch)
			sqlExec(t, tx, `INSERT INTO huetix_m0.eth_delegated_order(trade_id,project_id,recipient_hex,raw,enrollment_id)
			 VALUES($1,$2,$3,$4::numeric,$5)`, trade, p.id, p.recipient, raw, p.watch)
		})
		return delegatedTestOrder{p, trade, raw}
	}
	prove := func(t *testing.T, o delegatedTestOrder, n int) string {
		t.Helper()
		txID := hash(n)
		withTx(t, func(tx *sql.Tx) {
			sqlExec(t, tx, `INSERT INTO huetix_m0.eth_delegated_fact (tx_id,enrollment_id,trade_id,project_id,sender,recipient_hex,raw,
			 block_number,block_time,block_hash,tx_index,tx_type,gas_limit,finalized_height,finalized_hash,finalized_time)
			 VALUES($1,$2,$3,$4,$5,$6,$7::numeric,101,$8::bigint,$9,$10,2,30000,102,$11,$8::bigint+12)`,
				txID, o.watch, o.trade, o.id, "0x"+strings.Repeat("c", 40), o.recipient, o.raw, now.Unix(), hash(101), n, hash(102))
			sqlExec(t, tx, `INSERT INTO huetix_m0.eth_delegated_job(tx_id) VALUES($1)`, txID)
		})
		q := ethdelegated.PGProofQueue{DB: db}
		claim, found, err := q.Claim(ctx, 45*time.Second)
		if err != nil || !found || claim.Tx.TxHash != txID {
			t.Fatal("wrong proof job", found, err)
		}
		raw, ok := new(big.Int).SetString(o.raw, 10)
		if !ok {
			t.Fatal("invalid fixture raw")
		}
		proof := ethnative.DelegatedNetCredit{PreWei: "10", PostWei: new(big.Int).Add(raw, big.NewInt(10)).String(), GasUsed: 27000}
		if found, err = q.Complete(ctx, claim, ethdelegated.Completion{Outcome: ethdelegated.Positive, Proof: &proof, SourceGeneration: "fixture"}); err != nil || !found {
			t.Fatal("proof not committed", found, err)
		}
		return txID
	}
	checkResult := func(o delegatedTestOrder, txID string, paid bool) ([]byte, error) {
		want := "waiting"
		count := 0
		if paid {
			want, count = "paid", 1
		}
		eventID := ethrail.Network + ":" + txID + ":native_transfer"
		var state, destination string
		var disp, effects, outbox int
		var body []byte
		err := db.QueryRowContext(ctx, `SELECT o.status,
		 (SELECT count(*) FROM huetix_m0.eth_delegated_disposition d WHERE d.tx_id=$3 AND d.project_id=o.project_id AND d.trade_id=o.trade_id AND d.disposition='booked' AND d.paid_event_id=$4),
		 (SELECT count(*) FROM huetix_m0.payment_effects e WHERE e.trade_id=o.trade_id AND e.project_id=o.project_id AND e.event_id=$4 AND e.eth_delegated_tx_id=$3),
		 (SELECT count(*) FROM huetix_m0.callback_outbox b WHERE b.trade_id=o.trade_id AND b.project_id=o.project_id AND b.event_id=$4),
		 coalesce((SELECT destination FROM huetix_m0.callback_outbox b WHERE b.trade_id=o.trade_id),''),
		 (SELECT signed_body FROM huetix_m0.callback_outbox b WHERE b.trade_id=o.trade_id)
		 FROM huetix_m0.orders o WHERE o.trade_id=$1 AND o.project_id=$2`, o.trade, o.id, txID, eventID).Scan(&state, &disp, &effects, &outbox, &destination, &body)
		if err != nil || state != want || disp != count || effects != count || outbox != count || (len(body) != 0) != paid {
			return nil, fmt.Errorf("expected %s: state=%s disposition/effect/outbox=%d/%d/%d bytes=%d: %v", want, state, disp, effects, outbox, len(body), err)
		}
		if paid {
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			var fields map[string]any
			if err = dec.Decode(&fields); err != nil || destination != o.dest || fields["project_id"] != o.id ||
				fields["trade_id"] != o.trade || fields["token"] != o.recipient || fields["actual_amount_raw"] != o.raw ||
				fields["event_id"] != eventID || fields["tx_hash"] != txID || fields["trade_type"] != ethrail.Native ||
				!merchanttest.VerifyFlatSignature(fields, o.key, fields["signature"]) {
				return nil, fmt.Errorf("incorrect frozen signed native payload: %v", err)
			}
		}
		return body, nil
	}

	a, b := makeProject("a"), makeProject("b")
	inA := newOrder(t, a, "fixture-race-a", "0.10", "0.000050", "50000000000000")
	controlB := newOrder(t, b, "fixture-control-b", "0.10", "0.000050", inA.raw)
	raceTx := prove(t, inA, 501)
	const workers = 5
	raceCfg := cfg.Copy()
	raceCfg.RuntimeParams["application_name"] = "eth-delegated-concurrent-settlement"
	pool := stdlib.OpenDB(*raceCfg)
	defer pool.Close()
	pool.SetMaxOpenConns(workers)
	gate, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	var locked string
	if err = gate.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, a.id).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	type result struct {
		did bool
		err error
	}
	results := make(chan result, workers)
	for range workers {
		go func() {
			did, err := settlement.SettleEthereumDelegatedNext(ctx, pool)
			results <- result{did, err}
		}()
	}
	// Require every consumer to have reached the actual project lock with the
	// same candidate picked. A loose goroutine race could run sequentially.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
		 WHERE application_name='eth-delegated-concurrent-settlement' AND state='active'
		 AND wait_event_type='Lock' AND query LIKE 'SELECT id FROM huetix_m0.projects%FOR UPDATE'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == workers {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d workers reached the real project lock", waiting, workers)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err = gate.Rollback(); err != nil {
		t.Fatal(err)
	}
	total := 0
	for range workers {
		r := <-results
		if r.err != nil {
			t.Fatal("concurrent settlement", r.err)
		}
		if r.did {
			total++
		}
	}
	if total != 1 {
		t.Fatalf("settled %d times", total)
	}
	raceBody, err := checkResult(inA, raceTx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = checkResult(controlB, raceTx, false); err != nil {
		t.Fatal("equal-amount B control", err)
	}
	t.Log("five concurrent workers had the same positive proof; one A effect and signed outbox, identical B invoice remained unpaid")

	fault := &stockBNBCommitConnector{Connector: stdlib.GetConnector(*cfg)}
	subject := sql.OpenDB(fault)
	defer subject.Close()
	for _, tc := range []struct {
		name, amount, raw, usd string
		p                      delegatedTestProject
		tx                     int
		committed              bool
	}{
		{"committed_ack_lost", "0.000060", "60000000000000", "0.12", a, 502, true},
		{"rolled_back_ack_lost", "0.000070", "70000000000000", "0.14", b, 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOrder(t, tc.p, "fixture-"+tc.name, tc.usd, tc.amount, tc.raw)
			txID := prove(t, o, tc.tx)
			var before []byte
			var did bool
			var runErr error
			fault.run(t, "INSERT INTO huetix_m0.eth_delegated_disposition", tc.committed, func() error {
				var err error
				before, err = checkResult(o, txID, tc.committed)
				return err
			}, func() { did, runErr = settlement.SettleEthereumDelegatedNext(ctx, subject) })
			if tc.committed {
				if !did || runErr != nil {
					t.Fatal("committed proof must resolve on independent readback", did, runErr)
				}
			} else {
				if did || !errors.Is(runErr, settlement.ErrUnknownCommit) {
					t.Fatal("rolled-back proof must never be reported Paid", did, runErr)
				}
				if did, err := settlement.SettleEthereumDelegatedNext(ctx, db); !did || err != nil {
					t.Fatal("new worker failed to settle the retained proof", did, err)
				}
			}
			saved, err := checkResult(o, txID, true)
			if err != nil || tc.committed && !bytes.Equal(before, saved) {
				t.Fatal("readback changed the committed invoice/callback", err)
			}
			if did, err := settlement.SettleEthereumDelegatedNext(ctx, db); did || err != nil {
				t.Fatal("replayed proof did more work", did, err)
			}
			if again, err := checkResult(o, txID, true); err != nil || !bytes.Equal(saved, again) {
				t.Fatal("replay changed signed outbox", err)
			}
		})
	}
	if _, err = checkResult(controlB, raceTx, false); err != nil {
		t.Fatal("equal-amount B control after both recovered commits", err)
	}
	if saved, err := checkResult(inA, raceTx, true); err != nil || !bytes.Equal(raceBody, saved) {
		t.Fatal("unrelated recovery rewrote the original signed A outbox", err)
	}
	var paid, effects, outbox int
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE status='paid'),
	 (SELECT count(*) FROM huetix_m0.payment_effects),(SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&paid, &effects, &outbox)
	if err != nil || paid != 3 || effects != 3 || outbox != 3 {
		t.Fatalf("Paid/effects/outbox=%d/%d/%d: %v", paid, effects, outbox, err)
	}
}
