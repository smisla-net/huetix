package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
)

type usdcPauseLegacyRetry struct {
	shop  *legacyEnrollmentFixture
	entry legacyFixtureDelivery
	event string
}

func primeUSDCProcessPauseLegacy(t *testing.T, ctx context.Context, db *sql.DB, shops [2]*legacyEnrollmentFixture) []usdcPauseLegacyRetry {
	t.Helper()
	q := delivery.PGQueue{DB: db}
	seen := make(map[string]bool)
	var missing []usdcPauseLegacyRetry
	var count int
	for _, s := range shops {
		count += len(s.pending)
	}
	for range count {
		l, ok, err := q.ClaimDue(ctx, 20*time.Second)
		if err != nil || !ok || l.Attempt != 1 {
			t.Fatal("legacy pre-pause dispatch not available", err)
		}
		var selected *legacyEnrollmentFixture
		var exact legacyFixtureDelivery
		for _, s := range shops {
			for _, e := range s.pending {
				if l.Message.TradeID == e.frozen.TradeID {
					selected, exact = s, e
				}
			}
		}
		if selected == nil || !bytes.Equal(l.Message.Body, exact.frozen.Body) || l.Message.KeyVersion != exact.frozen.KeyVersion ||
			selected.shop.SendLegacy(ctx, l.Message) != delivery.ACK {
			t.Fatal("frozen legacy pre-pause write did not commit at the expected merchant")
		}
		if l.Message.KeyVersion == "1" && !seen[selected.project] {
			seen[selected.project] = true
			missing = append(missing, usdcPauseLegacyRetry{selected, exact, l.EventID})
			// Simulate the gateway losing the first response after the local merchant commit.
			if err = q.Finish(ctx, l, delivery.TransportFailure, time.Minute); err != nil {
				t.Fatal(err)
			}
		} else if err = q.Finish(ctx, l, delivery.ACK, 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(missing) != 2 {
		t.Fatal("need exactly one durable old retry per merchant")
	}
	return missing
}

func finishUSDCProcessPauseLegacy(t *testing.T, ctx context.Context, db *sql.DB, shops [2]*legacyEnrollmentFixture, old []usdcPauseLegacyRetry) {
	t.Helper()
	q := delivery.PGQueue{DB: db}
	for _, x := range old {
		before := x.entry.frozen
		if ok, e := q.Retry(ctx, x.shop.project, x.event); e != nil || !ok {
			t.Fatal("scoped old Retry not available after process pause", e)
		}
		l, ok, e := q.ClaimDue(ctx, 20*time.Second)
		if e != nil || !ok || l.EventID != x.event || l.Attempt != 2 || l.Message.KeyVersion != "1" || l.Message.TradeID != before.TradeID ||
			!bytes.Equal(l.Message.Body, before.Body) || x.shop.shop.SendLegacy(ctx, l.Message) != delivery.ACK {
			t.Fatal("old exact pending delivery did not survive pause", e)
		}
		if e = q.Finish(ctx, l, delivery.ACK, 0); e != nil {
			t.Fatal(e)
		}
		if e = x.shop.shop.ObserveLegacy(ctx, x.entry.method, before); e != nil {
			t.Fatal(e)
		}
	}
	for _, s := range shops {
		s.pending = nil
		for _, method := range []string{"usdt.bep20", "ton.gram", "usdt.ton"} {
			intent := map[string]string{"external_order_id": "created-during-pause-" + method, "trade_type": method, "money": "10.00", "fiat": "USD"}
			if method != "usdt.bep20" {
				intent["payment_contract"] = "ton-memo-v1"
			}
			out, _ := s.call(s.origin, "POST", "/api/merchant/v1/order", intent, s.token, 201)
			order := out["data"].(map[string]any)
			trade := order["trade_id"].(string)
			s.call(s.origin, "GET", "/pay/checkout/"+trade, nil, "", 200)
			s.prove(t, ctx, order, s.project, s.destination, 1, 2, trade, method, true)
			proveProjectedOwnerDisableIsRejected(t, ctx, s, order, trade, method)
			s.freezePending(t, ctx, order, trade, method, "2")
		}
	}
	deliverLegacyEnrollmentFixtures(t, ctx, db, shops)
}

// No project mutation or HTTP toggle: preserve exact issued financial terms
// and substitute only the two relations the checked-in proof reads. These
// projections are row-for-row what an owner v2->v3 disable would write.
func proveProjectedOwnerDisableIsRejected(t *testing.T, ctx context.Context, f *legacyEnrollmentFixture, wire map[string]any, trade, method string) {
	t.Helper()
	const projectV3 = `WITH projected_orders AS (
	  SELECT (jsonb_populate_record(o,'{"callback_version":3}')).*
	  FROM huetix_m0.orders o WHERE (o.project_id,o.trade_id)=($1,$5)
	 ), projected_callback_versions AS (
	  SELECT v.* FROM huetix_m0.callback_versions v WHERE v.project_id=$1
	  UNION ALL
	  SELECT (jsonb_populate_record(v,'{"version":3,"bsc_usdc_profile":null}')).*
	  FROM huetix_m0.callback_versions v WHERE (v.project_id,v.version)=($1,2)
	 ) `
	original := f.sql
	f.sql = projectV3 + strings.NewReplacer(
		"FROM huetix_m0.orders o", "FROM projected_orders o",
		"JOIN huetix_m0.callback_versions ", "JOIN projected_callback_versions ",
	).Replace(original)
	defer func() { f.sql = original }()
	f.prove(t, ctx, wire, f.project, f.destination, 1, 3, trade, method, false)
	f.prove(t, ctx, wire, f.project, f.destination, 2, 3, trade, method, false)
}
