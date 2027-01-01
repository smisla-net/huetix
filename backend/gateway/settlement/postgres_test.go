package settlement

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Use independent PostgreSQL sessions to test the settlement transaction.
// Set HUETIX_SIMPLE_R5_TEST_SOCKET to an otherwise empty local r5test socket.
func TestPostgresAtomicAndRecovery(t *testing.T) {
	socket := os.Getenv("HUETIX_SIMPLE_R5_TEST_SOCKET")
	if socket == "" {
		t.Skip("disposable local PostgreSQL not configured")
	}
	if !strings.HasPrefix(socket, "/") || strings.ContainsAny(socket, " \t\r\n'\\") {
		t.Fatal("expected plain local socket directory")
	}
	dsn := "host=" + socket + " database=r5test user=postgres sslmode=disable"
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	var fresh bool
	if err = db.QueryRowContext(ctx, "SELECT current_database()='r5test' AND inet_server_addr() IS NULL AND to_regnamespace('huetix_m0') IS NULL").Scan(&fresh); err != nil || !fresh {
		t.Fatalf("requires new isolated database: %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA huetix_m0;
 CREATE TABLE huetix_m0.recipients(address text PRIMARY KEY,project_id text NOT NULL,start_height bigint);
 CREATE TABLE huetix_m0.callback_versions(project_id text,version bigint,destination text NOT NULL,signing_key text NOT NULL,PRIMARY KEY(project_id,version));
 CREATE TABLE huetix_m0.orders(trade_id text PRIMARY KEY,project_id text NOT NULL,external_order_id text NOT NULL,chain_id bigint NOT NULL,token_contract text NOT NULL,recipient text NOT NULL,payable_raw numeric NOT NULL CONSTRAINT r5_integral_raw CHECK (payable_raw > 0 AND payable_raw = trunc(payable_raw)),price_usd numeric NOT NULL,payable_usdt numeric NOT NULL,amount_policy text NOT NULL,start_height bigint NOT NULL,created_at timestamptz NOT NULL,expires_at timestamptz NOT NULL,callback_version bigint NOT NULL,status text NOT NULL,UNIQUE(project_id,external_order_id),FOREIGN KEY(project_id,callback_version) REFERENCES huetix_m0.callback_versions(project_id,version));
 CREATE TABLE huetix_m0.inbox(chain_id bigint,tx_hash text,ordinal bigint,contract text,recipient text,raw_amount numeric(78,0),block_height bigint,block_time bigint,tx_index bigint DEFAULT 0,incident boolean NOT NULL DEFAULT false,state text DEFAULT 'pending',PRIMARY KEY(chain_id,tx_hash,ordinal));`)
	exec(SchemaSQL)
	// The migrator owns tables. Payment sessions use a distinct login that can
	// only read/insert callback versions and update the mutable state columns.
	role := "r5_test_runtime_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	exec("CREATE ROLE " + role + " LOGIN NOSUPERUSER NOINHERIT NOCREATEDB NOCREATEROLE")
	defer func() {
		if _, er := db.Exec("DROP OWNED BY " + role + "; DROP ROLE " + role); er != nil {
			t.Errorf("clean up disposable role: %v", er)
		}
	}()
	exec("GRANT USAGE ON SCHEMA huetix_m0 TO " + role)
	exec("GRANT SELECT,UPDATE(start_height) ON huetix_m0.recipients TO " + role)
	exec("GRANT SELECT,INSERT ON huetix_m0.callback_versions TO " + role)
	exec("GRANT SELECT,UPDATE(status) ON huetix_m0.orders TO " + role)
	exec("GRANT SELECT,UPDATE(state) ON huetix_m0.inbox TO " + role)
	exec("GRANT SELECT,INSERT ON huetix_m0.payment_effects,huetix_m0.callback_outbox,huetix_m0.settlement_results TO " + role)
	openRuntime := func() *sql.DB {
		t.Helper()
		pool, er := sql.Open("pgx", "host="+socket+" database=r5test user="+role+" sslmode=disable")
		if er != nil {
			t.Fatal(er)
		}
		return pool
	}
	pay, cold := openRuntime(), openRuntime()
	defer pay.Close()
	defer cold.Close()
	e, o := vector()
	ea := e
	ob := o
	ob.TradeID = "trade-b"
	ob.ProjectID = "shop-b"
	ob.Recipient = "0x" + strings.Repeat("33", 20)
	eb := ea
	eb.Key.Ordinal++
	eb.Recipient = ob.Recipient
	insertOrder := func(o Order, state string) {
		t.Helper()
		exec("INSERT INTO huetix_m0.recipients VALUES ($1,$2,$3)", o.Recipient, o.ProjectID, o.FirstHeight)
		exec("INSERT INTO huetix_m0.callback_versions VALUES ($1,1,$2,$3)", o.ProjectID, "https://"+o.ProjectID+".example/pay", "synthetic-"+o.ProjectID)
		exec(`INSERT INTO huetix_m0.orders VALUES($1,$2,$3,56,$4,$5,$6,$7,$8,$9,$10,$11,$12,1,$13)`, o.TradeID, o.ProjectID, o.ExternalID, o.Contract, o.Recipient, o.RawAmount, o.PriceUSD, o.FinalUSDT, CentPolicy, o.FirstHeight, o.CreatedAt, o.ExpiresAt, state)
	}
	insert := func(e Event) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,recipient,raw_amount,block_height,block_time) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, e.Key.ChainID, e.Key.TxHash, e.Key.Ordinal, e.Contract, e.Recipient, e.RawAmount, e.BlockHeight, e.BlockTime)
	}
	count := func(tab, p string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0."+tab+" WHERE project_id=$1", p).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	status := func(trade string) string {
		t.Helper()
		var s string
		if err := db.QueryRowContext(ctx, "SELECT status FROM huetix_m0.orders WHERE trade_id=$1", trade).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	frozen := func(_ context.Context, _ Event, o Order, secret []byte) ([]byte, error) {
		if string(secret) != "synthetic-"+o.ProjectID {
			return nil, errors.New("wrong project callback version")
		}
		return []byte("synthetic-body:" + o.ProjectID + ":" + o.FinalUSDT), nil
	}
	w, _ := NewWorker(pay, frozen)
	w2, _ := NewWorker(cold, frozen)
	insertOrder(o, "waiting")
	insertOrder(ob, "waiting")
	for _, q := range []string{
		"UPDATE huetix_m0.callback_versions SET destination=destination WHERE project_id=$1",
		"DELETE FROM huetix_m0.callback_versions WHERE project_id=$1",
	} {
		_, er := pay.ExecContext(ctx, q, o.ProjectID)
		var pe *pgconn.PgError
		if !errors.As(er, &pe) || pe.Code != "42501" {
			t.Fatalf("runtime must not mutate a version, want SQLSTATE 42501; got %v", er)
		}
	}
	// The PG adapter never signs a decimal amount inconsistent with its
	// saved base units. Quarantine this order's event without blocking others.
	exec(`INSERT INTO huetix_m0.orders SELECT 'trade-corrupt',project_id,'bad-quote',chain_id,token_contract,recipient,12320000000000000000,price_usd,12.31,amount_policy,start_height,created_at,expires_at,callback_version,'waiting' FROM huetix_m0.orders WHERE trade_id=$1`, o.TradeID)
	badEvent := ea
	badEvent.Key.Ordinal = 9
	badEvent.RawAmount = "12320000000000000000"
	insert(badEvent)
	badResult, badErr := w.Process(ctx, badEvent.Key)
	if badErr != nil || badResult.Disposition != InconsistentQuote || badResult.TradeID != "trade-corrupt" || status("trade-corrupt") != "waiting" || count("payment_effects", o.ProjectID) != 0 || count("callback_outbox", o.ProjectID) != 0 {
		t.Fatal("inconsistent saved decimal was not quarantined", badResult, badErr)
	}
	var badState string
	if er := db.QueryRowContext(ctx, "select state from huetix_m0.inbox where tx_hash=$1 and ordinal=9", badEvent.Key.TxHash).Scan(&badState); er != nil || badState != "review" {
		t.Fatal("missing durable review", er)
	}
	insert(ea)
	start := make(chan struct{})
	out := make(chan error, 2)
	var wg sync.WaitGroup
	for _, wk := range []*Worker{w, w2} {
		wg.Add(1)
		go func(wk *Worker) {
			defer wg.Done()
			<-start
			r, er := wk.Process(ctx, ea.Key)
			if er == nil && (r.TradeID != o.TradeID || r.Disposition != Booked) {
				er = ErrInvalid
			}
			out <- er
		}(wk)
	}
	close(start)
	wg.Wait()
	close(out)
	for er := range out {
		if er != nil {
			t.Fatal(er)
		}
	}
	if count("payment_effects", "shop-a") != 1 || count("callback_outbox", "shop-a") != 1 || status(o.TradeID) != "paid" || status(ob.TradeID) != "waiting" || count("payment_effects", "shop-b") != 0 || count("callback_outbox", "shop-b") != 0 {
		t.Fatal("cross-project effect or duplicate")
	}
	ea2 := ea
	ea2.Key.Ordinal += 3
	insert(ea2)
	r, err := w.Process(ctx, ea2.Key)
	if err != nil || r.Disposition != AlreadyPaid || count("payment_effects", "shop-a") != 1 {
		t.Fatal(r, err)
	}
	// The accounting delay may outlive the display TTL; only the original
	// inclusion time determines whether the expired B can still be paid.
	exec("UPDATE huetix_m0.orders SET status='expired' WHERE trade_id=$1 AND status='waiting'", ob.TradeID)
	insert(eb)
	// Fail after Paid, effect and outbox have been staged: none may commit.
	exec(`CREATE FUNCTION huetix_m0.r5_test_abort() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN RAISE EXCEPTION 'controlled test rollback'; END $f$;
 CREATE TRIGGER r5_test_abort BEFORE INSERT ON huetix_m0.settlement_results FOR EACH ROW EXECUTE FUNCTION huetix_m0.r5_test_abort();`)
	if _, err = w.Process(ctx, eb.Key); err == nil {
		t.Fatal("no rollback")
	}
	if count("payment_effects", "shop-b") != 0 || count("callback_outbox", "shop-b") != 0 || status(ob.TradeID) != "expired" {
		t.Fatal("partial write")
	}
	exec("DROP TRIGGER r5_test_abort ON huetix_m0.settlement_results")
	// PG commits; the caller loses its successful return. Reconciliation reads
	// through a separate sql.DB; no second insert, signer call or HTTP.
	lost := ackLoss{pgStore{pay}, pgStore{cold}}
	r, err = Settle(ctx, lost, eb.Key, frozen)
	if err != nil || r.Disposition != Booked || r.TradeID != ob.TradeID {
		t.Fatal(r, err)
	}
	r, err = w2.Process(ctx, eb.Key)
	if err != nil || r.Disposition != Booked || count("payment_effects", "shop-b") != 1 || count("callback_outbox", "shop-b") != 1 || status(ob.TradeID) != "paid" {
		t.Fatal("replay", r, err)
	}
	id, _ := eb.Key.ID()
	var body []byte
	var dest, ver string
	if err = db.QueryRowContext(ctx, "SELECT signed_body,destination,key_version FROM huetix_m0.callback_outbox WHERE event_id=$1", id).Scan(&body, &dest, &ver); err != nil || string(body) != "synthetic-body:shop-b:12.31" || dest != "https://shop-b.example/pay" || ver != "1" {
		t.Fatal("snapshot", err)
	}
	if _, err = db.ExecContext(ctx, "UPDATE huetix_m0.callback_outbox SET destination='https://wrong.example' WHERE event_id=$1", id); err == nil {
		t.Fatal("mutable outbox")
	}
	// Legacy import retains PostgreSQL's unconstrained numeric scale. A raw
	// amount equal to the receipt must settle without changing stored values.
	insertLegacy := `INSERT INTO huetix_m0.orders SELECT $2,project_id,$2,chain_id,token_contract,recipient,$3::numeric,price_usd,$4::numeric,$5,start_height,created_at - interval '0.5 second',expires_at + interval '0.125 second',callback_version,'waiting' FROM huetix_m0.orders WHERE trade_id=$1`
	const legacyRaw, legacyFinal = "1234567890123456789", "1.234567890123456789"
	exec(insertLegacy, o.TradeID, "trade-legacy", legacyRaw+".000", legacyFinal, LegacyPolicy)
	legacy := ea
	legacy.Key.Ordinal, legacy.RawAmount = 10, legacyRaw
	insert(legacy)
	r, err = w.Process(ctx, legacy.Key)
	if err != nil || r.Disposition != Booked || r.TradeID != "trade-legacy" || status("trade-legacy") != "paid" ||
		count("payment_effects", "shop-a") != 2 || count("callback_outbox", "shop-a") != 2 {
		t.Fatal("legacy exact integer with saved scale did not settle", r, err)
	}
	var savedRaw, savedFinal string
	if er := db.QueryRowContext(ctx, `SELECT o.payable_raw::text,o.payable_usdt::text,c.signed_body FROM huetix_m0.orders o JOIN huetix_m0.callback_outbox c USING(project_id,trade_id) WHERE o.trade_id='trade-legacy'`).Scan(&savedRaw, &savedFinal, &body); er != nil || savedRaw != legacyRaw+".000" || savedFinal != legacyFinal || string(body) != "synthetic-body:shop-a:"+legacyFinal {
		t.Fatal("legacy amount or frozen callback changed", er)
	}

	// The current schema rejects an actual fractional raw. As a defense in
	// depth check, seed one only after disabling the disposable fixture check:
	// a receipt for its truncated value must not book or create an outbox.
	const nearRaw, nearFinal = "2000000000000000001", "2.000000000000000001"
	_, err = db.ExecContext(ctx, insertLegacy, o.TradeID, "trade-fraction", nearRaw+".5", nearFinal, LegacyPolicy)
	var check *pgconn.PgError
	if !errors.As(err, &check) || check.Code != "23514" || check.ConstraintName != "r5_integral_raw" {
		t.Fatalf("fractional raw was not refused by the integral check: %v", err)
	}
	exec("ALTER TABLE huetix_m0.orders DROP CONSTRAINT r5_integral_raw")
	exec(insertLegacy, o.TradeID, "trade-fraction", nearRaw+".5", nearFinal, LegacyPolicy)
	fraction := ea
	fraction.Key.Ordinal, fraction.RawAmount = 11, nearRaw
	insert(fraction)
	r, err = w.Process(ctx, fraction.Key)
	if err != nil || r.Disposition != Unmatched || status("trade-fraction") != "waiting" ||
		count("payment_effects", "shop-a") != 2 || count("callback_outbox", "shop-a") != 2 ||
		status(ob.TradeID) != "paid" || count("payment_effects", "shop-b") != 1 || count("callback_outbox", "shop-b") != 1 {
		t.Fatal("fractional raw was booked or another project was affected", r, err)
	}

}

type ackLoss struct{ primary, fresh pgStore }

func (a ackLoss) InTx(ctx context.Context, fn func(Tx) error) error {
	if err := a.primary.InTx(ctx, fn); err != nil {
		return err
	}
	return ErrUnknownCommit
}
func (a ackLoss) FreshOutcome(ctx context.Context, k Key) (Result, bool, error) {
	return a.fresh.FreshOutcome(ctx, k)
}
