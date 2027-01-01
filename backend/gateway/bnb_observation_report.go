package gateway

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

type bnbObservationStage string

const (
	bnbStageAdmission    bnbObservationStage = "admission"
	bnbStagePersistence  bnbObservationStage = "persistence"
	bnbStageBoundary     bnbObservationStage = "finalized_boundary"
	bnbStageContinuation bnbObservationStage = "continuation"
	bnbStageProof        bnbObservationStage = "issuance_proof"
)

type bnbObservationOutcome string

const (
	bnbOutcomeFailed     bnbObservationOutcome = "failed"
	bnbOutcomeBlocked    bnbObservationOutcome = "blocked"
	bnbOutcomeContinuing bnbObservationOutcome = "catching_up"
	bnbOutcomeTipChecked bnbObservationOutcome = "tip_checked"
)

type bnbObservationReason string

const (
	bnbReasonNoWatches       bnbObservationReason = "no_watches"
	bnbReasonNotAdmitted     bnbObservationReason = "not_admitted"
	bnbReasonStaleHead       bnbObservationReason = "stale_head"
	bnbReasonBehindCursor    bnbObservationReason = "behind_cursor"
	bnbReasonTipMismatch     bnbObservationReason = "tip_mismatch"
	bnbReasonProofNotReady   bnbObservationReason = "proof_not_ready"
	bnbReasonNoEligibleProof bnbObservationReason = "no_eligible_proof"
)

type bnbObservationLane string

const (
	bnbLanePrimary bnbObservationLane = "primary"
	bnbLaneReserve bnbObservationLane = "reserve"
)

func (l bnbObservationLane) known() bool {
	return l == bnbLanePrimary || l == bnbLaneReserve
}

// Observer only. There is no error, provider value, address, identifier,
// exact height, DB input or proof data in this process-private log record.
type bnbObservationReport struct {
	stage     bnbObservationStage
	outcome   bnbObservationOutcome
	reason    bnbObservationReason
	first     bnbObservationReason
	lagBucket string
	advanced  uint64
	lane      bnbObservationLane
	nextPoll  time.Time
}

func (r *bnbObservationReport) at(stage bnbObservationStage) {
	if r != nil {
		r.stage = stage
	}
}

func (r *bnbObservationReport) reading(lane bnbObservationLane) {
	if r != nil && lane.known() {
		r.lane = lane
	}
}

func (r *bnbObservationReport) status(outcome bnbObservationOutcome, reason bnbObservationReason) {
	if r != nil {
		r.outcome, r.reason = outcome, reason
	}
}

func (r *bnbObservationReport) cause(reason bnbObservationReason) {
	if r != nil && r.first == "" {
		r.first = reason
	}
}

func (r *bnbObservationReport) failed(err error) {
	if r != nil && r.first == "" {
		r.first = bnbObservationReasonFor(err)
	}
}

func (r *bnbObservationReport) observeLag(cursor, head uint64) {
	if r == nil {
		return
	}
	if cursor > head {
		r.lagBucket = ""
		return
	}
	switch lag := head - cursor; {
	case lag == 0:
		r.lagBucket = "zero"
	case lag <= 8:
		r.lagBucket = "1_8"
	case lag <= 64:
		r.lagBucket = "9_64"
	case lag <= 1024:
		r.lagBucket = "65_1024"
	default:
		r.lagBucket = "over_1024"
	}
}

func (r *bnbObservationReport) partial(cursor, head uint64) {
	r.at(bnbStageContinuation)
	if cursor < head {
		r.status(bnbOutcomeContinuing, "")
	} else {
		r.status(bnbOutcomeBlocked, bnbReasonTipMismatch)
	}
}

func (r *bnbObservationReport) complete(advanced uint64, err error) {
	if r == nil {
		return
	}
	r.advanced = min(advanced, workspaceBNBPassBlocks)
	if errors.Is(err, ErrBNBObservationCooling) || errors.Is(err, ErrBNBObservationDisabled) {
		r.outcome = ""
		return
	}
	if err != nil {
		r.failed(err)
		r.outcome, r.reason = bnbOutcomeFailed, r.first
	}
}

