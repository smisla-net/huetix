package gateway

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

func TestDisposableUSDCSchema18MountedPreview(t *testing.T) {
	testDisposableUSDCMountedDelivery(t, nil, false, deliverLegacyEnrollmentFixtures, usdcPreviewMountedSchema18)
}

// The real mounted buyer status uses PostgreSQL order/observation/settlement
// state. Only the receiving chain evidence and the deliberate test faults
// are synthetic. This fixture never enables a DEV feature or sends money.
func exerciseUSDCSchema18Mounted(t *testing.T, ctx context.Context, r *usdcRuntime, world *usdcRuntimeWorld,
	addr []string, refs [2]string, info func(string) map[string]any) {
	t.Helper()
	if !r.previewDebt || r.preview == nil {
		t.Fatal("schema18 preview did not mount through stock configuration")
	}
	const amount = "12500000000000000000"
	var issued time.Time
	if err := r.db.QueryRowContext(ctx, `SELECT max(created_at) FROM huetix_m0.orders WHERE trade_id IN($1,$2)`, refs[0], refs[1]).Scan(&issued); err != nil {
		t.Fatal(err)
	}
	stamp := max(world.now+1, uint64(issued.Unix()))
	world.setTimed(102, addr[0], amount, stamp)
	if advanced, err := r.observation.Step(ctx); err != nil || !advanced {
		t.Fatal("stage A with exact stock receipt", advanced, err)
	}
	pending, err := r.pending(ctx, "")
	if err != nil || len(pending) != 1 || pending[0].recipient != addr[0] {
		t.Fatal("missing A pending settlement", pending, err)
	}
	// B appears only in the next mined, not-yet-finalized block.
	world.previewFinalized.Store(102)
	world.setTimed(103, addr[1], amount, stamp+1)
	assertNoPreview := func(label string) {
		t.Helper()
		before := world.totalReads.Load()
		if err := r.previewPass(ctx); err != nil || world.totalReads.Load() != before || info(refs[1])["confirmation_state"] != nil {
			t.Fatalf("%s allowed B preview: calls=%d err=%v", label, world.totalReads.Load()-before, err)
		}
	}
	if !r.previewCaughtUp(ctx) || r.previewSettlementIdle(ctx) {
		t.Fatal("fixture must be globally aligned with an active A debt")
	}
	assertNoPreview("known actionable A debt")

	// Establish a genuine process-local A conflict fence while SQL cannot
	// persist the incident; do not set or mock the in-memory map. The
	// fixture migrator DSN has already been validated against the virgin
	// marked database by newUSDCFixtureRuntimeDB.
	mig, err := database.Open(ctx, os.Getenv("HUETIX_USDC_RUNTIME_MIGRATION_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close()
	lock, err := mig.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err = lock.ExecContext(ctx, `LOCK TABLE huetix_m0.usdc_scan_incidents IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	from := "0x" + strings.Repeat("e", 40)
	pad := func(a string) string { return "0x" + strings.Repeat("0", 24) + a[2:] }
	hash := func(n int) string { return fmt.Sprintf("0x%064x", 1000+n) }
	h := scanner.Header{Height: 103, Hash: hash(103), Time: stamp + 1}
	units, _ := new(big.Int).SetString(amount, 10)
	conflict := scanner.Event{ChainID: 56, TxHash: pending[0].key.TxHash, Ordinal: pending[0].key.Ordinal, Contract: usdcstore.Contract,
		Topics: []string{scanner.Transfer, pad(from), pad(addr[0])}, Data: fmt.Sprintf("0x%064x", units), RawAmount: amount,
		From: from, Recipient: addr[0], BlockHeight: h.Height, BlockHash: h.Hash, BlockTime: h.Time, GlobalIndex: 12}
	heldCtx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	err = r.observation.store.CommitObservations(heldCtx, []scanner.Cursor{{Recipient: addr[0], Height: 102, Hash: hash(102)}}, h, []scanner.Event{conflict}, true)
	cancel()
	var opened *usdcstore.PendingCanonicalConflict
	if !errors.As(err, &opened) || !r.fence.Blocked(addr[0]) || r.fence.Blocked(addr[1]) {
		t.Fatal("expected exact A-only transient hold after durable incident write timed out", err)
	}
	checkA := func(incident bool) {
		t.Helper()
		var watchHeld, inboxHeld bool
		if err := r.db.QueryRowContext(ctx, `SELECT w.incident,d.incident FROM huetix_m0.usdc_scan_cursors w
		 JOIN huetix_m0.usdc_preview_debt d USING(recipient) WHERE w.recipient=$1`, addr[0]).Scan(&watchHeld, &inboxHeld); err != nil || watchHeld != incident || inboxHeld != incident {
			t.Fatalf("A debt/hold lost in projection: watch=%v debt=%v want=%v (%v)", watchHeld, inboxHeld, incident, err)
		}
	}
	checkA(false)
	if !r.previewSettlementIdle(ctx) {
		t.Fatal("ineligible isolated A debt hid B even on schema18")
	}
	// Deliberately move ONLY the disposable A watch. The worker still has
	// the prior B proof, so debt is idle even while the global gate rejects.
	setA := func(height int, hash string) {
		t.Helper()
		if _, err := r.db.ExecContext(ctx, `UPDATE huetix_m0.usdc_scan_cursors SET height=$2,block_hash=$3 WHERE recipient=$1`, addr[0], height, hash); err != nil {
			t.Fatal(err)
		}
	}
	setA(101, hash(101))
	if r.previewCaughtUp(ctx) || !r.previewSettlementIdle(ctx) {
		t.Fatal("behind A must fail the global gate independently of debt")
	}
	assertNoPreview("behind A with transient hold")
	setA(102, hash(998)) // at the right height but from an unverified branch
	if r.previewCaughtUp(ctx) || !r.previewSettlementIdle(ctx) {
		t.Fatal("unknown A checkpoint must fail global gate independently of debt")
	}
	assertNoPreview("different exact hash for A with transient hold")
	setA(102, hash(102))
	if !r.previewCaughtUp(ctx) || !r.previewSettlementIdle(ctx) {
		t.Fatal("original aligned whole cohort was not restored")
	}
	before := world.totalReads.Load()
	if err = r.previewPass(ctx); err != nil || world.totalReads.Load()-before != 6 {
		t.Fatal("B advisory read did not reopen at exact aligned head", world.totalReads.Load()-before, err)
	}
	if a, b := info(refs[0]), info(refs[1]); a["status"] != float64(1) || a["confirmation_state"] != nil ||
		b["status"] != float64(1) || b["confirmation_state"] != "confirming" || b["actual_amount_raw"] != amount || b["token"] != addr[1] {
		t.Fatal("wrong stock HTTP preview projection", a, b)
	}
	checkA(false)
	checkAmounts := func(effects, outbox, inbox int) {
		t.Helper()
		var ef, cb, in int
		err := r.db.QueryRowContext(ctx, `SELECT
		 (SELECT count(*) FROM huetix_m0.payment_effects),
		 (SELECT count(*) FROM huetix_m0.callback_outbox),
		 (SELECT count(*) FROM huetix_m0.usdc_inbox)`).Scan(&ef, &cb, &in)
		if err != nil || ef != effects || cb != outbox || in != inbox {
			t.Fatalf("effects/outbox/inbox=%d/%d/%d want %d/%d/%d (%v)", ef, cb, in, effects, outbox, inbox, err)
		}
	}
	checkAmounts(0, 0, 1)
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	// The ordinary worker converts A's pending proof to a durable scoped
	// hold and stages B's now-finalized transfer. Preview created no effects.
	world.previewFinalized.Store(0)
	if advanced, err := r.observation.Step(ctx); err != nil || !advanced {
		t.Fatal("ordinary B finalized after reconciliation", advanced, err)
	}
	checkA(true)
	consumer := usdcstore.Consumer{DB: r.db, Fence: r.fence}
	for range 2 {
		if _, cooldown, err := r.settleBatch(ctx, consumer, "", 4); err != nil || !cooldown.IsZero() {
			t.Fatal("stock B settlement or replay", cooldown, err)
		}
	}
	checkAmounts(1, 1, 2)
	var paidB bool
	if err = r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM huetix_m0.payment_effects e
	 JOIN huetix_m0.callback_outbox b USING(event_id,project_id,trade_id) WHERE e.trade_id=$1 AND octet_length(b.signed_body)>0)
	 AND NOT EXISTS(SELECT FROM huetix_m0.usdc_preview_debt WHERE recipient=$2)`, refs[1], addr[1]).Scan(&paidB); err != nil || !paidB {
		t.Fatal("B's exact effect/frozen callback or retired debt missing", paidB, err)
	}
	if a, b := info(refs[0]), info(refs[1]); a["status"] != float64(1) || b["status"] != float64(2) || b["confirmation_state"] != nil {
		t.Fatal("mistaken paid projection", a, b)
	}
	checkA(true)
	t.Log("schema18 stock preview ON: active debt zero RPC; globally behind/wrong-anchor A zero RPC even when held; aligned held A lets B confirm, then B Paid/outbox once and A retained")
}
