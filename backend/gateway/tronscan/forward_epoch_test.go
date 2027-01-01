package tronscan

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// Return exactly one synthetic snapshot from the real Ready read. The hook
// runs before Scan returns, without sleeps, provider traffic or a live DB.
type forwardReadProbe struct {
	read func([]driver.NamedValue) (bool, error)
}

type forwardReadConn struct{ probe *forwardReadProbe }
type forwardReadRow struct{ ok, sent bool }

var errForwardOffline = errors.New("offline TRON observation fixture")

func (p *forwardReadProbe) Driver() driver.Driver { return nil }
func (p *forwardReadProbe) Connect(context.Context) (driver.Conn, error) {
	return forwardReadConn{p}, nil
}

func (forwardReadConn) Close() error                        { return nil }
func (forwardReadConn) Begin() (driver.Tx, error)           { return nil, errForwardOffline }
func (forwardReadConn) Prepare(string) (driver.Stmt, error) { return nil, errForwardOffline }
func (c forwardReadConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(query, "SELECT EXISTS(SELECT 1 FROM huetix_m0.tron_scan_watch") {
		return nil, errForwardOffline
	}
	value, err := c.probe.read(args)
	if err != nil {
		return nil, err
	}
	return &forwardReadRow{ok: value}, nil
}

func (*forwardReadRow) Columns() []string { return []string{"ready"} }
func (*forwardReadRow) Close() error      { return nil }
func (r *forwardReadRow) Next(dest []driver.Value) error {
	if r.sent {
		return io.EOF
	}
	dest[0], r.sent = r.ok, true
	return nil
}

func TestTRONForwardReadCannotBridgeRevocation(t *testing.T) {
	probe := &forwardReadProbe{}
	db := sql.OpenDB(probe)
	defer db.Close()
	ctx := context.Background()
	w := NewWorker(db, nil)
	a := &claim{m: tron.USDT, a: "41" + strings.Repeat("a", 40), lane: "forward", lo: 1, cursor: 1, hi: 2}
	b, trx := *a, *a
	b.a, trx.m = "41"+strings.Repeat("b", 40), tron.TRX
	check := func(c *claim, want bool, reads int, during func()) {
		t.Helper()
		now := time.Now().UTC()
		count := 0
		probe.read = func(args []driver.NamedValue) (bool, error) {
			count++
			if len(args) != 3 || args[0].Value != c.m || args[1].Value != c.a || args[2].Value != now {
				return false, errForwardOffline
			}
			if during != nil {
				during()
			}
			return true, nil
		}
		ok, err := w.ObservedReady(ctx, db, c.m, c.a, now)
		if err != nil || ok != want || count != reads {
			t.Fatalf("ready=%v, reads=%d, error=%v; want %v, %d", ok, count, err, want, reads)
		}
	}

	check(a, false, 0, nil)
	w.recordForward(a, "", nil)
	w.recordForward(&b, "", nil)
	w.recordForward(&trx, "", nil)
	check(a, true, 1, func() {
		w.invalidateObservation(&b)
		w.recordForward(&b, "", nil)
		w.recordForward(a, "next", nil)
	})
	last := *a
	last.page, last.fp = 1, "next"
	check(a, true, 1, func() { w.recordForward(&last, "", nil) })

	// A failed page invalidates its own key. A second completed window
	// before the old SELECT returns must not revive that SELECT.
	check(a, false, 1, func() {
		w.recordForward(a, "", errForwardOffline)
		w.recordForward(a, "", nil)
	})
	check(a, true, 1, nil)
	check(a, false, 1, func() { w.invalidateObservation(a) })
	check(a, false, 0, nil)
	w.recordForward(a, "", nil)
	check(a, false, 1, func() {
		w.invalidateObservation(nil)
		w.recordForward(a, "", nil)
	})
	check(&b, false, 0, nil)
	check(&trx, false, 0, nil)
	w.recordForward(&b, "", nil)
	w.recordForward(&trx, "", nil)

	// No database transaction can start in this fixture. Even then, an
	// observed conflict withdraws the local authority before persistence.
	check(a, false, 1, func() {
		if !errors.Is(w.hold(ctx, a, "receipt_source_conflict"), errForwardOffline) {
			t.Fatal("expected offline hold")
		}
	})
	check(a, false, 0, nil)
	check(&b, true, 1, nil)
	check(&trx, true, 1, nil)
	w.recordForward(a, "", nil)
	check(&b, false, 1, func() {
		if !errors.Is(w.holdBoth(ctx, a, &crossFacts{m: b.m, a: b.a}), errForwardOffline) {
			t.Fatal("expected offline conflict hold")
		}
	})
	check(a, false, 0, nil)
	check(&b, false, 0, nil)
	check(&trx, true, 1, nil)

	check(&trx, false, 1, func() {
		key := [2]string{trx.m, trx.a}
		w.observationMu.Lock()
		old := w.observedForward[key]
		old.readyAt = time.Now().Add(-observationFreshness)
		w.observedForward[key] = old
		w.observationMu.Unlock()
		w.recordForward(&trx, "", nil)
	})
	check(&trx, true, 1, nil)
	probe.read = func([]driver.NamedValue) (bool, error) { return false, nil }
	if ok, err := w.ObservedReady(ctx, db, trx.m, trx.a, time.Now()); ok || err != nil {
		t.Fatal("durable refusal was overridden")
	}
	probe.read = func([]driver.NamedValue) (bool, error) { return false, errForwardOffline }
	if ok, err := w.ObservedReady(ctx, db, trx.m, trx.a, time.Now()); ok || !errors.Is(err, errForwardOffline) {
		t.Fatal("durable read error was hidden")
	}

	// Exhaustion cannot recycle an earlier stamp after a global clear.
	w.invalidateObservation(nil)
	w.observationMu.Lock()
	w.lastEpoch = ^uint64(0)
	w.observationMu.Unlock()
	w.recordForward(a, "", nil)
	check(a, false, 0, nil)
}
