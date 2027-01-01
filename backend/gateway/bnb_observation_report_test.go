package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

type unsafeBNBLogError struct{}

func (unsafeBNBLogError) Error() string {
	panic("provider or database error text must never be rendered")
}

func TestBNBObservationReportFirstFailureIsRedacted(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	limiter := bnbObservationLog{}
	cause := errors.Join(unsafeBNBLogError{}, bnbsource.ErrEvidence)
	r := bnbObservationReport{stage: bnbStageBoundary}
	r.failed(cause)
	r.complete(0, errors.Join(cause, context.DeadlineExceeded, errors.New("must-not-print-custom-store-message")))
	limiter.emit(time.Unix(1, 0), logger, r)

	var row map[string]any
	if err := json.Unmarshal(log.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	if len(row) != 8 || row["msg"] != "BSC BNB observation" || row["level"] != "WARN" ||
		row["stage"] != "finalized_boundary" || row["state"] != "failed" || row["reason"] != "source_evidence" ||
		row["lag_bucket"] != "unknown" || row["advanced"] != float64(0) {
		t.Fatalf("unexpected safe diagnostic: %s", log.String())
	}

	for _, tt := range []struct {
		err  error
		want bnbObservationReason
	}{
		{bnbsource.ErrLimit, "source_limit"},
		{bnbsource.ErrRateLimited, "source_http_429"},
		{bnbsource.ErrRPCQuota, "source_rpc_quota"},
		{bnbsource.ErrProviderBackoff, "source_retry_after"},
		{bnbsource.ErrRateCooldown, "source_cooldown"},
		{bnbsource.ErrUnavailable, "source_unavailable"},
		{bnbstore.ErrUnavailable, "store_unavailable"},
		{bnbstore.ErrFrontierHeld, "frontier_held"},
		{bnbstore.ErrFrontierProbePending, "probe_pending"},
		{bnbstore.ErrStale, "stale_snapshot"},
		{bnbstore.ErrCommitUnknown, "commit_unknown"},
		{context.DeadlineExceeded, "deadline"},
		{unsafeBNBLogError{}, "unknown"},
	} {
		if got := bnbObservationReasonFor(tt.err); got != tt.want {
			t.Errorf("reason=%s want %s", got, tt.want)
		}
	}
	r = bnbObservationReport{stage: bnbStageBoundary}
	r.cause(bnbReasonStaleHead)
	r.complete(0, bnbsource.ErrUnavailable)
	if r.reason != bnbReasonStaleHead {
		t.Fatalf("lost exact first reason: %s", r.reason)
	}
}

func TestBNBObservationReportPartialAndCooling(t *testing.T) {
	for _, n := range []uint64{8, 12, workspaceBNBPassBlocks, workspaceBNBPassBlocks + 1} {
		var r bnbObservationReport
		r.complete(n, nil)
		if want := min(n, workspaceBNBPassBlocks); r.advanced != want {
			t.Fatalf("reported %d advanced blocks for %d, want %d", r.advanced, n, want)
		}
	}
	var partial bnbObservationReport
	partial.observeLag(100, 33400)
	partial.partial(100, 33400)
	partial.complete(4, nil)
	if partial.stage != bnbStageContinuation || partial.outcome != bnbOutcomeContinuing ||
		partial.reason != "" || partial.lagBucket != "over_1024" || partial.advanced != 4 {
		t.Fatalf("bounded partial progress misclassified: %+v", partial)
	}
	var sameHeight bnbObservationReport
	sameHeight.partial(100, 100) // caller already found the hash or time is different
	sameHeight.complete(0, nil)
	if sameHeight.outcome != bnbOutcomeBlocked || sameHeight.reason != bnbReasonTipMismatch {
		t.Fatal("unmatched tip is not catch up or ready")
	}
	var disabled *BNBObservationWorker
	var report bnbObservationReport
	if count, err := disabled.step(context.Background(), &report); count != 0 ||
		!errors.Is(err, ErrBNBObservationDisabled) || report.outcome != "" {
		t.Fatalf("disabled observation must be silent: %+v", report)
	}
	rpc := bnbsource.NewVerifier(nil)
	unprepared := &BNBObservationWorker{source: rpc}
	if count, err := unprepared.step(context.Background(), &report); count != 0 ||
		!errors.Is(err, ErrBNBObservationUnprepared) || report.reason != "unprepared" {
		t.Fatalf("Step error contract changed: %d %v %+v", count, err, report)
	}
	report.complete(0, ErrBNBObservationCooling)
	if report.outcome != "" {
		t.Fatal("cooling is not failure or ready")
	}
}

func TestBNBObservationReportThrottlesAndRetainsFirstWarning(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	limiter := bnbObservationLog{}
	start := time.Unix(10, 0)
	status := bnbObservationReport{stage: bnbStageContinuation, outcome: bnbOutcomeContinuing, lagBucket: "9_64", advanced: 4}
	failed := bnbObservationReport{stage: bnbStagePersistence, outcome: bnbOutcomeFailed, reason: "commit_unknown"}
	cooling := bnbObservationReport{}
	limiter.emit(start, logger, status)
	limiter.emit(start.Add(time.Second), logger, cooling)
	limiter.emit(start.Add(2*time.Second), logger, failed)
	for second := 3; second < 62; second++ {
		now := start.Add(time.Duration(second) * time.Second)
		limiter.emit(now, logger, status)
		limiter.emit(now, logger, failed)
	}
	if strings.Count(log.String(), "level=INFO") != 2 || strings.Count(log.String(), "level=WARN") != 1 {
		t.Fatalf("unexpected reports before next warning window: %s", log.String())
	}
	limiter.emit(start.Add(62*time.Second), logger, failed)
	if strings.Count(log.String(), "level=WARN") != 2 ||
		!strings.Contains(log.String(), "stage=persistence state=failed reason=commit_unknown") {
		t.Fatalf("first or periodic failure missing: %s", log.String())
	}
}

func TestBNBObservationReportEmitsOnlyConfirmedRedactedLaneTransitions(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	l := bnbObservationLog{}
	at := time.Unix(10, 0)
	primary := bnbObservationReport{stage: bnbStageContinuation, outcome: bnbOutcomeContinuing, lane: bnbLanePrimary}
	rejected := bnbObservationReport{stage: bnbStageBoundary, outcome: bnbOutcomeFailed, lane: bnbLaneReserve}
	reserve := primary
	reserve.lane = bnbLaneReserve
	l.emit(at, logger, primary)
	l.emit(at.Add(time.Second), logger, rejected)
	if strings.Contains(buf.String(), "read lane changed") || !strings.Contains(buf.String(), "read_lane=reserve") {
		t.Fatalf("failed lane must be visible, not confirmed: %s", buf.String())
	}
	l.emit(at.Add(2*time.Second), logger, reserve)
	l.emit(at.Add(3*time.Second), logger, primary)
	l.emit(at.Add(4*time.Second), logger, reserve)
	l.emit(at.Add(5*time.Second), logger, primary)
	fake := reserve
	fake.lane = bnbObservationLane("https://never-print.invalid/secret")
	l.emit(at.Add(time.Minute), logger, fake)
	out := buf.String()
	if strings.Count(out, "read lane changed") != 2 || !strings.Contains(out, "from_lane=primary to_lane=reserve") ||
		!strings.Contains(out, "from_lane=reserve to_lane=primary") || strings.Contains(out, "secret") {
		t.Fatalf("unexpected transition diagnostics: %s", out)
	}
	var fresh bnbObservationLog
	buf.Reset()
	fresh.emit(at, logger, reserve)
	if !strings.Contains(buf.String(), "from_lane=initial to_lane=reserve") {
		t.Fatal("cold reserve selection was invisible")
	}
}
