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
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
)

// Check the production issuer/settler when the client receives an identical
// transport error after either a real COMMIT or a real ROLLBACK. An independent
// runtime-role session inspects the boundary before the app knows the outcome.
// The candidate receipt here is seeded deliberately; live source, HTTP auth
// and merchant ACK are different rows of the acceptance matrix.
func TestTRONCommitAmbiguityPostgres(t *testing.T) {
	if os.Getenv("HUETIX_TRON_OFF_FIXTURE") != "disposable-container" {
		t.Skip("requires marked local PG fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const prefix = "postgres://"
	const suffix = "@127.0.0.1:5432/tron_commit_fixture?sslmode=disable"
	open := func(role string) *sql.DB {
		d, e := database.Open(ctx, prefix+role+suffix)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { d.Close() })
		var safe bool
		e = d.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()='tron_commit_fixture' AND shobj_description(oid,'pg_database')='huetix-test:tron-off' FROM pg_database WHERE datname=current_database()`, role).Scan(&safe)
		if e != nil || !safe {
			t.Fatal("not a marked disposable DB", e)
		}
		return d
	}
	mg, db := open("fixture_migrate"), open("fixture_runtime")
	var empty bool
	if e := mg.QueryRowContext(ctx, `SELECT to_regnamespace('huetix_m0') IS NULL`).Scan(&empty); e != nil || !empty {
		t.Fatal("requires virgin fixture", e)
	}
	steps := gateway.ExtendedRuntimeMigrations(true, true, true)
	if len(steps) != 13 {
		t.Fatal("expected production TRON migration after 12 predecessors")
	}
	if e := database.Migrate(ctx, mg, "fixture_runtime", steps); e != nil {
		t.Fatal(e)
	}
	if e := database.CheckRuntime(ctx, db, steps); e != nil {
		t.Fatal(e)
	}
	cfg, e := pgx.ParseConfig(prefix + "fixture_runtime" + suffix)
	if e != nil {
		t.Fatal(e)
	}
	fault := &stockBNBCommitConnector{Connector: stdlib.GetConnector(*cfg)}
	subject := sql.OpenDB(fault)
	defer subject.Close()
	exec := func(q string, p ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, p...); e != nil {
			t.Fatal(e)
		}
	}
	pr := "prj_" + strings.Repeat("3", 32)
	addr, e := tron.ParseAddress("41" + strings.Repeat("1", 40))
	if e != nil {
		t.Fatal(e)
	}
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,'fixture','tron commit test')`, pr)
	exec(`INSERT INTO huetix_m0.tron_recipients(project_id,recipient_hex,recipient_base58) VALUES ($1,$2,$3)`, pr, addr.Hex, addr.Base58)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,tron_profile) VALUES ($1,1,'https://shop.example.org/callback','disposable-fixture-signing-key',NULL), ($1,2,'https://shop.example.org/callback','disposable-fixture-signing-key','epusdt-tron-amount-v1')`, pr)
	exec(`UPDATE huetix_m0.projects SET current_tron_recipient=$2,callback_version=1,tron_callback_version=2 WHERE id=$1`, pr, addr.Hex)
	start := time.Now().UTC().Add(-40 * time.Second).UnixMilli()
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e := tronscan.RegisterWatch(ctx, tx, tron.USDT, addr.Hex, tron.Header{Number: 42, TimeMS: start, ID: "000000000000002a" + strings.Repeat("d", 48)}); e != nil {
		tx.Rollback()
		t.Fatal(e)
	}
	if e := tx.Commit(); e != nil {
		t.Fatal(e)
	}
	exec(`UPDATE huetix_m0.tron_scan_watch SET checked_at=clock_timestamp()`)
	exec(`UPDATE huetix_m0.tron_scan_health SET head_height=42,head_id=$1,head_ms=$2,checked_at=clock_timestamp() WHERE singleton`, "000000000000002a"+strings.Repeat("d", 48), start)
	quotes := 0
	store := orderstore.TRONStore{DB: subject, CheckoutOrigin: "https://buyer.example.org", Issuance: func(m string) bool { return m == tron.USDT },
		Quote: func(context.Context, string) (orderstore.TRONQuote, error) {
			quotes++
			return orderstore.TRONQuote{Rate: "1", SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1", ObservedAt: time.Now().UTC()}, nil
		},
		Ready: func(ctx context.Context, tx *sql.Tx, m, a string, now time.Time) (bool, error) {
			return tronscan.Ready(ctx, tx, m, a, now)
		},
		RegisterWindow: tronscan.RegisterOrderWindow}
	auth := func(ctx context.Context, tx *sql.Tx, p string) error {
		var allowed bool
		e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.projects WHERE id=$1 AND owner_username='fixture')`, p).Scan(&allowed)
		if e != nil {
			return e
		}
		if !allowed {
			return errors.New("fixture project denied")
		}
		return nil
	}
	for i, committed := range []bool{true, false} {
		ref := fmt.Sprintf("tron-ambiguous-%d", i)
		intent := orderstore.Intent{ExternalOrderID: ref, PriceUSD: "0.10"}
		checkIssue := func(n int) error {
			var a, b, c int
			e := db.QueryRowContext(ctx, `SELECT count(o.*),count(r.trade_id),count(t.job_key)
  FROM huetix_m0.orders o LEFT JOIN huetix_m0.tron_amount_reservations r ON r.trade_id=o.trade_id
  LEFT JOIN huetix_m0.tron_scan_tracks t ON (t.method,t.recipient_hex,t.lane,t.job_key)=(o.method,o.tron_recipient_hex,'invoice',o.trade_id)
  WHERE o.project_id=$1 AND o.external_order_id=$2`, pr, ref).Scan(&a, &b, &c)
			if e != nil || a != n || b != n || c != n {
				return fmt.Errorf("order/reserve/obligation=%d/%d/%d want %d: %v", a, b, c, n, e)
			}
			return nil
		}
		var inv orderstore.TRONInvoice
		var made bool
		n := 0
		if committed {
			n = 1
		}
		prev := quotes
		fault.run(t, "INSERT INTO huetix_m0.tron_amount_reservations", committed, func() error { return checkIssue(n) }, func() { inv, made, e = store.CreateAuthorized(ctx, pr, tron.USDT, intent, auth) })
		if made || quotes != prev+1 {
			t.Fatal("unknown COMMIT was reissued", made, quotes, prev)
		}
		if !committed {
			if !errors.Is(e, orderstore.ErrCommitUnknown) || inv.TradeID != "" {
				t.Fatal("rolled-back create returned a payable", e)
			}
			if err := checkIssue(0); err != nil {
				t.Fatal(err)
			}
			inv, made, e = store.CreateAuthorized(ctx, pr, tron.USDT, intent, auth)
			if !made {
				t.Fatal("explicit retry did not create rolled-back intent", e)
			}
		}
		if e != nil || inv.TradeID == "" || inv.RecipientHex != addr.Hex {
			t.Fatal(inv.TradeID, e)
		}
		if err := checkIssue(1); err != nil {
			t.Fatal(err)
		}
		prev = quotes
		again, newRow, err := store.CreateAuthorized(ctx, pr, tron.USDT, intent, auth)
		if err != nil || newRow || again.TradeID != inv.TradeID || again.Raw != inv.Raw || !again.ExpiresAt.Equal(inv.ExpiresAt) || quotes != prev {
			t.Fatal("replay changed persisted order", err)
		}
		id := fmt.Sprintf("%064x", i+16)
		event := "tron-mainnet:" + id + ":trc20_log:2"
		ms := inv.CreatedAt.UnixMilli() + 1
		exec(`INSERT INTO huetix_m0.tron_receipt_jobs(method,recipient_hex,tx_id,windows,state) VALUES($1,$2,$3,int8multirange(int8range($4,$5,'[)')),'verified')`, tron.USDT, addr.Hex, id, inv.CreatedAt.UnixMilli(), inv.ExpiresAt.UnixMilli())
		exec(`INSERT INTO huetix_m0.tron_inbox(network,tx_id,event_kind,event_index,method,recipient_hex,sender_hex,amount_raw,block_number,block_id,block_time_ms,source_profile)
    VALUES('tron-mainnet',$1,'trc20_log',2,$2,$3,$4,$5,43,$6,$7,'trongrid-account-solidified-v1')`, id, tron.USDT, addr.Hex, "41"+strings.Repeat("2", 40), inv.Raw, "000000000000002b"+strings.Repeat("e", 48), ms)
		checkBook := func(paid bool) (string, error) {
			var status, digest string
			var d, ef, ob int
			err := db.QueryRowContext(ctx, `SELECT status,
      (SELECT count(*) FROM huetix_m0.tron_dispositions WHERE tx_id=$3 AND trade_id=$1 AND project_id=$4 AND paid_event_id=$2),
      (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1 AND project_id=$4 AND event_id=$2 AND tron_event_index=2),
      (SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND project_id=$4 AND event_id=$2),
      coalesce((SELECT encode(sha256(signed_body),'hex') FROM huetix_m0.callback_outbox WHERE event_id=$2),'')
      FROM huetix_m0.orders WHERE trade_id=$1`, inv.TradeID, event, id, pr).Scan(&status, &d, &ef, &ob, &digest)
			want, sw := 0, "waiting"
			if paid {
				want, sw = 1, "paid"
			}
			if err != nil || d != want || ef != want || ob != want || status != sw || (paid != (len(digest) == 64)) {
				return "", fmt.Errorf("book=%s %d/%d/%d digest=%d: %v", status, d, ef, ob, len(digest), err)
			}
			return digest, nil
		}
		var worked bool
		var original string
		fault.run(t, "INSERT INTO huetix_m0.tron_dispositions", committed, func() error { var err error; original, err = checkBook(committed); return err }, func() { worked, e = settlement.SettleTRONNext(ctx, subject) })
		if committed {
			if !worked || e != nil {
				t.Fatal("lost committed ACK not recovered", worked, e)
			}
		} else {
			if worked || !errors.Is(e, settlement.ErrUnknownCommit) {
				t.Fatal("rolled-back settlement reported success", worked, e)
			}
			if _, e = checkBook(false); e != nil {
				t.Fatal(e)
			}
			worked, e = settlement.SettleTRONNext(ctx, db)
			if !worked || e != nil {
				t.Fatal("fresh explicit retry failed", e)
			}
		}
		digest, e := checkBook(true)
		if e != nil || (committed && digest != original) {
			t.Fatal("changed frozen callback after readback", e)
		}
		worked, e = settlement.SettleTRONNext(ctx, db)
		if e != nil || worked {
			t.Fatal("already consumed event ran again", worked, e)
		}
		after, e := checkBook(true)
		if e != nil || after != digest {
			t.Fatal("replay altered signed bytes", e)
		}
	}
	t.Log("TRON: both actual PG commit outcomes distinguished at issuance and settlement; each exact intent one order/reserve/window; each booked event one Paid/effect/frozen outbox")

	// A known-complete empty forward window can qualify a new source; an
	// intermediate or repeated page or a lost ACK cannot do so.
	exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due=CASE WHEN lane='forward' THEN '-infinity'::timestamptz ELSE 'infinity'::timestamptz END
		WHERE (method,recipient_hex)=($1,$2)`, tron.USDT, addr.Hex)
	due := func() {
		exec(`UPDATE huetix_m0.tron_scan_tracks SET next_due='-infinity' WHERE (method,recipient_hex,lane)=($1,$2,'forward')`, tron.USDT, addr.Hex)
	}
	probe := &tronForwardObservationProbe{head: tron.Header{Number: 44, TimeMS: start + 35000, ID: "000000000000002c" + strings.Repeat("f", 48)}}
	worker := tronscan.NewWorker(subject, probe)
	unqualified := func(stage string) {
		t.Helper()
		if worker.ObservedForward(tron.USDT, addr.Hex) {
			t.Fatalf("%s incorrectly qualified a new provider", stage)
		}
	}
	probe.next = "first-forward-continuation"
	if did, err := worker.Step(ctx); err != nil || !did {
		t.Fatal("could not exercise partial forward page", err)
	}
	unqualified("partial page")
	// Return the exact same already-recorded continuation to force cycle
	// refusal on the real scanner path, not only in an in-memory test.
	if did, err := worker.Step(ctx); err != nil || !did {
		t.Fatal("could not exercise repeated forward page", err)
	}
	unqualified("fingerprint cycle")
	var cycled bool
	if err := db.QueryRowContext(ctx, `SELECT last_error='fingerprint_cycle' FROM huetix_m0.tron_scan_tracks
		WHERE (method,recipient_hex,lane)=($1,$2,'forward')`, tron.USDT, addr.Hex).Scan(&cycled); err != nil || !cycled {
		t.Fatal("forward replay did not reach physical cycle refusal", err)
	}

	due()
	probe.next = ""
	var scanErr error
	fault.run(t, "UPDATE huetix_m0.tron_scan_watch SET frontier_ms=greatest", true, func() error {
		var frontier int64
		if err := db.QueryRowContext(ctx, `SELECT frontier_ms FROM huetix_m0.tron_scan_watch
			WHERE (method,recipient_hex)=($1,$2)`, tron.USDT, addr.Hex).Scan(&frontier); err != nil || frontier != probe.head.TimeMS-30000 {
			return errors.New("empty forward state was not physically committed")
		}
		return nil
	}, func() { _, scanErr = worker.Step(ctx) })
	if !errors.Is(scanErr, driver.ErrBadConn) {
		t.Fatal("scanner did not surface the unacknowledged physical COMMIT")
	}
	unqualified("lost COMMIT acknowledgement")

	probe.head = tron.Header{Number: 45, TimeMS: probe.head.TimeMS + 1000, ID: "000000000000002d" + strings.Repeat("e", 48)}
	worker = tronscan.NewWorker(db, probe)
	due()
	if did, err := worker.Step(ctx); err != nil || !did || !worker.ObservedForward(tron.USDT, addr.Hex) ||
		worker.ObservedForward(tron.TRX, addr.Hex) {
		t.Fatal("confirmed empty forward progress did not qualify only its method and account", err)
	}

	// Move the same process to a later real forward interval. Wait for the
	// ordinary scanner's three-second local head cache rather than replacing
	// the worker or overwriting its qualification.
	timer := time.NewTimer(3100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("fixture head cache did not expire")
	}
	probe.head = tron.Header{Number: 46, TimeMS: probe.head.TimeMS + 1000, ID: "000000000000002e" + strings.Repeat("d", 48)}
	due()
	step := func() {
		t.Helper()
		if did, err := worker.Step(ctx); err != nil || !did {
			t.Fatal("forward lifecycle did not exercise a physical page", err)
		}
	}
	probe.next = "later-repeated-forward-cursor"
	step()
	if !worker.ObservedForward(tron.USDT, addr.Hex) {
		t.Fatal("healthy partial unnecessarily removed the existing qualified observation")
	}
	step()
	unqualified("cycle after previously qualified window")
	due()
	probe.next = "fresh-current-prefix"
	step()
	unqualified("clean partial after cycle")
	probe.next = "fresh-current-middle"
	step()
	unqualified("second clean partial after cycle")
	probe.next = ""
	step()
	if !worker.ObservedForward(tron.USDT, addr.Hex) {
		t.Fatal("exact current-worker multi-page chain did not requalify after a known terminal COMMIT")
	}
}

type tronForwardObservationProbe struct {
	head tron.Header
	next string
}

func (s *tronForwardObservationProbe) Head(context.Context) (tron.Header, error) {
	return s.head, nil
}

func (s *tronForwardObservationProbe) HistoryPage(context.Context, string, string, int64, int64, string) (tron.Page, error) {
	return tron.Page{Next: s.next}, nil
}

func (*tronForwardObservationProbe) Resolve(context.Context, string, string, string, tron.Header) (tron.Resolution, error) {
	return tron.Resolution{}, errors.New("unexpected receipt read in empty forward fixture")
}
