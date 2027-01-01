package tonworker

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

func TestPGSharedRetryDuration(t *testing.T) {
	for _, n := range []int64{-1, maxSharedRetryDelay.Microseconds() + 1, (1 << 61) + 1_000_000} {
		if got, err := pgSharedRetryDuration(n); got != 0 || !errors.Is(err, errPGSharedRetryRange) {
			t.Fatalf("invalid raw microseconds %d decoded: %v, %v", n, got, err)
		}
	}
	if d, err := pgSharedRetryDuration(maxSharedRetryDelay.Microseconds()); d != maxSharedRetryDelay || err != nil {
		t.Fatalf("valid upper bound rejected: %v, %v", d, err)
	}
}

func openPGSharedRetryFixture(t *testing.T, ctx context.Context, key, host, role string, replica bool) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HUETIX_TON_PILOT_" + key + "_DSN")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgresql" || u.Host != host || u.User == nil || u.User.String() != role ||
		u.Path != "/simple_joined" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("refusing non-fixture PostgreSQL DSN")
	}
	db, err := database.Open(ctx, dsn)
	if err != nil {
		t.Fatal("disposable PostgreSQL unavailable")
	}
	t.Cleanup(func() { _ = db.Close() })
	var marked bool
	err = db.QueryRowContext(ctx, `SELECT session_user=$1 AND current_user=$1 AND current_database()='simple_joined'
		AND inet_server_addr()='127.0.0.1'::inet AND current_setting('server_version_num')='180006'
		AND pg_is_in_recovery()=$2 AND shobj_description(oid,'pg_database')='huetix-test:ton-pilot'
		AND NOT EXISTS (SELECT FROM pg_roles WHERE rolname=current_user AND
			(rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls))
		FROM pg_database WHERE datname=current_database()`, role, replica).Scan(&marked)
	if err != nil || !marked {
		t.Fatal("unmarked PostgreSQL fixture or wrong authority", err)
	}
	return db
}

