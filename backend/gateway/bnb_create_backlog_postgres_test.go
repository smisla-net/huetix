package gateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"testing"
	"time"
)

type bnbBacklogCase func(*testing.T, context.Context, *sql.DB, *sql.DB, *runtimeClient, *joinNativeChain, bnbJoinProject, bnbJoinProject)

// jumpFixtureHead changes only the synthetic chain, never the database cursor.
// This fabricates height pressure, NOT the passage of real hours: every added
// block has the same nondecreasing timestamp so the upper boundary stays fresh.
func jumpFixtureHead(chain *joinNativeChain, gap uint64) (uint64, uint64) {
	chain.mu.Lock()
	defer chain.mu.Unlock()
	start := chain.head
	stamp := uint64(time.Now().Unix())
	for n := start + 1; n <= start+gap; n++ {
		chain.at[n] = stamp
	}
	chain.head = start + gap
	return start, chain.head
}

// This is a characterization of today's single-frontier limitation, not an SLA
// or a desired rejection. A future independent-window implementation should
// reuse this arrangement and replace the rejection with acceptance + settlement.
func TestStockBNBCreateBehind65000Postgres(t *testing.T) {
	runStockBNBOrdinaryFixture(t, false, false, func(t *testing.T, ctx context.Context, db, merchant *sql.DB, c *runtimeClient, chain *joinNativeChain, pilot, control bnbJoinProject) {
		intent := func(ref string) map[string]string {
			return map[string]string{"external_order_id": ref, "amount": "0.01", "trade_type": bnbJoinNet}
		}
		if pilot.address != bnbAddr("b") || control.address != bnbAddr("a") {
			t.Fatal("incorrect pilot or isolation control")
		}
		old, _ := c.request("POST", ownerOrigin, pilot.path()+"/payments", intent("before-backlog"), "", 201)
		trade := field(t, decode(t, old), "trade_id")
		const oldRow = "SELECT to_jsonb(o)::text FROM huetix_m0.orders o WHERE trade_id=$1"
		const oldReservation = "SELECT to_jsonb(r)::text FROM huetix_m0.bnb_amount_reservations r WHERE trade_id=$1"
		before := bnbJoinScan(t, ctx, db, oldRow, trade)
		reserve := bnbJoinScan(t, ctx, db, oldReservation, trade)
		if before == "" || reserve == "" {
			t.Fatal("old invoice/reservation missing")
		}
		start, head := jumpFixtureHead(chain, 65000)
		var covered, accepted, gap int64
		var seconds float64
		var clear bool
		var ticket string
		sample := func() bool {
			// An in-flight stock probe intentionally clears the accepted fields.
			// Negative sentinels mark that sample as not ready, not a test failure.
			err := db.QueryRowContext(ctx, `SELECT height,COALESCE(accepted_height,0),COALESCE(accepted_height-height,-1),
                COALESCE(extract(epoch FROM clock_timestamp())-accepted_time,-1),NOT probe_checking AND held_hash IS NULL,
                COALESCE(probe_ticket,'') FROM huetix_m0.bnb_scan_state WHERE singleton`).Scan(&covered, &accepted, &gap, &seconds, &clear, &ticket)
			if err != nil {
				t.Fatal(err)
			}
			return accepted == int64(head) && covered > int64(start) && gap > 64000 && clear &&
				seconds >= 0 && seconds < 15 && ticket != ""
		}
		deadline := time.Now().Add(8 * time.Second)
		for {
			if sample() {
				beforeTicket, beforeCovered := ticket, covered
				failed, _ := c.request("POST", ownerOrigin, pilot.path()+"/payments", intent("after-backlog"), "", 503)
				if !bytes.Contains(failed, []byte(`"payment_not_ready"`)) {
					t.Fatal("not a scoped payment_not_ready refusal")
				}
				// Exclude a probe re-arming (or more blocks committing) during
				// this request. A 503 during that transient is not our evidence.
				if sample() && ticket == beforeTicket && covered == beforeCovered {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("could not reproduce refusal under stable fresh, advancing non-held backlog: covered=%d accepted=%d gap=%d age=%.1fs clear=%v", covered, accepted, gap, seconds, clear)
			}
			time.Sleep(30 * time.Millisecond)
		}
		c.request("GET", ownerOrigin, "/readyz", nil, "", 200)
		info, _ := c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": trade}, "", 200)
		if result := decode(t, info).Data; result["status"] != float64(1) || result["actual_amount_raw"] != bnbJoinWei {
			t.Fatal("old checkout terms/state changed")
		}
		bnbJoinEqual(t, ctx, db, before, oldRow, trade)
		bnbJoinEqual(t, ctx, db, reserve, oldReservation, trade)
		bnbJoinEqual(t, ctx, db, "1:0:0:0", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||(SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb' AND project_id=$1)||':'||(SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed)||':'||(SELECT count(*) FROM huetix_m0.callback_outbox WHERE event_id LIKE 'bsc.bnb:56:%')`, control.id)
		bnbJoinEqual(t, ctx, db, "1", `SELECT count(*)::text FROM huetix_m0.bnb_amount_reservations`)
		bnbJoinEqual(t, ctx, merchant, "0", `SELECT count(*)::text FROM credits`)
		t.Logf("stock B: old invoice readable unchanged; new Create=503 payment_not_ready at gap %d after %d verified blocks; final head age %.2fs, no hold, no A order or native effect/outbox/merchant credit", gap, covered-int64(start), seconds)
	})
}
