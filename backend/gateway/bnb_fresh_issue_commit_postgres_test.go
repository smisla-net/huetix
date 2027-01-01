package gateway_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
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
)

const labBNBFreshInvoiceDDL = `
CREATE TABLE bnb_fresh_cas_lab.issue_intents (
	trade text PRIMARY KEY,
	project text NOT NULL,
	recipient text NOT NULL,
	epoch bigint NOT NULL,
	source text NOT NULL,
	original_height bigint NOT NULL,
	original_hash text NOT NULL,
	original_time bigint NOT NULL,
	first_height bigint NOT NULL CHECK (first_height=original_height+1),
	amount text NOT NULL CHECK (amount ~ '^[1-9][0-9]*$'),
	created bigint NOT NULL,
	expiry bigint NOT NULL CHECK (expiry>created AND original_time<=created),
	FOREIGN KEY(project,recipient) REFERENCES bnb_fresh_cas_lab.enrollment(project,recipient),
	UNIQUE(trade,project,recipient,amount,expiry)
);
CREATE TABLE bnb_fresh_cas_lab.invoice_reservations (
	trade text UNIQUE NOT NULL,
	project text NOT NULL,
	recipient text NOT NULL,
	amount text NOT NULL,
	expiry bigint NOT NULL,
	PRIMARY KEY(project,recipient,amount),
	FOREIGN KEY(trade,project,recipient,amount,expiry) REFERENCES bnb_fresh_cas_lab.issue_intents(trade,project,recipient,amount,expiry)
);
GRANT SELECT,INSERT ON bnb_fresh_cas_lab.issue_intents,bnb_fresh_cas_lab.invoice_reservations TO bnb_ordinary_runtime;
GRANT INSERT ON bnb_fresh_cas_lab.enrollment,bnb_fresh_cas_lab.prefix TO bnb_ordinary_runtime;
`

