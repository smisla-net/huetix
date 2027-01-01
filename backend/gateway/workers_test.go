package gateway

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestWorkersWithoutUsableSource(t *testing.T) {
	db, err := sql.Open("pgx", "postgres://unused@127.0.0.1/unused?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		endpoint, state, lastError string
	}{
		{"", "unconfigured", ""},
		{"http://rpc.example.org/synthetic-token", "unavailable", "invalid BSC RPC configuration"},
		{"https://rpc.example.org/synthetic-token", "starting", ""},
	} {
		workers, err := NewWorkers(db, tc.endpoint)
		if err != nil {
			t.Fatal(err)
		}
		if workers.settlement == nil || workers.delivery.Queue == nil || workers.delivery.Sender == nil {
			t.Fatal("durable workers require no RPC")
		}
		payments := workers.Payments()
		s := payments.SourceStatus(t.Context())
		if s.Ready || s.State != tc.state || s.LastError != tc.lastError || s.Cursor != nil || s.Finalized != nil || s.Lag != nil {
			t.Fatalf("unexpected source status: %+v", s)
		}
		if ready, err := payments.Ready(t.Context(), "0x"+strings.Repeat("11", 20)); ready || err != nil {
			t.Fatalf("unqualified recipient readiness: %v, %v", ready, err)
		}
		if state, err := payments.DeliveryState(t.Context(), "site-A", "t-A"); state != "" || err != errDeliveryState {
			t.Fatalf("delivery storage failure: %q, %v", state, err)
		}
	}
}

func TestWorkerSourceStatusRedactsGapAndExpires(t *testing.T) {
	now := time.Now()
	st := scanner.Status{Finalized: 130, Cursor: 120, Lag: 10, LastCheck: now}
	got := projectSourceStatus(st, now)
	if got.State != "waiting_for_cursor" || got.Ready || *got.Cursor != 120 || *got.Finalized != 130 || *got.Lag != 10 {
		t.Fatalf("checked database cursor must qualify readiness: %+v", got)
	}
	got = projectSourceStatus(st, now.Add(sourceStatusTTL+time.Second))
	if got.State != "unavailable" || got.Ready || got.LastError != "scanner status stale" {
		t.Fatalf("stale scan reported as healthy: %+v", got)
	}
	st.Error = scanner.ErrUnavailable.Error() + ": synthetic provider text\nsynthetic SQL diagnostic"
	got = projectSourceStatus(st, now)
	if got.State != "unavailable" || got.Ready || got.LastError != scanner.ErrUnavailable.Error() {
		t.Fatalf("source error was not redacted: %+v", got)
	}
	st.GapFrom, st.GapTo, st.GapReason = 121, 130, "provider diagnostic with synthetic secret"
	got = projectSourceStatus(st, now)
	if got.State != "gap" || got.Ready || got.LastError != "blocks 121–130: scanner coverage unavailable" {
		t.Fatalf("gap diagnostic: %+v", got)
	}

	t.Run("publish_ready_against_original_finalized_snapshot", func(t *testing.T) {
		before := scanner.Status{Finalized: 130, Cursor: 120, Lag: 10, LastCheck: now.Add(-sourceStatusTTL),
			ActiveSource: "primary", RecoveryState: "ready", LastPassOK: true, SourceGeneration: 1, CheckedGeneration: 1}
		queried := projectSourceStatus(before, now)
		// The ordinary SQL query found a checked recipient relative to height 130.
		queried.State, queried.Ready = "ready", true
		cursor := sql.NullInt64{Int64: 120, Valid: true}
		if got := finishRuntimeSourceStatus(queried, before, before, cursor, now); got != queried {
			t.Fatalf("same fresh observation lost database readiness: %+v", got)
		}

		newHead := before
		newHead.Finalized, newHead.Lag, newHead.LastCheck = 184, 64, now
		if got := finishRuntimeSourceStatus(queried, before, newHead, cursor, now); !got.Ready ||
			got.State != "ready" || got.Finalized == nil || *got.Finalized != 184 {
			t.Fatalf("same lane lost a still-eligible cursor: %+v", got)
		}
		if got := finishRuntimeSourceStatus(queried, before, newHead, sql.NullInt64{}, now); got.Ready {
			t.Fatalf("same lane gained readiness without a checked recipient: %+v", got)
		}

		newHead.Finalized, newHead.Lag = 185, 65
		if got := finishRuntimeSourceStatus(queried, before, newHead, cursor, now); got.Ready ||
			got.State != "catching_up" || got.Finalized == nil || *got.Finalized != 185 {
			t.Fatalf("same lane reused a read made against the old tip: %+v", got)
		}

		// The highest eligible recipient can still qualify while the
		// diagnostic's minimum/global cursor is outside the lag bound.
		higher := sql.NullInt64{Int64: 121, Valid: true}
		if got := finishRuntimeSourceStatus(queried, before, newHead, higher, now); !got.Ready || got.State != "catching_up" {
			t.Fatalf("a lagging global cursor masked the eligible recipient: %+v", got)
		}

		if got := finishRuntimeSourceStatus(queried, before, before, cursor, now.Add(time.Millisecond)); got.Ready ||
			got.State != "unavailable" || got.LastError != "scanner status stale" {
			t.Fatalf("read outlived the original observation: %+v", got)
		}

		refreshed := before
		refreshed.LastCheck = now
		if got := finishRuntimeSourceStatus(queried, before, refreshed, cursor, now.Add(time.Millisecond)); got.Ready ||
			got.State != "waiting_for_cursor" {
			t.Fatalf("fresh same-height observation reused an expired read: %+v", got)
		}

		future := before
		future.LastCheck = now.Add(time.Nanosecond)
		if got := projectSourceStatus(future, now); got.Ready || got.State != "unavailable" ||
			got.LastError != "scanner status stale" || got.Finalized == nil || *got.Finalized != 130 {
			t.Fatalf("future observation reported healthy or lost its finalized height: %+v", got)
		}
		if got := finishRuntimeSourceStatus(queried, future, refreshed, cursor, now); got.Ready ||
			got.State != "waiting_for_cursor" {
			t.Fatalf("fresh response observation reused a future query observation: %+v", got)
		}
		for _, finalized := range []uint64{before.Finalized, before.Finalized + 1} {
			future.Finalized, future.Lag = finalized, finalized-future.Cursor
			if got := finishRuntimeSourceStatus(queried, before, future, cursor, now); got.Ready ||
				got.State != "unavailable" || got.LastError != "scanner status stale" {
				t.Fatalf("future response observation reported healthy at height %d: %+v", finalized, got)
			}
		}
	})

	t.Run("publish_ready_only_for_unchanged_gap", func(t *testing.T) {
		before := scanner.Status{Finalized: 130, Cursor: 120, Lag: 10, LastCheck: now,
			ActiveSource: "primary", RecoveryState: "ready", LastPassOK: true, SourceGeneration: 1, CheckedGeneration: 1,
			GapRecipient: "fixture-A", GapReason: scanner.ErrRange.Error(), GapFrom: 121, GapTo: 125}
		queried := projectSourceStatus(before, now)
		// A separate recipient may be ready even while A has a durable gap.
		queried.Ready = true
		cursor := sql.NullInt64{Int64: 125, Valid: true}

		progress := before
		progress.Finalized, progress.Lag = 131, 11
		if got := finishRuntimeSourceStatus(queried, before, progress, cursor, now); !got.Ready || got.State != "gap" {
			t.Fatalf("unchanged gap masked an eligible recipient: %+v", got)
		}

		changed := before
		changed.GapRecipient = "fixture-B"
		for _, height := range []uint64{before.Finalized, progress.Finalized} {
			changed.Finalized, changed.Lag = height, height-before.Cursor
			if got := finishRuntimeSourceStatus(queried, before, changed, cursor, now); got.Ready ||
				got.State != "gap" || got.Finalized == nil || *got.Finalized != int64(height) {
				t.Fatalf("changed gap reused earlier positive readiness at height %d: %+v", height, got)
			}
		}
	})
}

