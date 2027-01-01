package gateway_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

const (
	compositionQuotedSuccessor = "fixture-approved-app-image"
	compositionAppScope        = "fixture-approved-app"
)

type compositionBroker struct {
	marker, epoch                 string
	expires                       time.Time
	running, oldRetired, restored bool
	starts                        int
}

func (b *compositionBroker) held() bool {
	if b == nil || b.epoch == "" || !time.Now().Before(b.expires) {
		return false
	}
	q, err := os.ReadFile(b.marker)
	return err == nil && string(q) == "fixture-closed:"+compositionAppScope+":"+b.epoch
}

func (b *compositionBroker) eligible(scopes []string, image string) bool {
	// The broker/sole launch authority is modeled. No job goes to an actual manager.
	return b.held() && b.oldRetired && !b.running && b.starts == 0 && len(scopes) == 1 && scopes[0] == compositionAppScope && image == compositionQuotedSuccessor
}

type compositionReceipt struct {
	owner    *compositionBroker
	epoch    string
	expires  time.Time
	decision bnbStopDecision
}

func (r *compositionReceipt) admits(b *compositionBroker) bool {
	return r != nil && r.owner == b && b.held() && r.epoch == b.epoch &&
		time.Now().Before(r.expires) && r.decision == (bnbStopDecision{"CLEAN", "same_ticket_inconclusive"})
}

func (b *compositionBroker) beginSuccessor(scopes []string, image string, receipt *compositionReceipt) bool {
	if !b.eligible(scopes, image) || !b.restored || !receipt.admits(b) {
		return false
	}
	b.running = true
	b.starts++
	return true
}

func compositionDenied(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "42501"
}

