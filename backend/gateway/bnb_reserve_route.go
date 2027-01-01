package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

// Changes of lane are between complete passes or before any block read.
// Remember the last accepted target in this process. Across restart the
// original, durable committed cursor is always verified before first use.
type bnbReserveRoute struct {
	accepted  *bnbsource.Header
	failure   error
	retryAt   time.Time
	onReserve bool
}

const bnbReserveRetry = 15 * time.Second

func (r *bnbReserveRoute) accept(b bnbsource.Boundary) {
	h := b.Head()
	r.accepted = &h
}

func (r *bnbReserveRoute) primaryUnavailable(err error) {
	if bnbsource.AllowsRecovery(err) {
		r.failure, r.retryAt = err, time.Now().Add(bnbReserveRetry)
	}
}

func (w *BNBObservationWorker) chooseBNBSource(ctx context.Context, snap bnbstore.Snapshot) (*bnbsource.Client, bnbsource.Boundary, error) {
	primary, reserve := w.source, w.cfg.Reserve
	if reserve == nil {
		b, err := primary.Bound(ctx)
		return primary, b, err
	}
	r := &w.reserveRoute
	if r.failure == nil || !time.Now().Before(r.retryAt) {
		// Bound the primary phase so an ordinary timeout leaves time
		// for the independently verified reserve in the same poll.
		probe, stop := context.WithTimeout(ctx, w.cfg.Budget/2)
		b, err := primary.Bound(probe)
		if err == nil {
			h := b.Head()
			switch {
			case h.Height == snap.Anchor.Height && freshBNBHead(h) && h.Hash != snap.Anchor.Hash:
				// Preserve the original source's explicit same-height hold.
			case !freshBNBHead(h) || h.Height < snap.Anchor.Height ||
				(r.accepted != nil && h.Height < r.accepted.Height):
				// An old but internally consistent source is not a usable
				// failback. Continue qualifying the reserve instead.
				err = bnbsource.ErrUnavailable
			case r.accepted == nil || r.onReserve || r.failure != nil:
				err = primary.CheckContinuation(probe, b, snap.Anchor, snap.BlockTime, r.accepted)
			}
		}
		stop()
		if err == nil {
			r.failure, r.onReserve = nil, false
			return primary, b, nil
		}
		if !bnbsource.AllowsRecovery(err) || ctx.Err() != nil {
			return primary, bnbsource.Boundary{}, err
		}
		r.primaryUnavailable(err)
	}
	b, err := reserve.RecoveryBoundary(ctx, r.failure, snap.Anchor, snap.BlockTime, r.accepted)
	if err == nil {
		r.onReserve = true
	}
	return reserve, b, err
}

// After proven deep progress, the already elapsed verification time counts
// against the poll floor. Near the tip or after any error keep stock delays.
// The minimum yield is intentional even past the floor.
func (w *BNBObservationWorker) observationPause(r bnbObservationReport, n uint64, err error, used time.Duration) time.Duration {
	if n == 0 && err != nil && !errors.Is(err, ErrBNBObservationCooling) {
		return 2 * time.Second
	}
	if w.workspacePilots != nil && err == nil && n > 0 {
		// The snapshot and any queueing preceded poll admission.
		floor := max(w.cfg.MinPoll-used, time.Until(r.nextPoll))
		if r.outcome == bnbOutcomeContinuing && r.lagBucket != "zero" {
			return max(100*time.Millisecond, floor)
		}
		if r.outcome == bnbOutcomeTipChecked && r.reason == "" {
			// Keep a publication interval for callers, but avoid adding a
			// full second of new blocks to each already long healthy scan.
			return max(600*time.Millisecond, floor)
		}
	}
	if err == nil && n > 0 && r.outcome == bnbOutcomeContinuing &&
		w.workspacePilots == nil && (r.lagBucket == "9_64" || r.lagBucket == "65_1024" || r.lagBucket == "over_1024") {
		if w.cfg.ParallelCatchup {
			return max(100*time.Millisecond, w.cfg.MinPoll-used)
		}
	}
	return time.Second
}