func TestTONPGSharedRetryAdapterDisposable(t *testing.T) {
	if os.Getenv("HUETIX_TON_PILOT_RETRY_STANDBY_DSN") == "" {
		t.Skip("requires marked disposable primary and physical standby")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const (
		dbName = "simple_joined"
		role   = "ton_pilot_runtime"
	)
	mig := openPGSharedRetryFixture(t, ctx, "MIGRATION", "127.0.0.1:5432", "ton_pilot_migration", false)
	db := openPGSharedRetryFixture(t, ctx, "RUNTIME", "127.0.0.1:5432", role, false)
	standby := openPGSharedRetryFixture(t, ctx, "RETRY_STANDBY", "127.0.0.1:55432", role, true)
	var virgin bool
	var oid uint32
	if err := mig.QueryRowContext(ctx, `SELECT oid,to_regnamespace('huetix_ton_ops') IS NULL
		AND to_regnamespace('huetix_m0') IS NULL AND pg_get_userbyid(datdba)=current_user
		FROM pg_database WHERE datname=current_database()`).Scan(&oid, &virgin); err != nil || !virgin {
		t.Fatal("requires a fresh disposable database owned by the fixture migrator", err)
	}
	anchor, otherAnchor := [16]byte{1}, [16]byte{2}
	a, b, missing := sharedRetryBudget{21}, sharedRetryBudget{22}, sharedRetryBudget{23}
	makeStore := func(pool *sql.DB, name, login string, id [16]byte) *pgSharedRetryStore {
		t.Helper()
		store, err := newPGSharedRetryStore(pool, name, oid, login, id)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := makeStore(db, dbName, role, anchor)
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	zeroUnknown := func(s *pgSharedRetryStore, key sharedRetryBudget) {
		t.Helper()
		if d, err := s.LoadRemaining(ctx, key); d != 0 || !errors.Is(err, errPGSharedRetryUnavailable) {
			t.Fatalf("wrong authority/missing row load did not fail closed: %v, %v", d, err)
		}
		if d, err := s.ExtendRemaining(ctx, key, 2*time.Hour); d != 0 || !errors.Is(err, errPGSharedRetryUnavailable) {
			t.Fatalf("wrong authority/missing row write did not fail closed: %v, %v", d, err)
		}
	}
	zeroUnknown(store, a) // no side table yet; constructor performed no DDL
	exec(mig, `CREATE SCHEMA huetix_ton_ops;
		REVOKE ALL ON SCHEMA huetix_ton_ops FROM PUBLIC;
		CREATE TABLE huetix_ton_ops.shared_retry_v1 (
			budget_id bytea PRIMARY KEY CHECK (octet_length(budget_id)=16),
			deployment_anchor bytea NOT NULL CHECK (octet_length(deployment_anchor)=16),
			retry_until timestamptz NOT NULL CHECK (isfinite(retry_until))
		);
		REVOKE ALL ON TABLE huetix_ton_ops.shared_retry_v1 FROM PUBLIC;
		GRANT USAGE ON SCHEMA huetix_ton_ops TO ton_pilot_runtime;
		GRANT SELECT,UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 TO ton_pilot_runtime;`)
	exec(mig, `INSERT INTO huetix_ton_ops.shared_retry_v1 VALUES
		($1,$3,'2000-01-01 UTC'),($2,$3,'2000-01-01 UTC')`, a[:], b[:], anchor[:])
	deadline := func(key sharedRetryBudget) time.Time {
		t.Helper()
		var at time.Time
		if err := mig.QueryRowContext(ctx, `SELECT retry_until FROM huetix_ton_ops.shared_retry_v1 WHERE budget_id=$1`, key[:]).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	freshGate := func(s *pgSharedRetryStore, budget sharedRetryBudget) (bool, error) {
		w := Worker{sharedRetry: &sharedRetryGate{budget: budget, store: s}}
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.allowSharedProvider(ctx, time.Now())
	}
	var committed time.Time
	t.Run("exact deadline elapsed independent budget and no rebase", func(t *testing.T) {
		if d, err := store.LoadRemaining(ctx, a); err != nil || d != 0 {
			t.Fatalf("enrolled elapsed budget: %v, %v", d, err)
		}
		need := time.Hour + 33*time.Nanosecond
		if d, err := store.ExtendRemaining(ctx, a, need); err != nil || d != time.Hour+time.Microsecond {
			t.Fatalf("statement's exact microsecond deadline: %v, %v", d, err)
		}
		committed = deadline(a)
		fresh := makeStore(db, dbName, role, anchor)
		if d, err := fresh.LoadRemaining(ctx, a); err != nil || d <= 50*time.Minute || d > time.Hour+time.Microsecond {
			t.Fatalf("fresh adapter did not read remaining deadline: %v, %v", d, err)
		}
		if _, err := fresh.ExtendRemaining(ctx, a, 10*time.Minute); err != nil || !deadline(a).Equal(committed) {
			t.Fatalf("shorter request moved the absolute deadline: %v", err)
		}
		if ok, err := freshGate(fresh, a); ok || err != nil {
			t.Fatalf("fresh worker gate did not observe stored hold: %v, %v", ok, err)
		}
		if ok, err := freshGate(fresh, b); !ok || err != nil {
			t.Fatalf("independent budget inherited hold: %v, %v", ok, err)
		}
		exec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET retry_until='2000-01-01 UTC' WHERE budget_id=$1`, a[:])
		if ok, err := freshGate(fresh, a); !ok || err != nil {
			t.Fatalf("fresh gate rejected elapsed deadline: %v, %v", ok, err)
		}
		exec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET retry_until=$2 WHERE budget_id=$1`, a[:], committed)
	})
	t.Run("missing row and wrong database role or anchor", func(t *testing.T) {
		zeroUnknown(store, missing)
		zeroUnknown(makeStore(db, "wrong_database", role, anchor), a)
		wrongOID, err := newPGSharedRetryStore(db, dbName, oid+1, role, anchor)
		if err != nil {
			t.Fatal(err)
		}
		zeroUnknown(wrongOID, a)
		zeroUnknown(makeStore(mig, dbName, role, anchor), a) // actual owner has SQL rights, not enrolled runtime authority
		zeroUnknown(makeStore(db, dbName, role, otherAnchor), a)
		if ok, err := freshGate(store, missing); ok || !errors.Is(err, errSharedRetryReadUnknown) {
			t.Fatalf("unknown enrollment did not close the worker gate: %v, %v", ok, err)
		}
		var count int
		if err := mig.QueryRowContext(ctx, `SELECT count(*) FROM huetix_ton_ops.shared_retry_v1`).Scan(&count); err != nil ||
			count != 2 || !deadline(a).Equal(committed) {
			t.Fatalf("refusals inserted a row or changed the deadline: %d, %v", count, err)
		}
	})
	t.Run("physical standby still refused with matching scope and row", func(t *testing.T) {
		// Wait only for actual fixture WAL replay, never for Retry-After.
		rep, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		poll := time.NewTicker(20 * time.Millisecond)
		defer poll.Stop()
		for {
			var replicaRow time.Time
			err := standby.QueryRowContext(rep, `SELECT retry_until FROM huetix_ton_ops.shared_retry_v1
				WHERE budget_id=$1 AND deployment_anchor=$2`, a[:], anchor[:]).Scan(&replicaRow)
			if err == nil && replicaRow.Equal(committed) {
				break
			}
			select {
			case <-rep.Done():
				t.Fatalf("standby did not replay the exact positive control: %v", err)
			case <-poll.C:
			}
		}
		zeroUnknown(makeStore(standby, dbName, role, anchor), a)
	})
	t.Run("outside allowed future range is unknown and unchanged", func(t *testing.T) {
		exec(mig, `UPDATE huetix_ton_ops.shared_retry_v1 SET retry_until=clock_timestamp()+interval '25 hours'
			WHERE budget_id=$1`, b[:])
		far := deadline(b)
		if d, err := store.LoadRemaining(ctx, b); d != 0 || !errors.Is(err, errPGSharedRetryRange) {
			t.Fatalf("far-future row did not fail closed: %v, %v", d, err)
		}
		if _, err := store.ExtendRemaining(ctx, b, time.Hour); !errors.Is(err, errPGSharedRetryUnavailable) || !deadline(b).Equal(far) {
			t.Fatalf("write repaired or accepted invalid stored range: %v", err)
		}
		if _, err := store.ExtendRemaining(ctx, a, maxSharedRetryDelay+time.Nanosecond); !errors.Is(err, errPGSharedRetryUnavailable) ||
			!deadline(a).Equal(committed) {
			t.Fatalf("out-of-range input changed the committed deadline: %v", err)
		}
	})
	t.Run("runtime has column-only writes and separate read and write requirements", func(t *testing.T) {
		for _, q := range []string{
			`INSERT INTO huetix_ton_ops.shared_retry_v1 VALUES (decode(repeat('ff',16),'hex'),decode(repeat('00',16),'hex'),'2000-01-01 UTC')`,
			`DELETE FROM huetix_ton_ops.shared_retry_v1`,
			`UPDATE huetix_ton_ops.shared_retry_v1 SET deployment_anchor=decode(repeat('00',16),'hex')`,
			`CREATE TABLE huetix_ton_ops.unexpected (id integer)`,
		} {
			var pe *pgconn.PgError
			if _, err := db.ExecContext(ctx, q); !errors.As(err, &pe) || pe.Code != "42501" {
				t.Fatalf("runtime gained enrollment or DDL authority: %v", err)
			}
		}
		exec(mig, `REVOKE UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 FROM ton_pilot_runtime`)
		var readable bool
		if err := db.QueryRowContext(ctx, `SELECT retry_until>clock_timestamp() FROM huetix_ton_ops.shared_retry_v1 WHERE budget_id=$1`,
			a[:]).Scan(&readable); err != nil || !readable {
			t.Fatalf("ordinary SQL read should still work: %v", err)
		}
		zeroUnknown(store, a) // not a qualified store without deadline UPDATE
		if d, err := store.ExtendRemaining(ctx, a, 2*time.Hour); d != 0 || !errors.Is(err, errPGSharedRetryUnavailable) ||
			!deadline(a).Equal(committed) {
			t.Fatalf("denied write should not change deadline: %v, %v", d, err)
		}
		exec(mig, `REVOKE SELECT ON huetix_ton_ops.shared_retry_v1 FROM ton_pilot_runtime;
			GRANT UPDATE(retry_until) ON huetix_ton_ops.shared_retry_v1 TO ton_pilot_runtime`)
		zeroUnknown(store, a)
		if !deadline(a).Equal(committed) {
			t.Fatal("write without authority read changed the committed deadline")
		}
	})
}
