package gateway_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

const (
	bnbPostStopDB      = "huetix_bnb_stop"
	bnbPostStopRuntime = "bnb_stop_runtime"
	bnbPostStopMigrate = "bnb_stop_migrate"
	bnbPostStopReader  = "bnb_stop_reader"
	bnbPostStopMarker  = "huetix-test:bnb-post-stop"
)

type bnbStopBinding struct {
	cluster, db, dbOID, postmaster, observer, writers string
}

type bnbStopStorage struct {
	initialHeight, initialTime, height, blockTime, watchGeneration int64
	initialHash, blockHash, watches                                string
	lastGeneration                                                 sql.NullInt64
	lastDigest                                                     sql.NullString
}

type bnbStopTicket struct {
	id, acceptedHash             sql.NullString
	acceptedHeight, acceptedTime sql.NullInt64
	checking                     bool
}

func (p bnbStopTicket) inconclusive() bool {
	return !p.checking && !p.acceptedHash.Valid && !p.acceptedHeight.Valid && !p.acceptedTime.Valid
}

type bnbStopPGSnapshot struct {
	bind                       bnbStopBinding
	storage                    bnbStopStorage
	ticket                     bnbStopTicket
	schema                     string
	writerCount, preparedCount int
	hold                       bool
}

type bnbStopDecision struct{ state, reason string }

// Test-only input. SQL cannot prove authoritative, continuous single-writer
// exclusion for a real service. These are fixture observations, not authority.
type bnbStopFixtureWindow struct {
	service, bracketService                       string
	continuousInhibit, oldExited, successorAbsent bool
	expires                                       time.Time
}