func TestBNBACLCutoverCompositionPostgres(t *testing.T) {
	socket, configured := os.LookupEnv("HUETIX_BNB_POST_STOP_FIXTURE_SOCKET")
	if !configured {
		t.Skip("requires the isolated BNB database from scripts/test-postgres.sh")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-bnb-post-stop.") || strings.ContainsAny(socket, " \\':=\n\r\t") {
		t.Fatal("refusing unmarked fixture")
	}
	pgSocket, err := os.Lstat(filepath.Join(socket, ".s.PGSQL.5432"))
	if err != nil || pgSocket.Mode()&os.ModeSocket == 0 {
		t.Fatal("fixture is not Unix-only")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	open := func(role string) *sql.DB {
		t.Helper()
		db, e := database.Open(ctx, fmt.Sprintf("host=%s port=5432 user=%s dbname=%s sslmode=disable",
			socket, role, bnbPostStopDB))
		must(e)
		t.Cleanup(func() { _ = db.Close() })
		bnbJoinEqual(t, ctx, db, role+":"+bnbPostStopDB+":"+bnbPostStopMarker+":true:true", `
SELECT current_user||':'||current_database()||':'||coalesce(shobj_description(oid,'pg_database'),'')||':'||
       (current_setting('server_version_num') IN ('180006','180007'))::text||':'||(inet_server_addr() IS NULL)::text
FROM pg_database WHERE datname=current_database()`)
		return db
	}
	m := open(bnbPostStopMigrate)
	bnbJoinEqual(t, ctx, m, "true", `SELECT (to_regnamespace('huetix_m0') IS NULL)::text`)
	steps := gateway.EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	if len(steps) != 16 {
		t.Fatal("expected exact stock schema 16")
	}
	must(database.Migrate(ctx, m, bnbPostStopRuntime, steps))
	bnbJoinExec(t, ctx, m, `GRANT USAGE ON SCHEMA huetix_m0 TO bnb_stop_reader`)
	bnbJoinExec(t, ctx, m, `GRANT SELECT ON huetix_m0.schema_migrations,huetix_m0.bnb_scan_state,
         huetix_m0.bnb_watch,huetix_m0.bnb_settlement_fences,huetix_m0.orders,huetix_m0.inbox,
         huetix_m0.payment_effects,huetix_m0.callback_outbox,huetix_m0.callback_delivery,
         huetix_m0.scan_cursors,huetix_m0.ton_watch,huetix_m0.bnb_observations TO bnb_stop_reader`)
	must(m.Close())
	old := open(bnbPostStopRuntime)
	must(database.CheckRuntime(ctx, old, steps))
	reader := open(bnbPostStopReader)
	reader.SetMaxIdleConns(0)
	appRoleOID := bnbJoinScan(t, ctx, old, `SELECT oid::text FROM pg_roles WHERE rolname=current_user`)
	a := bnbJoinProject{id: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", address: bnbAddr("a"), dest: "https://synthetic-a.example.invalid/cb", key: "synthetic-bnb-composition-a-signing-key"}
	b := bnbJoinProject{id: "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", address: bnbAddr("b"), dest: "https://synthetic-b.example.invalid/cb", key: "synthetic-bnb-composition-b-signing-key"}
	for _, p := range []bnbJoinProject{a, b} {
		bnbJoinExec(t, ctx, old, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'synthetic','fixture')`, p.id)
		bnbJoinExec(t, ctx, old, `INSERT INTO huetix_m0.recipients(project_id,address,start_height) VALUES($1,$2,100)`, p.id, p.address)
		bnbJoinExec(t, ctx, old, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)`, p.id, p.dest, p.key)
		bnbJoinExec(t, ctx, old, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,101,$2,true)`, p.address, bnbWorkerHash(101))
	}
	history := seedBNBJoinLegacy(t, ctx, old, a, b)
	bnbJoinExec(t, ctx, old, `
INSERT INTO huetix_m0.orders
 (trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,price_usd,rate_usd_per_usdt,base_usdt,
  adjustment_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status)
SELECT 'PreservedWaiting01',project_id,'composition-waiting',chain_id,token_contract,recipient,payable_raw,
 price_usd,rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
 '/fixture/waiting',start_height,callback_version,created_at,expires_at,'waiting'
 FROM huetix_m0.orders WHERE project_id=$1 AND trade_id='LegacyBSCPaid00001'`, a.id)
	const hist = `SELECT encode(sha256(convert_to(jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(o) ORDER BY o.trade_id) FROM ONLY huetix_m0.orders o),
 (SELECT jsonb_agg(to_jsonb(p) ORDER BY p.event_id) FROM ONLY huetix_m0.payment_effects p),
 (SELECT jsonb_agg(to_jsonb(q) ORDER BY q.event_id) FROM ONLY huetix_m0.callback_outbox q),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY d.event_id) FROM ONLY huetix_m0.callback_delivery d),
 (SELECT jsonb_agg(to_jsonb(c) ORDER BY c.recipient) FROM ONLY huetix_m0.scan_cursors c),
 (SELECT jsonb_agg(to_jsonb(w) ORDER BY w.network,w.account_raw) FROM ONLY huetix_m0.ton_watch w),
 (SELECT jsonb_agg(to_jsonb(n) ORDER BY n.tx_hash) FROM ONLY huetix_m0.bnb_observations n)
 )::text,'UTF8')),'hex')`
	checkHistory := func(want string) {
		t.Helper()
		bnbJoinEqual(t, ctx, reader, want, hist)
		bnbJoinEqual(t, ctx, reader, "waiting", `SELECT status FROM huetix_m0.orders WHERE trade_id='PreservedWaiting01'`)
		bnbJoinEqual(t, ctx, reader, "2", `SELECT count(*)::text FROM huetix_m0.callback_outbox`)
		bnbJoinUnchanged(t, ctx, reader, history)
	}
	frozen := bnbJoinScan(t, ctx, reader, hist)
	checkHistory(frozen)

	head := &joinNativeChain{head: 100, at: map[uint64]uint64{100: uint64(time.Now().Add(-2 * time.Second).Unix())}, blocks: map[uint64][]joinNativeTx{}}
	source := bnbsource.NewVerifier(head)
	initial, e := source.Bound(ctx)
	must(e)
	store := bnbstore.Store{DB: old}
	must(store.Initialize(ctx, initial))
	_, e = store.Register(ctx, a.id, a.address)
	must(e)
	anchor, e := store.Snapshot(ctx)
	must(e)
	head.next()
	pin, e := source.Bound(ctx)
	must(e)
	block, e := source.ReadBlock(ctx, pin, anchor.Anchor, anchor.Addresses())
	must(e)
	covered, e := store.CommitBlock(ctx, anchor, block)
	must(e)
	if !covered {
		t.Fatal("missing original committed BNB anchor")
	}
	arm := func(s bnbstore.Store) bnbstore.FrontierProbe {
		t.Helper()
		p, e := s.Snapshot(ctx)
		must(e)
		ticket, e := s.ArmFrontierProbe(ctx, p)
		must(e)
		return ticket
	}
	ticket := arm(store)
	read := func(c context.Context, want *bnbStopBinding) (bnbStopPGSnapshot, string) {
		return readBNBStopFixture(c, reader, want)
	}
	baseline := func() bnbStopPGSnapshot {
		t.Helper()
		s, reason := read(ctx, nil)
		if reason != "" {
			t.Fatalf("cannot read opening %s", reason)
		}
		return s
	}
	opening := baseline()
	if !opening.ticket.checking || opening.writerCount != 1 || !opening.storage.lastDigest.Valid {
		t.Fatal("expected prior exact checking ticket and old writer")
	}

	closeFixtureBroker := func(epoch string) *compositionBroker {
		t.Helper()
		marker := filepath.Join(t.TempDir(), "closed")
		must(os.WriteFile(marker, []byte("fixture-closed:"+compositionAppScope+":"+epoch), 0600))
		return &compositionBroker{marker: marker, epoch: epoch, expires: time.Now().Add(20 * time.Second)}
	}
	broker := closeFixtureBroker("A")
	const featureACL = `
