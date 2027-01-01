package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

const testOwnersSchema = `
CREATE SCHEMA huetix_m0;
CREATE TABLE huetix_m0.projects (
    id text PRIMARY KEY, current_address text, callback_version bigint
);
CREATE TABLE huetix_m0.recipients (
    address text PRIMARY KEY, project_id text NOT NULL REFERENCES huetix_m0.projects(id),
    start_height bigint, UNIQUE (project_id, address)
);
CREATE TABLE huetix_m0.callback_versions (
    project_id text NOT NULL REFERENCES huetix_m0.projects(id), version bigint NOT NULL,
    PRIMARY KEY (project_id, version)
);
INSERT INTO huetix_m0.projects VALUES
    ('A', '0x1111111111111111111111111111111111111111', 1),
    ('B', '0x2222222222222222222222222222222222222222', 1);
INSERT INTO huetix_m0.recipients VALUES
    ('0x1111111111111111111111111111111111111111', 'A', 100),
    ('0x2222222222222222222222222222222222222222', 'B', 200);
INSERT INTO huetix_m0.callback_versions VALUES ('A', 1), ('B', 1);
`

// OpenIsolatedOrdersPostgres is shared with the external history tests.
// Keeping those tests external avoids importing settlement back into orderstore.
// The DSN must belong to a disposable local PostgreSQL fixture. Each run
// creates its own randomly named DB so another check can share the cluster.
func OpenIsolatedOrdersPostgres(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("HUETIX_SIMPLE_M0_TEST_DSN for a disposable PostgreSQL cluster is required")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid disposable PG DSN")
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = admin.Close() })
	dbName := "m0_orders_" + randomTradeID()
	name := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP DATABASE "+name); err != nil {
			t.Errorf("remove isolated database: %v", err)
		}
	})
	config.Database = dbName
	db := stdlib.OpenDB(*config)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, testOwnersSchema+SchemaSQL+scanner.SchemaSQL); err != nil {
		t.Fatalf("install schema: %v", err)
	}
	return db
}

func TestCentOrdersPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := OpenIsolatedOrdersPostgres(t, ctx)
	store := &Store{
		DB: db,
		Quote: func(context.Context) (Quote, error) {
			return Quote{RateUSDPerUSDT: "1", SourceVersion: "synthetic-m0-test", ObservedAt: time.Now().UTC()}, nil
		},
		Ready:          func(context.Context, string) (bool, error) { return true, nil },
		CheckoutOrigin: "https://checkout.example.test",
	}
	create := func(project, external, price string) Order {
		t.Helper()
		o, created, err := store.Create(ctx, project, Intent{ExternalOrderID: external, PriceUSD: price})
		if err != nil || !created {
			t.Fatalf("%s/%s: create %t, error %v", project, external, created, err)
		}
		return o
	}
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
		SELECT address,start_height,'0x'||repeat('a',64),true FROM huetix_m0.recipients`)
	intent := Intent{ExternalOrderID: "demo-42", PriceUSD: "12.30"}
	a, b := create("A", intent.ExternalOrderID, intent.PriceUSD), create("B", intent.ExternalOrderID, intent.PriceUSD)
	if a.TradeID == b.TradeID || a.Recipient == b.Recipient || a.PayableUSDT != "12.30" ||
		b.PayableUSDT != "12.30" || a.PayableRaw != "12300000000000000000" || a.StartHeight != 100 ||
		b.StartHeight != 200 || a.ExpiresAt.Sub(a.CreatedAt) != invoiceTTL || a.CreatedAt.Nanosecond() != 0 {
		t.Fatalf("A/B contract: %+v, %+v", a, b)
	}
	saved, err := store.GetByTradeID(ctx, a.TradeID)
	if err != nil || saved != a {
		t.Fatalf("buyer lookup: %+v, %v", saved, err)
	}
	noRPC := &Store{DB: db, CheckoutOrigin: "https://renamed.example.test"}
	intent.PriceUSD = "12.3"
	replay, created, err := noRPC.Create(ctx, "A", intent)
	if err != nil || created || replay != a {
		t.Fatalf("saved result independent of current configuration: %+v %t %v", replay, created, err)
	}
	if _, _, err := noRPC.Create(ctx, "A", Intent{ExternalOrderID: intent.ExternalOrderID, PriceUSD: "12.31"}); !errors.Is(err, ErrIntentConflict) {
		t.Fatalf("changed normalized intent: %v", err)
	}

	mustExec(`UPDATE huetix_m0.orders SET status = 'paid' WHERE trade_id = $1`, a.TradeID)
	second := create("A", "concurrent-window", intent.PriceUSD)
	if second.Recipient != a.Recipient || second.AdjustmentUSDT != "0.01" || second.PayableUSDT != "12.31" {
		t.Fatalf("paid retains amount reservation: %+v", second)
	}
	mustExec(`UPDATE huetix_m0.orders SET status = 'cancelled' WHERE trade_id = $1`, second.TradeID)
	third := create("A", "after-cancel", intent.PriceUSD)
	if third.PayableUSDT != "12.32" {
		t.Fatalf("cancelled retains amount reservation: %+v", third)
	}

	concurrent := func(ids ...string) []Order {
		t.Helper()
		type result struct {
			order   Order
			created bool
			err     error
		}
		gate := make(chan struct{})
		atQuote := make(chan struct{}, len(ids))
		twoSessions := *store
		twoSessions.Quote = func(ctx context.Context) (Quote, error) {
			atQuote <- struct{}{}
			select {
			case <-gate:
				return store.Quote(ctx)
			case <-ctx.Done():
				return Quote{}, ctx.Err()
			}
		}
		collected := make(chan result, len(ids))
		for _, id := range ids {
			go func() {
				o, created, err := twoSessions.Create(ctx, "A", Intent{ExternalOrderID: id, PriceUSD: "50"})
				collected <- result{o, created, err}
			}()
		}
		for range ids {
			select {
			case <-atQuote:
			case r := <-collected:
				t.Fatalf("create ended before concurrent issuance: %v", r.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		close(gate)
		results := make([]Order, 0, len(ids))
		newCount := 0
		for range ids {
			r := <-collected
			if r.err != nil {
				t.Fatalf("concurrent create: %v", r.err)
			}
			if r.created {
				newCount++
			}
			results = append(results, r.order)
		}
		wantNew := 2
		if ids[0] == ids[1] {
			wantNew = 1
		}
		if newCount != wantNew {
			t.Fatalf("new count %d, want %d", newCount, wantNew)
		}
		return results
	}
	pair := concurrent("parallel-a", "parallel-b")
	if pair[0].PayableRaw == pair[1].PayableRaw || pair[0].TradeID == pair[1].TradeID {
		t.Fatalf("two concurrent orders share a reservation: %+v", pair)
	}
	duplicate := concurrent("same-key", "same-key")
	if duplicate[0] != duplicate[1] {
		t.Fatalf("concurrent same intent returned different orders: %+v", duplicate)
	}
	for i := 3; i <= 100; i++ {
		o := create("A", fmt.Sprintf("capacity-%03d", i), intent.PriceUSD)
		if i == 100 && (o.AdjustmentUSDT != "1.00" || o.PayableUSDT != "13.30") {
			t.Fatalf("last legal candidate: %+v", o)
		}
	}
	if _, _, err := store.Create(ctx, "A", Intent{ExternalOrderID: "capacity-retry", PriceUSD: intent.PriceUSD}); !errors.Is(err, ErrAmountCapacity) {
		t.Fatalf("capacity must be exhausted: %v", err)
	}
	if _, err := store.Get(ctx, "A", "capacity-retry"); !errors.Is(err, ErrMissing) {
		t.Fatalf("exhaustion consumed key: %v", err)
	}

	mustExec(`UPDATE huetix_m0.orders SET created_at = created_at - interval '2 hours', expires_at = expires_at - interval '2 hours' WHERE trade_id = $1`, a.TradeID)
	mustExec(`UPDATE huetix_m0.amount_reservations SET expires_at = expires_at - interval '2 hours' WHERE trade_id = $1`, a.TradeID)
	reused := create("A", "capacity-retry", intent.PriceUSD)
	if reused.PayableRaw != a.PayableRaw || reused.Recipient != a.Recipient || reused.TradeID == a.TradeID {
		t.Fatalf("expired reservation was not reusable: %+v", reused)
	}

	legacy := create("B", "historical-policy", "23.00")
	mustExec(`UPDATE huetix_m0.orders SET amount_policy = 'legacy-half-up18', base_usdt = NULL, adjustment_usdt = NULL WHERE trade_id = $1`, legacy.TradeID)
	mustExec(`DELETE FROM huetix_m0.amount_reservations WHERE trade_id = $1`, legacy.TradeID)
	next := create("B", "current-policy", "23.00")
	if next.PayableUSDT != "23.01" {
		t.Fatalf("active historical amount was not respected: %+v", next)
	}
	old, err := store.Get(ctx, "B", "historical-policy")
	if err != nil || old.AmountPolicy != "legacy-half-up18" || old.PayableRaw != legacy.PayableRaw {
		t.Fatalf("legacy order was modified: %+v, %v", old, err)
	}
	if _, err := store.Get(ctx, "A", "historical-policy"); !errors.Is(err, ErrMissing) {
		t.Fatalf("tenant isolation: %v", err)
	}

	// Refuse only the reserve insert, after the order insert has succeeded.
	// Both rows belong to the same transaction and the retry owns the same key.
	mustExec(`ALTER TABLE huetix_m0.amount_reservations ADD CONSTRAINT fixture_reject_reserve
        CHECK (payable_raw <> 79000000000000000000)`)
	if _, _, err := store.Create(ctx, "B", Intent{ExternalOrderID: "rollback-retry", PriceUSD: "79"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed reservation insert: %v", err)
	}
	if _, err := store.Get(ctx, "B", "rollback-retry"); !errors.Is(err, ErrMissing) {
		t.Fatalf("partial order survived rollback: %v", err)
	}
	mustExec(`ALTER TABLE huetix_m0.amount_reservations DROP CONSTRAINT fixture_reject_reserve`)
	if recovered := create("B", "rollback-retry", "79"); recovered.PayableUSDT != "79.00" {
		t.Fatalf("rollback consumed amount slot: %+v", recovered)
	}

	const rotatedAddress = "0x3333333333333333333333333333333333333333"
	mustExec(`INSERT INTO huetix_m0.recipients VALUES ($1, 'B', NULL)`, rotatedAddress)
	rotating := *store
	rotating.Ready = func(_ context.Context, address string) (bool, error) {
		if address != b.Recipient {
			t.Fatalf("readiness used wrong recipient: %s", address)
		}
		mustExec(`UPDATE huetix_m0.projects SET current_address = $1 WHERE id = 'B'`, rotatedAddress)
		return true, nil
	}
	if _, _, err := rotating.Create(ctx, "B", Intent{ExternalOrderID: "address-rotation", PriceUSD: "1"}); !errors.Is(err, ErrPaymentNotReady) {
		t.Fatalf("old recipient readiness authorized rotated address: %v", err)
	}
	rotating.Ready = func(_ context.Context, address string) (bool, error) {
		return address == rotatedAddress, nil
	}
	if _, _, err := rotating.Create(ctx, "B", Intent{ExternalOrderID: "address-rotation", PriceUSD: "1"}); !errors.Is(err, ErrPaymentNotReady) {
		t.Fatalf("unregistered recipient authorized by runtime readiness: %v", err)
	}
	mustExec(`UPDATE huetix_m0.recipients SET start_height = 300 WHERE address = $1`, rotatedAddress)
	if _, _, err := rotating.Create(ctx, "B", Intent{ExternalOrderID: "address-rotation", PriceUSD: "1"}); !errors.Is(err, ErrPaymentNotReady) {
		t.Fatalf("start height alone authorized issuance without a durable cursor: %v", err)
	}
	mustExec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
		VALUES($1,302,'0x'||repeat('b',64),true)`, rotatedAddress)
	rotated, created, err := rotating.Create(ctx, "B", Intent{ExternalOrderID: "address-rotation", PriceUSD: "1"})
	if err != nil || !created || rotated.Recipient != rotatedAddress || rotated.StartHeight != 300 {
		t.Fatalf("create after recipient registered: %+v %t %v", rotated, created, err)
	}
	oldB, err := noRPC.Get(ctx, "B", intent.ExternalOrderID)
	if err != nil || oldB != b {
		t.Fatalf("existing B invoice changed on recipient rotation: %+v %v", oldB, err)
	}
}