// This deliberately does not return private identifiers in any verdict. Every
// capture starts a bounded, new read-only transaction; the observer never uses
// a writer/grant path, a row lock, a probe terminal operation or a migration.
func readBNBStopFixture(ctx context.Context, db *sql.DB, expected *bnbStopBinding) (s bnbStopPGSnapshot, reason string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return s, "snapshot_unavailable"
	}
	defer tx.Rollback()
	var correctView, seeStats, rolesOK bool
	err = tx.QueryRowContext(ctx, `
SELECT (pg_control_system()).system_identifier::text,current_database(),d.oid::text,
       extract(epoch FROM pg_postmaster_start_time())::text,current_user,
       (NOT pg_is_in_recovery() AND inet_server_addr() IS NULL
          AND current_setting('transaction_isolation')='repeatable read'
          AND current_setting('transaction_read_only')='on'),
       pg_has_role(current_user,'pg_read_all_stats','USAGE'),
       count(r.oid)=3 AND coalesce(bool_and(NOT pg_has_role(current_user,r.oid,'MEMBER')),false),
       coalesce(jsonb_agg(jsonb_build_array(r.rolname,r.oid::text,r.rolcanlogin) ORDER BY r.rolname)::text,'')
FROM pg_database d JOIN pg_roles r
 ON r.rolname IN ('bnb_stop_migrate','bnb_stop_runtime','bnb_stop_alternate')
WHERE d.datname=current_database() GROUP BY d.oid`).Scan(
		&s.bind.cluster, &s.bind.db, &s.bind.dbOID, &s.bind.postmaster, &s.bind.observer,
		&correctView, &seeStats, &rolesOK, &s.bind.writers)
	if err != nil || !correctView || !rolesOK {
		return s, "pg_identity_unverified"
	}
	if !seeStats {
		return s, "stats_visibility_unverified"
	}
	if expected != nil && s.bind != *expected {
		return s, "pg_binding_mismatch"
	}
	if s.bind.db != bnbPostStopDB || s.bind.observer != bnbPostStopReader {
		return s, "pg_binding_mismatch"
	}

	var coherentLedger bool
	err = tx.QueryRowContext(ctx, `
SELECT count(*)>0 AND min(version)=1 AND max(version)=count(*) AND bool_and(runtime_role=$1),
       encode(sha256(convert_to(jsonb_agg(jsonb_build_array(version,name,checksum,runtime_role)
              ORDER BY version)::text,'UTF8')),'hex') FROM ONLY huetix_m0.schema_migrations`,
		bnbPostStopRuntime).Scan(&coherentLedger, &s.schema)
	if err != nil || !coherentLedger {
		return s, "schema_unverified"
	}

	var globalHold, scopedHold, watchHold bool
	err = tx.QueryRowContext(ctx, `
SELECT initial_height,initial_time,initial_hash,height,block_time,block_hash,watch_generation,
       last_generation,encode(last_digest,'hex'),probe_ticket,probe_checking,held_hash IS NOT NULL,
       hold_scoped,accepted_height,accepted_hash,accepted_time
FROM ONLY huetix_m0.bnb_scan_state WHERE singleton`).Scan(&s.storage.initialHeight, &s.storage.initialTime,
		&s.storage.initialHash, &s.storage.height, &s.storage.blockTime, &s.storage.blockHash, &s.storage.watchGeneration,
		&s.storage.lastGeneration, &s.storage.lastDigest, &s.ticket.id, &s.ticket.checking,
		&globalHold, &scopedHold, &s.ticket.acceptedHeight, &s.ticket.acceptedHash, &s.ticket.acceptedTime)
	if err != nil {
		return s, "frontier_unavailable"
	}
	var watchN, fenceN int64
	err = tx.QueryRowContext(ctx, `
WITH bounded AS (
  SELECT w.project_id,w.recipient,w.start_height,w.start_parent_hash,f.recipient AS fenced,
         f.held_at IS NOT NULL AS held
  FROM ONLY huetix_m0.bnb_watch w
  LEFT JOIN ONLY huetix_m0.bnb_settlement_fences f USING (project_id,recipient)
  ORDER BY w.recipient COLLATE "C" LIMIT 129
)
SELECT count(*),count(fenced),coalesce(bool_or(held),false),
       encode(sha256(convert_to(jsonb_agg(jsonb_build_array(
          project_id,recipient,start_height,start_parent_hash,held)
          ORDER BY recipient COLLATE "C")::text,'UTF8')),'hex')
FROM bounded`).Scan(&watchN, &fenceN, &watchHold, &s.storage.watches)
	if err != nil || watchN < 1 || watchN > 128 || watchN != fenceN || watchN != s.storage.watchGeneration {
		return s, "watch_incomplete"
	}
	s.hold = globalHold || scopedHold || watchHold

	// Match the fixture's exact full set of writers. Counting only state
	// 'active' misses idle pools and quiesced clients. The role list in a
	// real deployment is an external inventory, not implied by this SQL.
	err = tx.QueryRowContext(ctx, `
SELECT
 (SELECT count(*) FROM pg_stat_activity WHERE datid=(SELECT oid FROM pg_database WHERE datname=current_database())
    AND usename IN ('bnb_stop_migrate','bnb_stop_runtime','bnb_stop_alternate')),
 (SELECT count(*) FROM pg_prepared_xacts WHERE database=current_database())`).Scan(&s.writerCount, &s.preparedCount)
	if err != nil {
		return s, "writer_observation_unavailable"
	}
	return s, ""
}

