package gateway_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

// Proposed storage boundary only. The marked disposable fixture's stock
// migration ledger is unchanged. No production role, app wiring or native
// observations are ever created by this experiment. A real writer needs
// independently qualified evidence and exact durable enrollment authorization.
const labBNBFreshDDL = `
CREATE SCHEMA bnb_fresh_cas_lab;
CREATE TABLE bnb_fresh_cas_lab.enrollment (
    project text NOT NULL,
    recipient text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch > 0),
    source text NOT NULL CHECK (source ~ '^[0-9a-f]{64}$'),
    PRIMARY KEY(project, recipient)
);
CREATE TABLE bnb_fresh_cas_lab.prefix (
    project text NOT NULL,
    recipient text NOT NULL,
    anchor_height bigint NOT NULL CHECK (anchor_height > 0),
    anchor_hash text NOT NULL CHECK (anchor_hash ~ '^0x[0-9a-f]{64}$'),
    anchor_time bigint NOT NULL CHECK (anchor_time > 0),
    height bigint NOT NULL CHECK (height >= anchor_height),
    hash text NOT NULL CHECK (hash ~ '^0x[0-9a-f]{64}$'),
    stamp bigint NOT NULL CHECK (stamp >= anchor_time),
    PRIMARY KEY(project, recipient),
    FOREIGN KEY(project, recipient) REFERENCES bnb_fresh_cas_lab.enrollment(project, recipient)
);
CREATE TABLE bnb_fresh_cas_lab.qualified_headers (
    project text NOT NULL,
    recipient text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch > 0),
    source text NOT NULL CHECK (source ~ '^[0-9a-f]{64}$'),
    height bigint NOT NULL CHECK (height > 0),
    hash text NOT NULL CHECK (hash ~ '^0x[0-9a-f]{64}$'),
    parent text NOT NULL CHECK (parent ~ '^0x[0-9a-f]{64}$' AND parent <> hash),
    stamp bigint NOT NULL CHECK (stamp > 0),
    PRIMARY KEY(project, recipient, epoch, source, height),
    FOREIGN KEY(project, recipient) REFERENCES bnb_fresh_cas_lab.enrollment(project, recipient)
);
GRANT USAGE ON SCHEMA bnb_fresh_cas_lab TO bnb_ordinary_runtime;
GRANT SELECT ON bnb_fresh_cas_lab.enrollment,bnb_fresh_cas_lab.prefix,bnb_fresh_cas_lab.qualified_headers TO bnb_ordinary_runtime;
GRANT UPDATE(epoch) ON bnb_fresh_cas_lab.enrollment TO bnb_ordinary_runtime;
GRANT UPDATE(height,hash,stamp) ON bnb_fresh_cas_lab.prefix TO bnb_ordinary_runtime;
`

// Lock source authority first, then commit exactly the next contiguous
// already-qualified header. Comparing the predecessor without serializing the
// enrollment would allow a scan racing source/epoch replacement to act on a
// stale PostgreSQL snapshot. Locking requires UPDATE privilege; a mounted
// candidate must first replace the lab grant with restricted mutation rights.
const labBNBFreshCAS = `
WITH permission AS MATERIALIZED(
  SELECT project,recipient,epoch,source
  FROM bnb_fresh_cas_lab.enrollment
  WHERE (project,recipient,epoch,source)=($1,$2,$3::bigint,$4) FOR UPDATE
)
UPDATE bnb_fresh_cas_lab.prefix AS p SET height=h.height,hash=h.hash,stamp=h.stamp
FROM permission e JOIN bnb_fresh_cas_lab.qualified_headers h USING(project,recipient,epoch,source)
WHERE (p.project,p.recipient)=(e.project,e.recipient)
  AND (p.height,p.hash,p.stamp)=($5::bigint,$6,$7::bigint)
  AND (h.height,h.hash,h.parent,h.stamp)=($8::bigint,$9,$10,$11::bigint)
  AND h.height=p.height+1 AND h.parent=p.hash AND h.stamp>=p.stamp
`

