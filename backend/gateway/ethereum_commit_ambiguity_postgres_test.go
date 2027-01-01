//go:build linux

package gateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

// Reuse the test-only SQL connector from the BNB/TRON regressions. It performs
// a real Commit or a real Rollback, checks PostgreSQL from an independent
// session, then returns the same ErrBadConn outcome to the production consumer.
// The fixture seeds two already-verified ERC20 logs; it does not validate RPC
// evidence or use a real transfer. No gateway runtime hook is involved.
func TestEthereumSettlementCommitAmbiguityPG(t *testing.T) {
	if os.Getenv("HUETIX_ETH_PG_FIXTURE") != "loopback-only-v1" {
		t.Skip("requires disposable Ethereum PostgreSQL runner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const runtimeRole = "eth_fixture_runtime"
	dsn := func(role string) string {
		return "postgres://" + role + "@127.0.0.1:5432/huetix_ethereum_fixture?sslmode=disable"
	}
	open := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, dsn(role))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var safe bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_setting('server_version_num')='180006'
		 AND current_database()='huetix_ethereum_fixture' AND inet_server_addr()='127.0.0.1'::inet
		 AND coalesce(shobj_description(d.oid,'pg_database')='huetix-test:ethereum:isolated-v1',false)
		 AND to_regnamespace('huetix_m0') IS NULL
		 FROM pg_database d WHERE d.datname=current_database()`, role).Scan(&safe)
		if err != nil || !safe {
			t.Fatal("refusing nonvirgin or unmarked PostgreSQL", err)
		}
		return db
	}
	migrate, db := open("eth_fixture_migrate"), open(runtimeRole)
	steps := gateway.EthereumRuntimeMigrations(true, true, true, true)
	if err := database.Migrate(ctx, migrate, runtimeRole, steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn(runtimeRole))
	if err != nil {
		t.Fatal(err)
	}
	fault := &stockBNBCommitConnector{Connector: stdlib.GetConnector(*cfg)}
	subject := sql.OpenDB(fault)
	defer subject.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const dest = "https://merchant.example.org/hook"
	recipient := "0x" + strings.Repeat("a", 40)
	sender := "0x" + strings.Repeat("b", 40)
	hash := func(n int) string { return fmt.Sprintf("0x%064x", n) }
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')`, project)
	exec(`INSERT INTO huetix_m0.eth_recipients(project_id,recipient_hex,recipient_display) VALUES($1,$2,$2)`, project, recipient)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile)
	 VALUES($1,1,$2,'disposable-fixture-only',NULL),($1,2,$2,'disposable-fixture-only','epusdt-ethereum-v1')`, project, dest)
	exec(`UPDATE huetix_m0.projects SET current_eth_recipient=$2,callback_version=1,eth_callback_version=2 WHERE id=$1`, project, recipient)
	exec(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash,latest_height)
	 VALUES($1,$2,100,100,$3,100)`, ethrail.USDT, recipient, hash(100))
	store := orderstore.EthereumStore{DB: db, CheckoutOrigin: "https://pay.example.org",
		Issuance: func(m string) bool { return m == ethrail.USDT },
		Ready:    func(context.Context, *sql.Tx, string, string, time.Time) (bool, error) { return true, nil },
		Quote: func(context.Context, string) (orderstore.EthereumQuote, error) {
			return orderstore.EthereumQuote{Rate: "1", SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1", ObservedAt: time.Now().UTC()}, nil
		}}
	for i, committed := range []bool{true, false} {
		name := "committed_ack_lost"
		if !committed {
			name = "rolled_back_ack_lost"
		}
		t.Run(name, func(t *testing.T) {
			order, created, err := store.CreateAuthorized(ctx, project, ethrail.USDT, orderstore.Intent{ExternalOrderID: name, PriceUSD: "0.10"}, func(context.Context, *sql.Tx, string) error { return nil })
			if err != nil || !created || order.TradeID == "" {
				t.Fatal("create fixture", created, err)
			}
			txID := hash(700 + i)
			eventID := ethrail.Network + ":" + txID + ":erc20_log:2"
			exec(`INSERT INTO huetix_m0.eth_inbox(network,tx_id,event_kind,event_index,method,contract,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,log_index)
			VALUES($1,$2,'erc20_log',2,$3,$4,$5,$6,$7,101,$8,$9,1,9)`, ethrail.Network, txID, ethrail.USDT, ethrail.USDTContract, sender, recipient, order.Raw, order.CreatedAt.Unix(), hash(101))
			check := func(paid bool) ([]byte, error) {
				var state string
				var disp, ef, out int
				var body []byte
				err := db.QueryRowContext(ctx, `SELECT status,
				(SELECT count(*) FROM huetix_m0.eth_dispositions WHERE trade_id=$1 AND project_id=$2 AND paid_event_id=$3 AND tx_id=$4 AND event_index=2 AND disposition='booked'),
				(SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1 AND project_id=$2 AND event_id=$3 AND eth_raw::text=$5),
				(SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND project_id=$2 AND event_id=$3),
				(SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND project_id=$2 AND event_id=$3)
				FROM huetix_m0.orders WHERE trade_id=$1 AND project_id=$2`, order.TradeID, project, eventID, txID, order.Raw).Scan(&state, &disp, &ef, &out, &body)
				w, n := "waiting", 0
				if paid {
					w, n = "paid", 1
				}
				if err != nil || state != w || disp != n || ef != n || out != n || (paid != (len(body) > 0)) {
					return nil, fmt.Errorf("state=%s disposition/effect/outbox=%d/%d/%d body bytes=%d: %v", state, disp, ef, out, len(body), err)
				}
				return body, nil
			}
			var before []byte
			var worked bool
			var runErr error
			fault.run(t, "INSERT INTO huetix_m0.eth_dispositions", committed, func() error {
				var checkErr error
				before, checkErr = check(committed)
				return checkErr
			}, func() { worked, runErr = settlement.SettleEthereumNext(ctx, subject) })
			if committed {
				if !worked || runErr != nil {
					t.Fatal("committed state did not recover", worked, runErr)
				}
			} else {
				if worked || !errors.Is(runErr, settlement.ErrUnknownCommit) {
					t.Fatal("rollback reported success", worked, runErr)
				}
				// Neither the original read-back nor its error retries the write.
				// A later consumer explicitly retries the durable pending event.
				if worked, err := settlement.SettleEthereumNext(ctx, db); !worked || err != nil {
					t.Fatal("retry on fresh session", worked, err)
				}
			}
			saved, err := check(true)
			if err != nil || committed && !bytes.Equal(before, saved) {
				t.Fatal("unconfirmed outcome changed frozen callback", err)
			}
			if worked, err := settlement.SettleEthereumNext(ctx, db); worked || err != nil {
				t.Fatal("replayed event re-entered settlement", worked, err)
			}
			again, err := check(true)
			if err != nil || !bytes.Equal(saved, again) {
				t.Fatal("replay changed frozen callback", err)
			}
		})
	}
	var paid, effects, outbox int
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE eth_typed AND status='paid'),
	 (SELECT count(*) FROM huetix_m0.payment_effects),
	 (SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&paid, &effects, &outbox)
	if err != nil || paid != 2 || effects != 2 || outbox != 2 {
		t.Fatalf("final Paid/effect/outbox=%d/%d/%d: %v", paid, effects, outbox, err)
	}
}