func bnbObservationReasonFor(err error) bnbObservationReason {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, ErrBNBObservationUnprepared):
		return "unprepared"
	case errors.Is(err, bnbsource.ErrLimit):
		return "source_limit"
	case errors.Is(err, bnbsource.ErrEvidence):
		return "source_evidence"
	case errors.Is(err, bnbsource.ErrOutsideBoundary):
		return "outside_boundary"
	case errors.Is(err, bnbstore.ErrFrontierHeld):
		return "frontier_held"
	case errors.Is(err, bnbstore.ErrFrontierProbePending):
		return "probe_pending"
	case errors.Is(err, bnbstore.ErrCommitUnknown):
		return "commit_unknown"
	case errors.Is(err, bnbstore.ErrConflict):
		return "conflict"
	case errors.Is(err, bnbstore.ErrStale):
		return "stale_snapshot"
	case errors.Is(err, bnbstore.ErrUninitialized):
		return "uninitialized"
	case errors.Is(err, bnbstore.ErrInvalid):
		return "invalid_state"
	case errors.Is(err, bnbsource.ErrRateLimited):
		return "source_http_429"
	case errors.Is(err, bnbsource.ErrRPCQuota):
		return "source_rpc_quota"
	case errors.Is(err, bnbsource.ErrProviderBackoff):
		return "source_retry_after"
	case errors.Is(err, bnbsource.ErrRateCooldown):
		return "source_cooldown"
	case errors.Is(err, bnbsource.ErrUnavailable):
		return "source_unavailable"
	case errors.Is(err, bnbstore.ErrUnavailable):
		return "store_unavailable"
	default:
		return "unknown"
	}
}

// One status and one failure per minute, so a catch-up status cannot hide
// the first failed pass. Only observe's single goroutine uses the limiter.
type bnbObservationLog struct {
	nextStatus               time.Time
	nextFailure              time.Time
	confirmedLane            bnbObservationLane
	nextPrimary, nextReserve time.Time
}

func (l *bnbObservationLog) emit(now time.Time, logger *slog.Logger, r bnbObservationReport) {
	if r.outcome == "" {
		return
	}
	l.emitLaneTransition(now, logger, r)
	next, level := &l.nextStatus, slog.LevelInfo
	if r.outcome == bnbOutcomeFailed {
		next, level = &l.nextFailure, slog.LevelWarn
	}
	if now.Before(*next) {
		return
	}
	*next = now.Add(time.Minute)
	lag := r.lagBucket
	if lag == "" {
		lag = "unknown"
	}
	attrs := []slog.Attr{
		slog.String("stage", string(r.stage)), slog.String("state", string(r.outcome)), slog.String("reason", string(r.reason)),
		slog.String("lag_bucket", lag), slog.Uint64("advanced", r.advanced),
	}
	if r.lane.known() {
		attrs = append(attrs, slog.String("read_lane", string(r.lane)))
	}
	logger.LogAttrs(context.Background(), level, "BSC BNB observation", attrs...)
}

// A failed/rejected lane is not a confirmed switch. This is source
// telemetry only: neither phase means checkout is ready to issue.
func (l *bnbObservationLog) emitLaneTransition(now time.Time, logger *slog.Logger, r bnbObservationReport) {
	if !r.lane.known() || (r.outcome != bnbOutcomeContinuing && r.outcome != bnbOutcomeTipChecked) || r.lane == l.confirmedLane {
		return
	}
	prev := l.confirmedLane
	l.confirmedLane = r.lane
	if prev == "" && r.lane == bnbLanePrimary {
		return // avoid adding a startup heartbeat for an unchanged primary
	}
	next := &l.nextPrimary
	if r.lane == bnbLaneReserve {
		next = &l.nextReserve
	}
	if now.Before(*next) {
		return
	}
	*next = now.Add(30 * time.Second)
	if prev == "" {
		prev = "initial"
	}
	logger.Info("BSC BNB read lane changed", "from_lane", string(prev), "to_lane", string(r.lane))
}
