package telegramteststore_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	simple "github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/notificationcapture"
	s "github.com/smisla-net/huetix/backend/gateway/telegramsettings"
	tg "github.com/smisla-net/huetix/backend/gateway/telegramteststore"
)

const role = "telegram_test_runtime"

func TestChallengeStorePG(t *testing.T) {
	if os.Getenv("HUETIX_TELEGRAM_TEST_PG") != "loopback-only-v1" {
		t.Skip("run the disposable fixture with run.py")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	open := func(role string) *sql.DB {
		db, e := database.Open(ctx, "postgres://"+role+"@127.0.0.1:5432/huetix_telegram_test?sslmode=disable")
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = db.Close() })
		var marked bool
		e = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_setting('server_version_num')='180006'
		 AND current_database()='huetix_telegram_test' AND inet_server_addr()='127.0.0.1'::inet
		 AND coalesce(shobj_description(oid,'pg_database')='huetix-test:telegram:test-store-v1',false)
		 FROM pg_database WHERE datname=current_database()`, role).Scan(&marked)
		if e != nil || !marked {
			t.Fatal("refuse unmarked/test version or wrong role", e)
		}
		return db
	}
	m, db := open("telegram_test_migrate"), open(role)
	base := simple.EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	full := append(simple.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true), simple.USDCPreviewDebtMigration())
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	want := func(e, expected error) {
		t.Helper()
		if !errors.Is(e, expected) {
			t.Fatalf("got %v want %v", e, expected)
		}
	}
	must(database.Migrate(ctx, m, role, base))
	must(notificationcapture.Configure(ctx, m, role, true, full))
	must(notificationcapture.Configure(ctx, m, role, false, full)) // installation independent of source activation
	must(tg.Install(ctx, m, role))
	must(tg.Install(ctx, m, role))
	if e := tg.Install(ctx, db, role); e == nil {
		t.Fatal("runtime installed its own tables")
	}
	must(database.CheckRuntime(ctx, db, base))
	exec := func(c *sql.DB, q string, a ...any) { t.Helper(); _, e := c.ExecContext(ctx, q, a...); must(e) }
	begin := func(project string) *sql.Tx {
		t.Helper()
		tx, e := db.BeginTx(ctx, nil)
		must(e)
		var id string
		e = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username='owner' FOR UPDATE`, project).Scan(&id)
		must(e)
		return tx
	}
	var current time.Time
	must(db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&current))
	proj := func(letter string) string { return "prj_" + strings.Repeat(letter, 32) }
	newSettings := func(project string, id, generation, thread int64) s.Snapshot {
		t.Helper()
		exec(db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture') ON CONFLICT DO NOTHING`, project)
		n, e := s.New(project)
		must(e)
		n, e = n.Replace(0, s.Bot{Mode: s.Global, ID: id, Generation: generation}, []s.Destination{
			{ID: "payments", Locale: "ru", ChatID: -1000339, ThreadID: thread, PaymentConfirmed: true},
		})
		must(e)
		return n
	}
	projectA, projectB := proj("a"), proj("b")
	a, b := newSettings(projectA, 101, 1, 88), newSettings(projectB, 102, 1, 99)
	A := tg.Scope{ProjectID: projectA, DestinationID: "payments", Actor: "owner-A"}
	B := tg.Scope{ProjectID: projectB, DestinationID: "payments", Actor: "owner-B"}
	reserve := func(v s.Snapshot, sc tg.Scope) (tg.AttemptID, string) {
		t.Helper()
		c, code, e := v.BeginTest(v.Revision, sc.DestinationID, sc.Actor, current)
		must(e)
		tx := begin(sc.ProjectID)
		defer tx.Rollback()
		id, e := tg.ReserveTx(ctx, tx, c)
		must(e)
		must(tx.Commit())
		return id, code.ForSyntheticMessage()
	}
	pending := func(id tg.AttemptID, sc tg.Scope, v s.Snapshot) error {
		t.Helper()
		tx := begin(sc.ProjectID)
		defer tx.Rollback()
		if e := tg.CheckPending(ctx, tx, id, sc, v); e != nil {
			return e
		}
		return tx.Commit()
	}
	id1, code1 := reserve(a, A)
	idB, codeB := reserve(b, B)
	must(pending(id1, A, a))
	must(pending(idB, B, b))
	want(pending(id1, B, b), s.ErrUnverified)
	want(pending(id1, A, b), s.ErrUnverified)
	wrongDestination := A
	wrongDestination.DestinationID = "other"
	want(pending(id1, wrongDestination, a), s.ErrUnverified)
	unrelated, e := a.Replace(a.Revision, a.Bot, []s.Destination{
		a.Routes[0].Destination,
		{ID: "elsewhere", Locale: "ru", ChatID: 112},
	})
	must(e)
	must(pending(id1, A, unrelated))
	var wantNull bool
	must(db.QueryRowContext(ctx, `SELECT digest<>convert_to($1,'UTF8') AND state='pending' AND message_id=0
	 FROM huetix_notify.test_challenges WHERE attempt_id=$2`, code1, id1).Scan(&wantNull))
	if !wantNull {
		t.Fatal("pending proof not protected")
	}
	tx := begin(projectA)
	_, e = tg.Consume(ctx, tx, id1, A, a.Revision, a, code1)
	want(e, s.ErrUnverified)
	want(tx.Rollback(), nil)

	accepted := func(id tg.AttemptID, sc tg.Scope, v s.Snapshot, chat, topic, msg int64) error {
		t.Helper()
		tx := begin(sc.ProjectID)
		defer tx.Rollback()
		if e := tg.RecordAccepted(ctx, tx, id, sc, v, chat, topic, msg); e != nil {
			return e
		}
		return tx.Commit()
	}
	want(accepted(id1, B, b, -1000339, 99, 1), s.ErrUnverified)
	wrongActor := A
	wrongActor.Actor = "owner-forged"
	want(accepted(id1, wrongActor, a, -1000339, 88, 1), s.ErrUnverified)
	want(pending(id1, wrongActor, a), s.ErrUnverified)
	want(accepted(id1, A, a, -1000338, 88, 1), s.ErrUnverified)
	want(accepted(id1, A, a, -1000339, 0, 1), s.ErrUnverified)
	want(accepted(id1, A, a, -1000339, 88, 0), s.ErrUnverified)

	// Changing the target while the network call was outside the lock makes
	// the old receipt unusable. Return the updated state, not a held snapshot.
	moved, e := a.Replace(a.Revision, a.Bot, []s.Destination{{ID: "payments", Locale: "ru", ChatID: -1000339, ThreadID: 89, PaymentConfirmed: true}})
	must(e)
	want(accepted(id1, A, moved, -1000339, 88, 18), s.ErrUnverified)
	want(pending(id1, A, moved), s.ErrUnverified)
	rotated, e := a.Replace(a.Revision, s.Bot{Mode: s.Global, ID: a.Bot.ID, Generation: a.Bot.Generation + 1}, []s.Destination{a.Routes[0].Destination})
	must(e)
	want(pending(id1, A, rotated), s.ErrUnverified)
	disabled, e := a.Disable(a.Revision, A.DestinationID)
	must(e)
	want(pending(id1, A, disabled), s.ErrUnverified)

	// Advance only the admission fixture, not the active challenge clock.
	tx = begin(projectA)
	c, _, e := a.BeginTest(a.Revision, A.DestinationID, A.Actor, current)
	must(e)
	_, e = tg.ReserveTx(ctx, tx, c)
	want(e, tg.ErrRate)
	must(tx.Rollback())
	exec(m, `UPDATE huetix_notify.test_challenges SET admitted_at=clock_timestamp()-interval '31 seconds' WHERE attempt_id=$1`, id1)
	id2, code2 := reserve(a, A)
	if id2 == id1 {
		t.Fatal("attempt identifier recycled")
	}
	want(accepted(id1, A, a, -1000339, 88, 18), s.ErrUnverified)
	want(pending(id1, A, a), s.ErrUnverified)
	must(pending(id2, A, a))
	must(accepted(id2, A, a, -1000339, 88, 19))
	want(pending(id2, A, a), s.ErrUnverified)
	want(accepted(id2, A, a, -1000339, 88, 19), s.ErrUnverified)
	tx = begin(projectB)
	must(tg.RecordFailed(ctx, tx, idB, B, true))
	must(tx.Commit())
	want(accepted(idB, B, b, -1000339, 99, 20), s.ErrUnverified)
	want(pending(idB, B, b), s.ErrUnverified)
	tx = begin(projectB)
	_, e = tg.Consume(ctx, tx, idB, B, b.Revision, b, codeB)
	want(e, s.ErrUnverified)
	must(tx.Rollback())

	tx = begin(projectA)
	_, e = tg.Consume(ctx, tx, id2, A, a.Revision+1, a, code2)
	want(e, s.ErrConflict)
	_, e = tg.Consume(ctx, tx, id2, A, a.Revision, a, code1)
	want(e, s.ErrUnverified)
	next, e := tg.Consume(ctx, tx, id2, A, a.Revision, a, code2)
	must(e)
	if next.Revision != a.Revision+1 || !next.Routes[0].Active || next.Routes[0].Revision != next.Revision {
		t.Fatal("wrong verification transition")
	}
	_, e = tg.Consume(ctx, tx, id2, A, a.Revision, a, code2)
	want(e, s.ErrUnverified)
	must(tx.Rollback()) // simulate a subsequent CAS or audit write failure
	tx = begin(projectA)
	_, e = tg.Consume(ctx, tx, id2, A, a.Revision, a, code2)
	must(e)
	must(tx.Commit())
	tx = begin(projectA)
	_, e = tg.Consume(ctx, tx, id2, A, a.Revision, a, code2)
	want(e, s.ErrUnverified)
	must(tx.Rollback())
	var terminal bool
	must(db.QueryRowContext(ctx, `SELECT state='consumed' AND digest IS NULL AND message_id=0 FROM huetix_notify.test_challenges WHERE attempt_id=$1`, id2).Scan(&terminal))
	if !terminal {
		t.Fatal("consumed proof or digest retained")
	}
	id3, _ := reserve(newSettings(proj("c"), 103, 2, 11), tg.Scope{ProjectID: proj("c"), DestinationID: "payments", Actor: "owner"})
	exec(m, `UPDATE huetix_notify.test_challenges SET issued_at=statement_timestamp()-interval '12 minutes', expires_at=statement_timestamp()-interval '12 minutes'+interval '10 minutes'
	  WHERE attempt_id=$1`, id3)
	expired := newSettings(proj("c"), 103, 2, 11)
	want(accepted(id3, tg.Scope{ProjectID: proj("c"), DestinationID: "payments", Actor: "owner"}, expired, -1000339, 11, 91), s.ErrUnverified)
	want(pending(id3, tg.Scope{ProjectID: proj("c"), DestinationID: "payments", Actor: "owner"}, expired), s.ErrUnverified)
	pruned, e := tg.PruneExpired(ctx, db, 1)
	must(e)
	if pruned != 1 {
		t.Fatalf("pruned %d, expected one", pruned)
	}
	pruned, e = tg.PruneExpired(ctx, db, 1)
	must(e)
	if pruned != 0 {
		t.Fatal("pruned live challenges")
	}

	var n int
	digest := sha256.Sum256([]byte(code2))
	must(db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_notify.test_challenges WHERE digest=$1 OR digest=convert_to($2,'UTF8')`, digest[:], code2).Scan(&n))
	if n != 0 {
		t.Fatal("proof persisted after consumption")
	}

	// Distinct projects and generations share one bot budget even with
	// concurrent sessions. Each admitted attempt is necessarily unconfirmed.
	const N = 6
	var wg sync.WaitGroup
	results := make(chan error, N)
	for i := range N {
		p := proj(string(rune('0' + i)))
		v := newSettings(p, 555, int64(i+1), 1)
		c, _, e := v.BeginTest(v.Revision, "payments", "owner", current)
		must(e)
		wg.Add(1)
		go func(c s.Challenge) {
			defer wg.Done()
			tx, e := db.BeginTx(ctx, nil)
			if e != nil {
				results <- e
				return
			}
			defer tx.Rollback()
			_, e = tx.ExecContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, c.ProjectID)
			if e == nil {
				_, e = tg.ReserveTx(ctx, tx, c)
			}
			if e == nil {
				e = tx.Commit()
			}
			results <- e
		}(c)
	}
	wg.Wait()
	close(results)
	var allowed, rejected int
	for e := range results {
		switch {
		case e == nil:
			allowed++
		case errors.Is(e, tg.ErrRate):
			rejected++
		default:
			t.Fatal(e)
		}
	}
	if allowed != 4 || rejected != 2 {
		t.Fatalf("physical bot admission: allowed=%d rejected=%d", allowed, rejected)
	}
	// The per-hour rate is a genuine sliding second window, not minute-reset.
	exec(m, `UPDATE huetix_notify.test_bot_admission SET admitted_at=ARRAY(
        SELECT now()-interval '1 minute'*i FROM generate_series(2,21) i ORDER BY i DESC
    ) WHERE bot_id=555`)
	hv := newSettings(proj("f"), 555, 9, 1)
	hc, _, e := hv.BeginTest(hv.Revision, "payments", "owner", current)
	must(e)
	tx = begin(hv.ProjectID)
	_, e = tg.ReserveTx(ctx, tx, hc)
	want(e, tg.ErrRate)
	must(tx.Rollback())

}