func TestBNBFreshLabStaleWriterExactFrontierCASPostgres(t *testing.T) {
	runStockBNBOrdinaryFixture(t, false, false, func(t *testing.T, ctx context.Context, db, merchant *sql.DB, c *runtimeClient, _ *joinNativeChain, pilot, control bnbJoinProject) {
		const fixtureDSN = "host=%s port=5432 user=%s dbname=huetix_bnb_ordinary sslmode=disable"
		mig, e := database.Open(ctx, fmt.Sprintf(fixtureDSN, os.Getenv("HUETIX_BNB_ORDINARY_FIXTURE_SOCKET"), "bnb_ordinary_migrate"))
		if e != nil {
			t.Fatal(e)
		}
		defer mig.Close()
		bnbJoinEqual(t, ctx, mig, "bnb_ordinary_migrate:huetix-test:bnb-ordinary:180006:true",
			`SELECT current_user||':'||shobj_description(oid,'pg_database')||':'||current_setting('server_version_num')||':'||(inet_server_addr() IS NULL)::text FROM pg_database WHERE datname=current_database()`)
		ledger := gateway.RuntimeMigrations(true, true)
		if e := database.CheckRuntime(ctx, db, ledger); e != nil {
			t.Fatal(e)
		}
		out, _ := c.request("POST", ownerOrigin, pilot.path()+"/payments", map[string]string{"external_order_id": "old-before-cas", "amount": "0.01", "trade_type": bnbJoinNet}, "", 201)
		trade := field(t, decode(t, out), "trade_id")
		const frozenOrder = `SELECT to_jsonb(o)::text FROM huetix_m0.orders o WHERE trade_id=$1`
		const frozenReservation = `SELECT to_jsonb(r)::text FROM huetix_m0.bnb_amount_reservations r WHERE trade_id=$1`
		old, reserve := bnbJoinScan(t, ctx, db, frozenOrder, trade), bnbJoinScan(t, ctx, db, frozenReservation, trade)
		const cursorRow = `SELECT height||':'||block_hash||':'||block_time FROM huetix_m0.bnb_scan_state WHERE singleton`
		stock := bnbJoinScan(t, ctx, db, cursorRow)

		bnbJoinExec(t, ctx, mig, labBNBFreshDDL)
		const h = int64(65101)
		const epoch = int64(11)
		stamp := time.Now().Unix()
		source := strings.Repeat("d", 64)
		hash := bnbWorkerHash(uint64(h))
		next := bnbWorkerHash(uint64(h + 1))
		bnbJoinExec(t, ctx, mig, `INSERT INTO bnb_fresh_cas_lab.enrollment VALUES($1,$2,$3,$4)`, pilot.id, pilot.address, epoch, source)
		bnbJoinExec(t, ctx, mig, `INSERT INTO bnb_fresh_cas_lab.prefix VALUES($1,$2,$3,$4,$5,$3,$4,$5)`, pilot.id, pilot.address, h, hash, stamp)
		bnbJoinExec(t, ctx, mig, `INSERT INTO bnb_fresh_cas_lab.qualified_headers VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, pilot.id, pilot.address, epoch, source, h+1, next, hash, stamp+1)
		const prefixRow = `SELECT height||':'||hash||':'||stamp FROM bnb_fresh_cas_lab.prefix WHERE (project,recipient)=($1,$2)`
		want := fmt.Sprintf("%d:%s:%d", h+1, next, stamp+1)
		params := []any{pilot.id, pilot.address, epoch, source, h, hash, stamp, h + 1, next, hash, stamp + 1}
		affected := func(res sql.Result, e error) int64 {
			t.Helper()
			if e != nil {
				t.Fatal(e)
			}
			n, e := res.RowsAffected()
			if e != nil {
				t.Fatal(e)
			}
			return n
		}
		for label, f := range map[string]func([]any){
			"project":          func(p []any) { p[0] = control.id },
			"recipient":        func(p []any) { p[1] = control.address },
			"epoch":            func(p []any) { p[2] = epoch - 1 },
			"source":           func(p []any) { p[3] = strings.Repeat("e", 64) },
			"saved hash":       func(p []any) { p[5] = bnbWorkerHash(999) },
			"saved time":       func(p []any) { p[6] = stamp - 1 },
			"height gap":       func(p []any) { p[7] = h + 2 },
			"candidate hash":   func(p []any) { p[8] = bnbWorkerHash(998) },
			"candidate parent": func(p []any) { p[9] = bnbWorkerHash(997) },
			"candidate time":   func(p []any) { p[10] = stamp - 1 },
		} {
			bad := append([]any(nil), params...)
			f(bad)
			if n := affected(db.ExecContext(ctx, labBNBFreshCAS, bad...)); n != 0 {
				t.Fatalf("invalid %s advanced prefix", label)
			}
		}

		// The requested malformed rows really exist: refusal here cannot
		// accidentally be explained only by a missing exact-row join.
		bnbJoinExec(t, ctx, mig, `INSERT INTO bnb_fresh_cas_lab.qualified_headers VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, pilot.id, pilot.address, epoch, source, h+2, bnbWorkerHash(uint64(h+2)), hash, stamp+2)
		presentGap := append([]any(nil), params...)
		presentGap[7], presentGap[8], presentGap[10] = h+2, bnbWorkerHash(uint64(h+2)), stamp+2
		if n := affected(db.ExecContext(ctx, labBNBFreshCAS, presentGap...)); n != 0 {
			t.Fatal("present nonadjacent candidate advanced")
		}
		for _, v := range []struct {
			parent string
			stamp  int64
		}{{bnbWorkerHash(887), stamp + 1}, {hash, stamp - 1}} {
			bnbJoinExec(t, ctx, mig, `UPDATE bnb_fresh_cas_lab.qualified_headers SET parent=$1,stamp=$2 WHERE (project,recipient,epoch,source,height)=($3,$4,$5,$6,$7)`, v.parent, v.stamp, pilot.id, pilot.address, epoch, source, h+1)
			present := append([]any(nil), params...)
			present[9], present[10] = v.parent, v.stamp
			if n := affected(db.ExecContext(ctx, labBNBFreshCAS, present...)); n != 0 {
				t.Fatal("present wrong-parent or older-time candidate advanced")
			}
		}
		bnbJoinExec(t, ctx, mig, `UPDATE bnb_fresh_cas_lab.qualified_headers SET parent=$1,stamp=$2 WHERE (project,recipient,epoch,source,height)=($3,$4,$5,$6,$7)`, hash, stamp+1, pilot.id, pilot.address, epoch, source, h+1)
		// Real overlapping PG workers, not two sequential helper calls: the
		// losing query must be blocked while the winner transaction is open.
		winner, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer winner.Rollback()
		var winnerBackend int
		if e = winner.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&winnerBackend); e != nil {
			t.Fatal(e)
		}
		if n := affected(winner.ExecContext(ctx, labBNBFreshCAS, params...)); n != 1 {
			t.Fatal("first qualified commit did not update")
		}
		loser, e := db.Conn(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer func() { _ = winner.Rollback(); _ = loser.Close() }()
		var backend int
		if e = loser.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&backend); e != nil {
			t.Fatal(e)
		}
		var blocked bool
		type result struct {
			res sql.Result
			err error
		}
		done := make(chan result, 1)
		go func() { res, e := loser.ExecContext(ctx, labBNBFreshCAS, params...); done <- result{res, e} }()
		deadline := time.Now().Add(3 * time.Second)
		for !blocked {
			if e = db.QueryRowContext(ctx, "SELECT $2 = ANY(pg_blocking_pids($1))", backend, winnerBackend).Scan(&blocked); e != nil {
				t.Fatal(e)
			}
			if time.Now().After(deadline) {
				t.Fatal("did not observe lock contention")
			}
			if !blocked {
				time.Sleep(10 * time.Millisecond)
			}
		}
		if e = winner.Commit(); e != nil {
			t.Fatal(e)
		}
		got := <-done
		if n := affected(got.res, got.err); n != 0 {
			t.Fatal("stale writer updated the prefix a second time")
		}

		// Parallel independent connection, as on reopening a worker pool.
		reopened, e := database.Open(ctx, fmt.Sprintf(fixtureDSN, os.Getenv("HUETIX_BNB_ORDINARY_FIXTURE_SOCKET"), "bnb_ordinary_runtime"))
		if e != nil {
			t.Fatal(e)
		}
		defer reopened.Close()
		bnbJoinEqual(t, ctx, reopened, want, prefixRow, pilot.id, pilot.address)
		bnbJoinEqual(t, ctx, reopened, stock, cursorRow)
		bnbJoinEqual(t, ctx, reopened, old, frozenOrder, trade)
		bnbJoinEqual(t, ctx, reopened, reserve, frozenReservation, trade)
		bnbJoinEqual(t, ctx, reopened, "1:0:0:0", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||(SELECT count(*) FROM huetix_m0.orders WHERE project_id=$1 AND method='bsc.bnb')||':'||(SELECT count(*) FROM huetix_m0.bnb_observations)||':'||(SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed)`, control.id)
		bnbJoinEqual(t, ctx, reopened, "0", `SELECT count(*)::text FROM huetix_m0.callback_outbox WHERE event_id LIKE 'bsc.bnb:56:%'`)
		bnbJoinEqual(t, ctx, merchant, "0", `SELECT count(*)::text FROM credits`)
		if e := database.CheckRuntime(ctx, reopened, ledger); e != nil {
			t.Fatal("database ledger changed", e)
		}
		t.Log("isolated CAS verified exact prior/prequalified next/source/epoch; winner=1 stale blocked competitor=0; fresh PG connection saw saved prefix; untouched stock BNB frontier, old B invoice/reservation, A, native observations/effects/outbox/merchant credits and ledger")
	})
}