// Model a first enrollment and first obligation for a fresh lane. The marked
// lab DDL and its permissive test grants never belong in the app ledger.
func TestBNBFreshLabAtomicIssueLostCommitAckPostgres(t *testing.T) {
	runStockBNBOrdinaryFixture(t, false, false, func(t *testing.T, ctx context.Context, db, merchant *sql.DB, c *runtimeClient, _ *joinNativeChain, pilot, control bnbJoinProject) {
		const dsn = "host=%s port=5432 user=%s dbname=huetix_bnb_ordinary sslmode=disable"
		address := os.Getenv("HUETIX_BNB_ORDINARY_FIXTURE_SOCKET") // already marked/verified by outer stock harness
		mig, e := database.Open(ctx, fmt.Sprintf(dsn, address, "bnb_ordinary_migrate"))
		if e != nil {
			t.Fatal(e)
		}
		defer mig.Close()
		openFresh := func() *sql.DB {
			t.Helper()
			v, e := database.Open(ctx, fmt.Sprintf(dsn, address, "bnb_ordinary_runtime"))
			if e != nil {
				t.Fatal(e)
			}
			return v
		}
		ledger := gateway.RuntimeMigrations(true, true)
		out, _ := c.request("POST", ownerOrigin, pilot.path()+"/payments", map[string]string{"external_order_id": "old-before-ack-lab", "amount": "0.01", "trade_type": bnbJoinNet}, "", 201)
		oldTrade := field(t, decode(t, out), "trade_id")
		const oldRow = `SELECT to_jsonb(o)::text FROM huetix_m0.orders o WHERE trade_id=$1`
		const oldRes = `SELECT to_jsonb(r)::text FROM huetix_m0.bnb_amount_reservations r WHERE trade_id=$1`
		const oldCursor = `SELECT height||':'||block_hash||':'||block_time FROM huetix_m0.bnb_scan_state WHERE singleton`
		beforeOrder, beforeRes, beforeCursor := bnbJoinScan(t, ctx, db, oldRow, oldTrade), bnbJoinScan(t, ctx, db, oldRes, oldTrade), bnbJoinScan(t, ctx, db, oldCursor)
		bnbJoinExec(t, ctx, mig, labBNBFreshDDL)
		bnbJoinExec(t, ctx, mig, labBNBFreshInvoiceDDL)
		cfg, e := pgx.ParseConfig(fmt.Sprintf(dsn, address, "bnb_ordinary_runtime"))
		if e != nil {
			t.Fatal(e)
		}
		fault := &stockBNBCommitConnector{Connector: stdlib.GetConnector(*cfg)}
		subject := sql.OpenDB(fault)
		defer subject.Close()
		const height int64 = 65101
		const epoch int64 = 11
		const amount = "18446744073709551617"
		const trade = "AAAAAAAAAAAAAAAAAF"
		stamp := time.Now().Unix()
		source, hash := strings.Repeat("d", 64), bnbWorkerHash(uint64(height))
		const enrollmentSQL = `INSERT INTO bnb_fresh_cas_lab.enrollment(project,recipient,epoch,source) VALUES($1,$2,$3,$4)`
		const prefixSQL = `INSERT INTO bnb_fresh_cas_lab.prefix(project,recipient,anchor_height,anchor_hash,anchor_time,height,hash,stamp) VALUES($1,$2,$3,$4,$5,$3,$4,$5)`
		const issueSQL = `INSERT INTO bnb_fresh_cas_lab.issue_intents
		  SELECT $1,e.project,e.recipient,e.epoch,e.source,p.anchor_height,p.anchor_hash,p.anchor_time,p.anchor_height+1,$8,$9,$10
		  FROM bnb_fresh_cas_lab.enrollment e JOIN bnb_fresh_cas_lab.prefix p USING(project,recipient)
		  WHERE (e.project,e.recipient,e.epoch,e.source,p.anchor_height,p.anchor_hash,p.anchor_time)=($2,$3,$4::bigint,$5,$6::bigint,$7,$11::bigint)`
		const reservationSQL = `INSERT INTO bnb_fresh_cas_lab.invoice_reservations
		  SELECT trade,project,recipient,amount,expiry FROM bnb_fresh_cas_lab.issue_intents WHERE trade=$1`
		writeOnce := func() error {
			t.Helper()
			conn, e := subject.Conn(ctx)
			if e != nil {
				return e
			}
			defer conn.Close()
			tx, e := conn.BeginTx(ctx, nil)
			if e != nil {
				return e
			}
			defer tx.Rollback()
			for _, stmt := range []struct {
				sql  string
				args []any
			}{
				{enrollmentSQL, []any{pilot.id, pilot.address, epoch, source}},
				{prefixSQL, []any{pilot.id, pilot.address, height, hash, stamp}},
				{issueSQL, []any{trade, pilot.id, pilot.address, epoch, source, height, hash, amount, stamp, stamp + 1200, stamp}},
				{reservationSQL, []any{trade}},
			} {
				r, e := tx.ExecContext(ctx, stmt.sql, stmt.args...)
				if e != nil {
					return e
				}
				n, e := r.RowsAffected()
				if e != nil || n != 1 {
					return fmt.Errorf("stage %d: %w", n, e)
				}
			}
			return tx.Commit()
		}
		// Outcome is resolved ONLY with a new connection: immutable trade,
		// source, epoch, anchor, exact wei, expiry and all companion rows.
		count := func(v *sql.DB, reference string) (string, error) {
			var counts string
			q := `SELECT concat_ws(':',
			  (SELECT COUNT(*) FROM bnb_fresh_cas_lab.enrollment),
			  (SELECT COUNT(*) FROM bnb_fresh_cas_lab.prefix),
			  (SELECT COUNT(*) FROM bnb_fresh_cas_lab.issue_intents),
			  (SELECT COUNT(*) FROM bnb_fresh_cas_lab.invoice_reservations),
			  (SELECT COUNT(*) FROM bnb_fresh_cas_lab.enrollment e JOIN bnb_fresh_cas_lab.prefix p USING(project,recipient)
			   JOIN bnb_fresh_cas_lab.issue_intents i USING(project,recipient)
			   JOIN bnb_fresh_cas_lab.invoice_reservations r ON (r.trade,r.project,r.recipient,r.amount,r.expiry)=(i.trade,i.project,i.recipient,i.amount,i.expiry)
			   WHERE (e.project,e.recipient,e.epoch,e.source)=($1,$2,$3::bigint,$4) AND (i.epoch,i.source)=(e.epoch,e.source)
			   AND (p.anchor_height,p.anchor_hash,p.anchor_time,p.height,p.hash,p.stamp)=($5::bigint,$6,$7::bigint,$5::bigint,$6,$7::bigint)
			   AND (i.original_height,i.original_hash,i.original_time,i.first_height,i.amount,i.created,i.expiry,i.trade)=($5::bigint,$6,$7::bigint,$5::bigint+1,$8,$7::bigint,$7::bigint+1200,$9)))`
			e := v.QueryRowContext(ctx, q, pilot.id, pilot.address, epoch, source, height, hash, stamp, amount, reference).Scan(&counts)
			return counts, e
		}
		for _, actualCommit := range []bool{false, true} {
			want := "0:0:0:0:0"
			if actualCommit {
				want = "1:1:1:1:1"
			}
			check := func() error {
				independent := openFresh()
				defer independent.Close()
				got, e := count(independent, trade)
				if e != nil || got != want {
					return fmt.Errorf("real storage outcome %q, wanted %q: %v", got, want, e)
				}
				return nil
			}
			fault.run(t, reservationSQL, actualCommit, check, func() {
				if e := writeOnce(); !errors.Is(e, driver.ErrBadConn) {
					t.Fatalf("write caller did not observe identical lost acknowledgement: %v", e)
				}
			})
			if e := check(); e != nil {
				t.Fatal(e)
			}
		}
		reopened := openFresh()
		defer reopened.Close()
		if n, e := count(reopened, trade); e != nil || n != "1:1:1:1:1" {
			t.Fatalf("exact authorized retry could not reread frozen commitment: %q %v", n, e)
		}
		if n, e := count(reopened, "AAAAAAAAAAAAAAAAAZ"); e != nil || n != "1:1:1:1:0" {
			t.Fatalf("wrong intent read back as success: %q %v", n, e)
		}
		bnbJoinEqual(t, ctx, reopened, beforeOrder, oldRow, oldTrade)
		bnbJoinEqual(t, ctx, reopened, beforeRes, oldRes, oldTrade)
		bnbJoinEqual(t, ctx, reopened, beforeCursor, oldCursor)
		bnbJoinEqual(t, ctx, reopened, "1:0:0:0:0", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||(SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb' AND project_id=$1)||':'||(SELECT count(*) FROM huetix_m0.bnb_observations)||':'||(SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed)||':'||(SELECT count(*) FROM huetix_m0.callback_outbox WHERE event_id LIKE 'bsc.bnb:56:%')`, control.id)
		bnbJoinEqual(t, ctx, merchant, "0", `SELECT count(*)::text FROM credits`)
		if e := database.CheckRuntime(ctx, reopened, ledger); e != nil {
			t.Fatal("stock ledger changed", e)
		}
		t.Log("same lost acknowledgement externally, actual real PG rollback mapped to 0/0/0/0, actual commit mapped to 1/1/1/1 exact tuple; fresh pool and wrong-intent control; old gateway/reservation/cursor, A and all money paths held unchanged")
	})
}