SELECT r.oid::text||':'||has_table_privilege(r.rolname,'huetix_m0.bnb_scan_state','UPDATE')::text||':'||
     has_column_privilege(r.rolname,'huetix_m0.bnb_scan_state','probe_ticket','UPDATE')::text||':'||
     has_column_privilege(r.rolname,'huetix_m0.bnb_scan_state','probe_checking','UPDATE')::text
FROM pg_roles r WHERE r.rolname='bnb_stop_runtime'`
	narrowACL := appRoleOID + ":false:false:true"
	stockACL := appRoleOID + ":false:true:true"
	acl := func(br *compositionBroker, restore bool, receipt *compositionReceipt) bool {
		t.Helper()
		ok := func() bool {
			return br.held() && (!restore || receipt.admits(br) && br.eligible([]string{compositionAppScope}, compositionQuotedSuccessor))
		}
		if !ok() {
			return false
		}
		adm := open(bnbPostStopMigrate)
		defer adm.Close()
		tx, e := adm.BeginTx(ctx, nil)
		must(e)
		defer tx.Rollback()
		beforeACL, afterACL := stockACL, narrowACL
		statement := `REVOKE UPDATE(probe_ticket) ON huetix_m0.bnb_scan_state FROM bnb_stop_runtime`
		if restore {
			beforeACL, afterACL = narrowACL, stockACL
			statement = `GRANT UPDATE(probe_ticket) ON huetix_m0.bnb_scan_state TO bnb_stop_runtime`
		}
		var actual string
		must(tx.QueryRowContext(ctx, featureACL).Scan(&actual))
		if actual != beforeACL {
			t.Fatal("unexpected effective fixture ACL")
		}
		_, e = tx.ExecContext(ctx, statement)
		must(e)
		must(tx.QueryRowContext(ctx, featureACL).Scan(&actual))
		if actual != afterACL {
			t.Fatal("fixture staged ACL not exact")
		}
		if !ok() {
			return false
		} // Expired/wrong epoch: do not commit the change.
		must(tx.Commit())
		br.restored = restore
		return true
	}
	if !acl(broker, false, nil) {
		t.Fatal("bounded fixture ACL change refused")
	}
	must(store.FinishFrontierProbe(ctx, ticket, nil))
	stored, e := store.Snapshot(ctx)
	must(e)
	if _, e = store.ArmFrontierProbe(ctx, stored); !compositionDenied(e) {
		t.Fatalf("old Arm after terminal not denied: %v", e)
	}
	must(old.Close())
	broker.oldRetired = true

	probe := func(b *compositionBroker) compositionReceipt {
		end := time.Now().Add(5 * time.Second)
		if b.expires.Before(end) {
			end = b.expires
		}
		window := bnbStopFixtureWindow{service: compositionAppScope, bracketService: compositionAppScope,
			continuousInhibit: b.held(), oldExited: b.oldRetired, successorAbsent: !b.running, expires: end}
		return compositionReceipt{owner: b, epoch: b.epoch, expires: end, decision: decideBNBStopFixture(ctx, window, opening, read)}
	}
	if broker.beginSuccessor([]string{compositionAppScope}, compositionQuotedSuccessor, nil) {
		t.Fatal("approved digest started before probe")
	}
	// The ACL is NOT even a connection fence: an unmediated synthetic
	// old runtime can still connect. The independent PG probe must HOLD.
	rogue := open(bnbPostStopRuntime)
	must(database.CheckRuntime(ctx, rogue, steps))
	found := probe(broker)
	if found.decision != (bnbStopDecision{"BLOCKED", "writer_or_prepared"}) || acl(broker, true, &found) {
		t.Fatalf("unknown old writer permitted restoration: %v", found.decision)
	}
	bnbJoinEqual(t, ctx, reader, narrowACL, featureACL)
	must(rogue.Close())
	checkHistory(frozen)

	// Do not restore an ACL merely because a previous run said CLEAN.
	// Require a same-epoch short-lived decision after actual session drain.
	cleanPost := probe(broker)
	if !cleanPost.admits(broker) {
		t.Fatalf("could not prove exact stopped terminal: %v", cleanPost.decision)
	}
	stale := cleanPost
	stale.expires = time.Now().Add(-time.Second)
	if acl(broker, true, &stale) {
		t.Fatal("expired receipt restored ACL")
	}
	if !acl(broker, true, &cleanPost) {
		t.Fatal("could not restore stock ACL under exact receipt")
	}
	// Approve only app, only expected test digest. The real PG remains
	// alive on the same binding; no Compose start or scope expansion.
	confirmation := probe(broker)
	if broker.beginSuccessor([]string{compositionAppScope, "fixture-pg"}, compositionQuotedSuccessor, &confirmation) ||
		broker.beginSuccessor([]string{compositionAppScope}, "old-or-unapproved-image", &confirmation) ||
		!broker.beginSuccessor([]string{compositionAppScope}, compositionQuotedSuccessor, &confirmation) ||
		broker.beginSuccessor([]string{compositionAppScope}, compositionQuotedSuccessor, &confirmation) {
		t.Fatal("fixture did not admit exactly one same-scope successor")
	}
	next := open(bnbPostStopRuntime)
	must(database.CheckRuntime(ctx, next, steps))
	bnbJoinEqual(t, ctx, next, appRoleOID, `SELECT oid::text FROM pg_roles WHERE rolname=current_user`)
	bnbJoinEqual(t, ctx, next, stockACL, featureACL)
	nextStore := bnbstore.Store{DB: next}
	// A genuine exact Arm after restoring the original role's column and
	// a stock Finish show the successor can continue without an anchor reset.
	must(nextStore.FinishFrontierProbe(ctx, arm(nextStore), nil))
	nextState := baseline()
	if nextState.storage != opening.storage || nextState.bind != opening.bind || nextState.schema != opening.schema {
		t.Fatal("verified anchor/watch/PG/ledger changed")
	}
	checkHistory(frozen)
	must(next.Close())
	t.Log("PASS exact terminal, vanished old writer, single approved synthetic successor, same ACL/OID/cursor and two legacy signed outboxes")

	// New deliberately incomplete fixture epoch. There is no fallback that
	// re-grants on lost controller; old role still cannot Arm even on reconnect.
	lost := closeFixtureBroker("B")
	if !acl(lost, false, nil) {
		t.Fatal("second fixture epoch not started")
	}
	record := lost.marker
	lost = &compositionBroker{marker: record} // fresh controller has no owner epoch
	if lost.held() || acl(lost, true, &cleanPost) || lost.beginSuccessor([]string{compositionAppScope}, compositionQuotedSuccessor, &cleanPost) {
		t.Fatal("controller loss re-opened app or grant")
	}
	retry := open(bnbPostStopRuntime)
	must(database.CheckRuntime(ctx, retry, steps))
	bnbJoinEqual(t, ctx, retry, narrowACL, featureACL)
	rs := bnbstore.Store{DB: retry}
	p, e := rs.Snapshot(ctx)
	must(e)
	if _, e = rs.ArmFrontierProbe(ctx, p); !compositionDenied(e) {
		t.Fatalf("lost controller silently re-enabled Arm: %v", e)
	}
	must(retry.Close())
	checkHistory(frozen)
	t.Log("PASS lost controller did not restore capability or launch; whole-stack/wrong digest and actual unmediated DB writer failed closed")
}