func decideBNBStopFixture(ctx context.Context, window bnbStopFixtureWindow, before bnbStopPGSnapshot,
	read func(context.Context, *bnbStopBinding) (bnbStopPGSnapshot, string),
) bnbStopDecision {
	windowOK := func() bool {
		return window.service == "fixture-approved-app" && window.bracketService == window.service &&
			window.continuousInhibit && window.oldExited && window.successorAbsent && time.Now().Before(window.expires)
	}
	if !windowOK() {
		return bnbStopDecision{"UNKNOWN", "service_fence_unverified"}
	}
	a, reason := read(ctx, &before.bind)
	if reason != "" {
		return bnbStopDecision{"UNKNOWN", reason}
	}
	b, reason := read(ctx, &before.bind)
	if reason != "" {
		return bnbStopDecision{"UNKNOWN", reason}
	}
	if !windowOK() {
		return bnbStopDecision{"UNKNOWN", "service_fence_unverified"}
	}
	if a != b {
		return bnbStopDecision{"UNKNOWN", "stopped_capture_drift"}
	}
	if b.schema != before.schema {
		return bnbStopDecision{"UNKNOWN", "schema_mismatch"}
	}
	if b.writerCount != 0 || b.preparedCount != 0 {
		return bnbStopDecision{"BLOCKED", "writer_or_prepared"}
	}
	if b.hold {
		return bnbStopDecision{"BLOCKED", "frontier_held"}
	}
	if b.ticket.checking {
		return bnbStopDecision{"BLOCKED", "probe_pending"}
	}
	if b.storage != before.storage {
		return bnbStopDecision{"UNKNOWN", "immutable_frontier_changed"}
	}
	if !before.ticket.id.Valid || before.ticket.id.String == "" || b.ticket.id != before.ticket.id {
		return bnbStopDecision{"UNKNOWN", "ticket_changed"}
	}
	if before.ticket.checking && b.ticket.inconclusive() {
		return bnbStopDecision{"CLEAN", "same_ticket_inconclusive"}
	}
	if !before.ticket.checking && b.ticket == before.ticket {
		return bnbStopDecision{"CLEAN", "unchanged_terminal"}
	}
	return bnbStopDecision{"UNKNOWN", "terminal_unverified"}
}

