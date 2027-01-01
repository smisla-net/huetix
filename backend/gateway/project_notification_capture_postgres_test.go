package gateway

import (
	"context"
	"database/sql"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/notificationcapture"
)

func TestProjectCaptureNormalMountedPG(t *testing.T) {
	runEthereumUSDTMounted(t, &projectCaptureFixture{mode: "normal"})
}
func TestProjectCaptureLockedMountedPG(t *testing.T) {
	runEthereumUSDTMounted(t, &projectCaptureFixture{mode: "locked"})
}
func TestProjectCaptureBrokenMountedPG(t *testing.T) {
	runEthereumUSDTMounted(t, &projectCaptureFixture{mode: "broken"})
}

type projectCaptureFixture struct {
	mode  string
	lock  *sql.Tx
	since time.Time
}

func captureNetworkPrefix() []database.Step {
	return append(EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true), USDCPreviewDebtMigration())
}

func (f *projectCaptureFixture) configure(t *testing.T, ctx context.Context, m, db *sql.DB, p [2]string) {
	t.Helper()
	hookIDs := func() string {
		var ids string
		if err := m.QueryRowContext(ctx, `SELECT coalesce(string_agg(t.oid::text,',' ORDER BY t.tgname),'')
          FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
          WHERE n.nspname='huetix_m0' AND (c.relname,t.tgname) IN (
             ('orders','project_notification_order'),('payment_effects','project_notification_paid'))`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	apply := func(enabled bool) {
		if err := notificationcapture.Configure(ctx, m, "eth_fixture_runtime", enabled, captureNetworkPrefix()); err != nil {
			t.Fatal("capture configure", enabled, err)
		}
	}
	prepare := func() {
		if err := notificationcapture.Prepare(ctx, m, "eth_fixture_runtime", captureNetworkPrefix()); err != nil {
			t.Fatal("capture schema-only preparation", err)
		}
	}
	apply(false) // Fresh pause remains a no-op.
	// Preparation is safe under a lock incompatible with source trigger DDL.
	blocker, err := m.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err = blocker.ExecContext(ctx, `LOCK TABLE huetix_m0.orders,huetix_m0.payment_effects IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	prepare()
	if err = blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if ids := hookIDs(); ids != "" {
		t.Fatal("fresh preparation attached source triggers")
	}
	prepare() // Recorded schema exists and is still OFF.
	if ids := hookIDs(); ids != "" {
		t.Fatal("repeated preparation attached source triggers")
	}
	apply(true)
	active := hookIDs()
	if !strings.Contains(active, ",") {
		t.Fatal("expected both active hooks")
	}
	prepare()
	if ids := hookIDs(); ids != active {
		t.Fatal("preparation changed existing source triggers")
	}
	apply(false)
	prepare()
	if hookIDs() != "" {
		t.Fatal("preparation reenabled explicitly paused hooks")
	}
	apply(true)
	apply(true)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM huetix_m0.schema_migrations`).Scan(&n); err != nil || n != 16 {
		t.Fatal("capture promoted a network schema", n, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO huetix_notify.project_bindings VALUES($1,'invoice.created',1,'staff',1),($1,'invoice.created',2,'bookkeeping',1),($1,'payment.confirmed',1,'staff',1)`, p[0]); err != nil {
		t.Fatal(err)
	}
	if f.mode == "locked" {
		tx, err := m.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.lock = tx
		t.Cleanup(func() { _ = tx.Rollback() })
		if _, err = tx.ExecContext(ctx, `LOCK TABLE huetix_notify.project_intents IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
	} else if f.mode == "broken" {
		if _, err := m.ExecContext(ctx, `ALTER TABLE huetix_notify.project_bindings RENAME TO capture_fixture_missing`); err != nil {
			t.Fatal(err)
		}
	}
	f.since = time.Now()
}
func (f *projectCaptureFixture) beforeSettlement(t *testing.T, ctx context.Context, db *sql.DB, p [2]string) {
	t.Helper()
	if f.mode != "normal" {
		return
	}
	var created, bad int
	if err := db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE event_kind<>'invoice.created' OR project_id<>$1 OR revision<>1) FROM huetix_notify.project_intents`, p[0]).Scan(&created, &bad); err != nil || created != 2 || bad != 0 {
		t.Fatalf("capture before settlement rows=%d bad=%d err=%v", created, bad, err)
	}
	// Editing while the order is pending does NOT reroute existing intents;
	// activating B now must never replay its earlier committed invoice.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM huetix_notify.project_bindings WHERE project_id=$1`, p[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_notify.project_bindings VALUES($1,'payment.confirmed',1,'new-staff',2),($2,'invoice.created',1,'foreign',3)`, p[0], p[1]); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
func (f *projectCaptureFixture) check(t *testing.T, ctx context.Context, m, db *sql.DB, p, trades [2]string) {
	t.Helper()
	if f.lock != nil {
		if err := f.lock.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	if f.mode == "broken" {
		if _, err := m.ExecContext(ctx, `ALTER TABLE huetix_notify.capture_fixture_missing RENAME TO project_bindings`); err != nil {
			t.Fatal(err)
		}
	}
	var total, orders, events, oldCreated, freshPaid, wrong int
	err := db.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT order_ref),count(DISTINCT event_ref),
     count(*) FILTER(WHERE event_kind='invoice.created' AND destination_id IN ('staff','bookkeeping') AND revision=1),
     count(*) FILTER(WHERE event_kind='payment.confirmed' AND destination_id='new-staff' AND revision=2),
     count(*) FILTER(WHERE project_id<>$1 OR amount_raw<>100000 OR method<>'usdt.erc20' OR occurred_at IS NULL
     OR order_ref IN ($2,$3) OR event_ref IN ($2,$3)) FROM huetix_notify.project_intents`, p[0], trades[0], trades[1]).Scan(&total, &orders, &events, &oldCreated, &freshPaid, &wrong)
	if err != nil {
		t.Fatal(err)
	}
	if f.mode == "normal" {
		if total != 3 || orders != 1 || events != 2 || oldCreated != 2 || freshPaid != 1 || wrong != 0 {
			t.Fatal("wrong frozen capture", total, orders, events, oldCreated, freshPaid, wrong)
		}
	} else if total != 0 {
		t.Fatal("fault replayed a missing historical notice", total)
	}
	if _, err = db.ExecContext(ctx, `DELETE FROM huetix_notify.project_intents`); err == nil {
		t.Fatal("runtime could delete immutable notification source")
	}
	if err = notificationcapture.Configure(ctx, m, "eth_fixture_runtime", false, captureNetworkPrefix()); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: issued A/B; A=1 shop credit, B=0, signed callback accepted after lost ACK; source intents=%d; hold-to-completion=%s", f.mode, total, time.Since(f.since).Round(time.Millisecond))
}
