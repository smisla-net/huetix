package gateway

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

// Exercise the exact order + sidecar + reservation transaction with no row
// in the ordinary Ethereum watch for this address. This fixture does not mount
// issuance, enable a method, fetch RPC, or pay an invoice.
func TestEthereumDelegatedOnlyWatchPG(t *testing.T) {
	ctx, migrate, db := ethereumFixturePG(t)
	if err := database.Migrate(ctx, migrate, "eth_fixture_runtime", EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)); err != nil {
		t.Fatal(err)
	}
	const (
		project    = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		enrollment = "only_delegated"
		recipient  = "0x1111111111111111111111111111111111111111"
	)
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	pgError := func(err error, code, constraint string) {
		t.Helper()
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != code || (constraint != "" && pe.ConstraintName != constraint) {
			t.Fatalf("want PG %s/%s, got %v", code, constraint, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	run(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')`, project)
	run(`INSERT INTO huetix_m0.eth_recipients(project_id,recipient_hex,recipient_display) VALUES($1,$2,$2)`, project, recipient)
	run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile)
 VALUES($1,1,'https://recipient.example.test/hook','fixture-only-key','epusdt-ethereum-v1')`, project)
	run(`INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code)
 VALUES($1,$2,$3,$4)`, enrollment, project, recipient, "0xef0100"+strings.Repeat("d", 40))

	const order = `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
 quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,eth_recipient_hex,
 eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile,eth_delegated_enrollment_id)
 VALUES($1,$2,$1,$3,$4::text::numeric,0.10,$5,$6,$7,'https://checkout.example.test/pay/fixture',1,$7,$8,'waiting',
 $9,$9,100,$10::text::numeric,$11::text::numeric,0,$11::text::numeric,'epusdt-ethereum-v1',$12)`
	args := func(trade, method string, opt any) []any {
		raw, policy, quote, rate, base := "100000", "ethereum-token-cent-allocation-v1", ethrail.USDTQuote, "1", "0.10"
		if method == ethrail.USDC {
			quote = ethrail.USDCQuote
		}
		if method == ethrail.Native {
			raw, policy, quote, rate, base = "50000000000000", "ethereum-native-micro-allocation-v1", ethrail.NativeQuote, "2000", "0.00005"
		}
		return []any{trade, project, method, raw, policy, quote, now, now.Add(20 * time.Minute), recipient, rate, base, opt}
	}
	const sidecar = `INSERT INTO huetix_m0.eth_delegated_order(trade_id,project_id,recipient_hex,raw,enrollment_id)
 SELECT trade_id,project_id,eth_recipient_hex,payable_raw,eth_delegated_enrollment_id FROM huetix_m0.orders WHERE trade_id=$1`
	for _, method := range []string{ethrail.Native, ethrail.USDT, ethrail.USDC} {
		_, err := db.ExecContext(ctx, order, args("no-watch-"+method, method, nil)...)
		pgError(err, "23503", "eth_order_legacy_watch_fk")
	}
	for _, method := range []string{ethrail.USDT, ethrail.USDC} {
		_, err := db.ExecContext(ctx, order, args("misclassified-"+method, method, enrollment)...)
		pgError(err, "23514", "")
	}

	// An enrollment is not enough: persistence also needs a delegated watch
	// and an exact order sidecar. The deferred FK cannot be elided on COMMIT.
	pgError(func() error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, order, args("without-own-watch", ethrail.Native, enrollment)...); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, sidecar, "without-own-watch")
		return err
	}(), "23503", "eth_delegated_order_enrollment_id_fkey")
	run(`INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time)
 VALUES($1,100,100,$2,$3)`, enrollment, ethFixtureHash(100), now.Unix())
	_, err := db.ExecContext(ctx, order, args("without-sidecar", ethrail.Native, enrollment)...)
	pgError(err, "23503", "eth_delegated_order_fk")

	const trade = "first-delegated-only"
	func() {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, order, args(trade, ethrail.Native, enrollment)...); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, sidecar, trade); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_amount_reservations(method,recipient_hex,payable_raw,project_id,trade_id,expires_at,reserved_until)
 SELECT method,eth_recipient_hex,payable_raw,project_id,trade_id,expires_at,expires_at+interval '30 minutes'
 FROM huetix_m0.orders WHERE trade_id=$1`, trade); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}()
	var onlyDelegated bool
	if err = db.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM huetix_m0.orders o JOIN huetix_m0.eth_delegated_order d USING(trade_id)
 JOIN huetix_m0.eth_delegated_watch w USING(enrollment_id)
 JOIN huetix_m0.eth_amount_reservations r USING(trade_id)
 WHERE o.trade_id=$1 AND o.eth_recipient_hex=$2 AND o.eth_delegated_enrollment_id=w.enrollment_id
 AND o.eth_legacy_watch_method IS NULL AND o.status='waiting' AND r.payable_raw=50000000000000)
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch WHERE recipient_hex=$2)`, trade, recipient).Scan(&onlyDelegated); err != nil || !onlyDelegated {
		t.Fatal("delegated-only order failed or created synthetic legacy watch", onlyDelegated, err)
	}

	for _, method := range []string{ethrail.USDT, ethrail.USDC} {
		run(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash) VALUES($1,$2,100,100,$3)`, method, recipient, ethFixtureHash(100))
		run(order, args("legacy-"+method, method, nil)...)
	}
	_, err = db.ExecContext(ctx, order, args("still-no-plain-watch", ethrail.Native, nil)...)
	pgError(err, "23503", "eth_order_legacy_watch_fk")
	run(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash,native_cursor_time)
 VALUES('ethereum.eth',$1,100,100,$2,$3)`, recipient, ethFixtureHash(100), now.Unix())
	run(order, args("legacy-native", ethrail.Native, nil)...)
	t.Log("delegated-only invoice/sidecar/reservation persist; plain ETH and both ERC-20 methods still require their own regular method watch")
}