func TestBNBPostStopReadOnlyAdmissionPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_BNB_POST_STOP_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked disposable Unix-only PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || strings.ContainsAny(socket, " \\':=\n\r\t") ||
		filepath.Base(socket) != "socket" || !strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-bnb-post-stop.") {
		t.Fatal("refusing unmarked fixture socket")
	}
	entry, err := os.Lstat(filepath.Join(socket, ".s.PGSQL.5432"))
	if err != nil || entry.Mode()&os.ModeSocket == 0 {
		t.Fatal("fixture has no Unix socket")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	open := func(role, name string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, fmt.Sprintf("host=%s port=5432 user=%s dbname=%s sslmode=disable", socket, role, name))
		if err != nil {
			t.Fatal("open disposable PostgreSQL fixture", err)
		}
		t.Cleanup(func() { db.Close() })
		bnbJoinEqual(t, ctx, db, role+":"+name+":"+bnbPostStopMarker+":180006:true", `
SELECT current_user||':'||current_database()||':'||coalesce(shobj_description(oid,'pg_database'),'')||':'||
       current_setting('server_version_num')||':'||(inet_server_addr() IS NULL)::text
FROM pg_database WHERE datname=current_database()`)
		return db
	}
	mig := open(bnbPostStopMigrate, bnbPostStopDB)
	bnbJoinEqual(t, ctx, mig, "true", `SELECT (to_regnamespace('huetix_m0') IS NULL)::text`)
	steps := gateway.RuntimeMigrations(true, true)
	if err = database.Migrate(ctx, mig, bnbPostStopRuntime, steps); err != nil {
		t.Fatal(err)
	}
	bnbJoinExec(t, ctx, mig, `GRANT USAGE ON SCHEMA huetix_m0 TO bnb_stop_reader,bnb_stop_alternate`)
	bnbJoinExec(t, ctx, mig, `GRANT SELECT ON huetix_m0.schema_migrations,huetix_m0.bnb_scan_state,
	  huetix_m0.bnb_watch,huetix_m0.bnb_settlement_fences TO bnb_stop_reader`)
	bnbJoinExec(t, ctx, mig, `GRANT UPDATE (probe_checking) ON huetix_m0.bnb_scan_state TO bnb_stop_alternate`)
	// A prepared write must outlive its session without touching any Huetix table.
	bnbJoinExec(t, ctx, mig, `CREATE TABLE public.bnb_stop_prepared_fixture(marker integer PRIMARY KEY CHECK(marker=1))`)
	bnbJoinExec(t, ctx, mig, `GRANT INSERT ON public.bnb_stop_prepared_fixture TO bnb_stop_runtime`)
	bnbJoinExec(t, ctx, mig, `GRANT SELECT ON public.bnb_stop_prepared_fixture TO bnb_stop_reader`)
	if err = mig.Close(); err != nil {
		t.Fatal(err)
	}
	writer := open(bnbPostStopRuntime, bnbPostStopDB)
	reader := open(bnbPostStopReader, bnbPostStopDB)
	reader.SetMaxIdleConns(0) // Each database observation also gets a fresh session.
	if err = database.CheckRuntime(ctx, writer, steps); err != nil {
		t.Fatal(err)
	}
	const a = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const b = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	addrA, addrB := bnbAddr("a"), bnbAddr("b")
	for _, p := range [][2]string{{a, addrA}, {b, addrB}} {
		bnbJoinExec(t, ctx, writer, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'synthetic','fixture')`, p[0])
		bnbJoinExec(t, ctx, writer, `INSERT INTO huetix_m0.recipients(project_id,address,start_height) VALUES($1,$2,100)`, p[0], p[1])
	}
	chain := &joinNativeChain{head: 100, at: map[uint64]uint64{100: uint64(time.Now().Unix())}, blocks: map[uint64][]joinNativeTx{}}
	source := bnbsource.NewVerifier(chain)
	bound, err := source.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store := bnbstore.Store{DB: writer}
	if err = store.Initialize(ctx, bound); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Register(ctx, a, addrA); err != nil {
		t.Fatal(err)
	}

	read := func(database *sql.DB) func(context.Context, *bnbStopBinding) (bnbStopPGSnapshot, string) {
		return func(ctx context.Context, want *bnbStopBinding) (bnbStopPGSnapshot, string) {
			return readBNBStopFixture(ctx, database, want)
		}
	}
	baseline := func() bnbStopPGSnapshot {
		t.Helper()
		s, reason := read(reader)(ctx, nil)
		if reason != "" {
			t.Fatalf("read-only opening: %s", reason)
		}
		return s
	}
	arm := func(s bnbstore.Store) bnbstore.FrontierProbe {
		t.Helper()
		snap, err := s.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ticket, err := s.ArmFrontierProbe(ctx, snap)
		if err != nil {
			t.Fatal(err)
		}
		return ticket
	}
	stop := func(db *sql.DB) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	freshWindow := func() bnbStopFixtureWindow {
		return bnbStopFixtureWindow{"fixture-approved-app", "fixture-approved-app", true, true, true, time.Now().Add(5 * time.Second)}
	}
	check := func(name string, window bnbStopFixtureWindow, old bnbStopPGSnapshot, db *sql.DB, want bnbStopDecision) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			if got := decideBNBStopFixture(ctx, window, old, read(db)); got != want {
				t.Fatalf("got %v; want %v", got, want)
			}
		})
	}

	// Seed a real persisted prior block so the last digest check is non-empty.
	snap, err := store.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	chain.next()
	bound, err = source.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	full, err := source.ReadBlock(ctx, bound, snap.Anchor, snap.Addresses())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.CommitBlock(ctx, snap, full); err != nil || !ok {
		t.Fatalf("stock prior coverage: %t %v", ok, err)
	}

	// Stock terminal write, then close the fixture writer. This tests PG
	// admission, not signal/manager authority (the stock SIGTERM proof is separate).
	ticket := arm(store)
	before := baseline()
	if !before.ticket.checking || before.writerCount < 1 || !before.storage.lastDigest.Valid {
		t.Fatal("opening lacks an actual checking ticket, writer, or prior coverage")
	}
	if err = store.FinishFrontierProbe(ctx, ticket, nil); err != nil {
		t.Fatal(err)
	}
	stop(writer)
	check("same_inconclusive_ticket", freshWindow(), before, reader, bnbStopDecision{"CLEAN", "same_ticket_inconclusive"})
	closed := baseline()
	check("already_terminal_without_drift", freshWindow(), closed, reader, bnbStopDecision{"CLEAN", "unchanged_terminal"})

	fenceLost := freshWindow()
	fenceLost.continuousInhibit = false
	check("same_postgres_but_no_continuous_service_inhibit", fenceLost, before, reader, bnbStopDecision{"UNKNOWN", "service_fence_unverified"})
	expired := freshWindow()
	expired.expires = time.Now().Add(-time.Second)
	check("expired_receipt", expired, before, reader, bnbStopDecision{"UNKNOWN", "service_fence_unverified"})
	wrongDB := open(bnbPostStopReader, "huetix_bnb_stop_wrong")
	check("same_cluster_wrong_database", freshWindow(), before, wrongDB, bnbStopDecision{"UNKNOWN", "pg_binding_mismatch"})
	blind := open("bnb_stop_blind", bnbPostStopDB)
	check("no_stats_authority", freshWindow(), before, blind, bnbStopDecision{"UNKNOWN", "stats_visibility_unverified"})

	// Real idle alternate session under independently write-capable fixture role.
	alternate := open("bnb_stop_alternate", bnbPostStopDB)
	conn, err := alternate.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = conn.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	check("idle_alternate_writer", freshWindow(), before, reader, bnbStopDecision{"BLOCKED", "writer_or_prepared"})
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	stop(alternate)

	t.Run("idle_migrator", func(t *testing.T) {
		m := open(bnbPostStopMigrate, bnbPostStopDB)
		c, err := m.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		defer c.Close()
		if err = c.PingContext(ctx); err != nil {
			t.Fatal(err)
		}
		if s := baseline(); s.writerCount != 1 || s.preparedCount != 0 {
			t.Fatal("fixture did not isolate the idle migrator")
		}
		if got := decideBNBStopFixture(ctx, freshWindow(), closed, read(reader)); got != (bnbStopDecision{"BLOCKED", "writer_or_prepared"}) {
			t.Fatalf("idle migrator passed: %v", got)
		}
	})

	t.Run("runtime_arrives_between_read_only_checks", func(t *testing.T) {
		reads := 0
		var late *sql.DB
		defer func() {
			if late != nil {
				late.Close()
			}
		}()
		observation := func(ctx context.Context, pin *bnbStopBinding) (bnbStopPGSnapshot, string) {
			reads++
			if reads == 2 {
				late = open(bnbPostStopRuntime, bnbPostStopDB)
			}
			s, reason := read(reader)(ctx, pin)
			if reason != "" || s.writerCount != reads-1 {
				t.Fatalf("failed to place actual runtime writer between checks: writers=%d reason=%s", s.writerCount, reason)
			}
			return s, reason
		}
		if got := decideBNBStopFixture(ctx, freshWindow(), closed, observation); got != (bnbStopDecision{"UNKNOWN", "stopped_capture_drift"}) || reads != 2 {
			t.Fatalf("appearing writer not detected: %v", got)
		}
	})

	t.Run("prepared_write_without_live_session", func(t *testing.T) {
		// Only the marked network-none fixture enables 2PC. The prepared
		// transaction actually contains an INSERT, into a separate test table.
		// No stock data is written and it is never committed.
		p := open(bnbPostStopRuntime, bnbPostStopDB)
		c, err := p.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`BEGIN`,
			`INSERT INTO public.bnb_stop_prepared_fixture VALUES (1)`,
			`PREPARE TRANSACTION 'huetix-test-bnb-stop-invisible'`,
		} {
			if _, err = c.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err = c.Close(); err != nil {
			t.Fatal(err)
		}
		stop(p)
		pending := baseline()
		if pending.writerCount != 0 || pending.preparedCount != 1 || pending.ticket != closed.ticket ||
			pending.storage != closed.storage {
			t.Fatal("fixture did not produce one isolated prepared write, independent of BNB and sessions")
		}
		bnbJoinEqual(t, ctx, reader, "0", `SELECT count(*)::text FROM public.bnb_stop_prepared_fixture`)
		if got := decideBNBStopFixture(ctx, freshWindow(), closed, read(reader)); got != (bnbStopDecision{"BLOCKED", "writer_or_prepared"}) {
			t.Fatalf("surviving prepared write passed: %v", got)
		}
		p = open(bnbPostStopRuntime, bnbPostStopDB)
		bnbJoinExec(t, ctx, p, `ROLLBACK PREPARED 'huetix-test-bnb-stop-invisible'`)
		stop(p)
		bnbJoinEqual(t, ctx, reader, "0", `SELECT count(*)::text FROM public.bnb_stop_prepared_fixture`)
		if got := decideBNBStopFixture(ctx, freshWindow(), closed, read(reader)); got != (bnbStopDecision{"CLEAN", "unchanged_terminal"}) {
			t.Fatalf("prepared fixture rollback did not restore clean evidence: %v", got)
		}
	})

	writer = open(bnbPostStopRuntime, bnbPostStopDB)
	store = bnbstore.Store{DB: writer}
	rotated := arm(store)
	if err = store.FinishFrontierProbe(ctx, rotated, nil); err != nil {
		t.Fatal(err)
	}
	stop(writer)
	check("different_ticket_even_when_closed", freshWindow(), closed, reader, bnbStopDecision{"UNKNOWN", "ticket_changed"})

	// A real valid accepted result during the drain is not proof that the
	// same in-flight ticket closed inconclusive. Don't manufacture a baseline.
	writer = open(bnbPostStopRuntime, bnbPostStopDB)
	store = bnbstore.Store{DB: writer}
	accepting := arm(store)
	beforeAccepted := baseline()
	if err = store.AcceptFrontierProbe(ctx, accepting, bound); err != nil {
		t.Fatal(err)
	}
	stop(writer)
	check("same_ticket_but_inflight_became_accepted", freshWindow(), beforeAccepted, reader, bnbStopDecision{"UNKNOWN", "terminal_unverified"})
	accepted := baseline()
	check("exact_previously_accepted_terminal_unchanged", freshWindow(), accepted, reader, bnbStopDecision{"CLEAN", "unchanged_terminal"})

	// Advance with the stock validated block path: same ticket and watch
	// but changed durable block time/hash/digest, so the old receipt expires.
	writer = open(bnbPostStopRuntime, bnbPostStopDB)
	store = bnbstore.Store{DB: writer}
	snap, err = store.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	chain.next()
	bound, err = source.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	full, err = source.ReadBlock(ctx, bound, snap.Anchor, snap.Addresses())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.CommitBlock(ctx, snap, full); err != nil || !ok {
		t.Fatalf("stock new coverage: %t %v", ok, err)
	}
	stop(writer)
	check("same_ticket_but_durable_cursor_advanced", freshWindow(), accepted, reader, bnbStopDecision{"UNKNOWN", "immutable_frontier_changed"})
	beforeWatch := baseline()
	writer = open(bnbPostStopRuntime, bnbPostStopDB)
	store = bnbstore.Store{DB: writer}
	if _, err = store.Register(ctx, b, addrB); err != nil {
		t.Fatal(err)
	}
	stop(writer)
	check("same_ticket_but_new_durable_watch", freshWindow(), beforeWatch, reader, bnbStopDecision{"UNKNOWN", "immutable_frontier_changed"})

	writer = open(bnbPostStopRuntime, bnbPostStopDB)
	store = bnbstore.Store{DB: writer}
	_ = arm(store)
	retained := baseline()
	stop(writer) // No SQL write clears a lost capability.
	check("checking_ticket_survives_zero_sessions", freshWindow(), retained, reader, bnbStopDecision{"BLOCKED", "probe_pending"})
	after := baseline()
	if after.ticket != retained.ticket || after.storage != retained.storage || after.writerCount != 0 {
		t.Fatal("read-only probe mutated the retained ticket or failed to observe session drain")
	}
	t.Log("read-only fixture only; Docker/service authority, delivery and orphan adjudication NOT RUN")
}