func TestWorkerSourceStatusDerivesReportedLagFromHeights(t *testing.T) {
	now := time.Now()
	behind, caughtUp := int64(168), int64(0)
	for _, tc := range []struct {
		name              string
		cursor, finalized uint64
		wantLag           *int64
	}{
		{"failed pass advanced finalized", 141614123, 141614291, &behind},
		{"equal", 141614123, 141614123, &caughtUp},
		{"head below cursor", 141614123, 141614122, nil},
		{"missing finalized", 141614123, 0, nil},
		{"missing cursor", 0, 141614291, nil},
		{"both missing", 0, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := projectSourceStatus(scanner.Status{
				Cursor: tc.cursor, Finalized: tc.finalized, LastCheck: now,
				Lag: 0, Error: scanner.ErrUnavailable.Error(),
				GapFrom: 141614124, GapTo: 141614128, GapReason: scanner.ErrRange.Error(),
			}, now)
			if got.State != "gap" || got.Ready || got.LastError != "blocks 141614124–141614128: "+scanner.ErrRange.Error() {
				t.Fatalf("lag projection changed gap or readiness: state=%s ready=%v error=%q", got.State, got.Ready, got.LastError)
			}
			for _, height := range []struct {
				name string
				got  *int64
				want uint64
			}{
				{"cursor", got.Cursor, tc.cursor},
				{"finalized", got.Finalized, tc.finalized},
			} {
				if (height.got == nil) != (height.want == 0) || height.got != nil && *height.got != int64(height.want) {
					t.Fatalf("%s does not reflect scanner height %d", height.name, height.want)
				}
			}
			if tc.wantLag == nil {
				if got.Lag != nil {
					t.Fatalf("invalid height pair reported lag %d", *got.Lag)
				}
			} else if got.Lag == nil || *got.Lag != *tc.wantLag {
				t.Fatalf("lag for cursor %d and finalized %d must be %d", tc.cursor, tc.finalized, *tc.wantLag)
			}
		})
	}
}

func TestWorkerFreezesCallbackFromSettlementValues(t *testing.T) {
	order := settlement.Order{
		ProjectID: "site-A", TradeID: "t-A", ExternalID: "demo-42", Recipient: "0x" + strings.Repeat("11", 20),
		PriceUSD: "12.30", FinalUSDT: "12.31",
		Callback: settlement.Snapshot{Destination: "https://merchant-a.example/paid", KeyRef: "merchant", KeyVersion: "v1"},
	}
	event := settlement.Event{Key: settlement.Key{TxHash: "0x" + strings.Repeat("ab", 32)}}
	body, err := freezeCallback(t.Context(), event, order, []byte("test-A-v1"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	// Same independent receiver golden used by delivery.TestWireProjectKeyAndAmounts.
	if len(fields) != 8 || string(fields["amount"]) != "12.3" || string(fields["actual_amount"]) != `"12.31"` ||
		string(fields["signature"]) != `"1ad8b57ded361dd2e04a7d0294a62d08"` {
		t.Fatalf("settlement callback differs from receiver golden: %s", body)
	}
	order.Callback.Destination = "http://merchant-a.example/paid"
	if body, err := freezeCallback(t.Context(), event, order, []byte("test-A-v1")); len(body) != 0 || err == nil {
		t.Fatal("materialized a body for an invalid frozen destination")
	}
}
