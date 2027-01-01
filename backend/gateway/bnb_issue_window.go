package gateway

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

// A cold HTTPS quote can outlast the ordinary pause at a checked tip.
// Allow up to three seconds in total from scan completion, never per order.
// This is a scheduling limit, independent of the proof's block-time expiry.
const bnbIssueWindowLimit = 3 * time.Second

type bnbIssueWindow struct {
	active atomic.Int64
	idle   chan struct{}
}

// Called after the authorized preflight released its SQL and local locks.
// Only the exact in-memory publication can influence this scan's pause.
func (w *BNBObservationWorker) trackWorkspaceIssue(key bnbstore.GrossIssueKey) func() {
	if !w.grossMu.TryRLock() {
		return nil
	}
	defer w.grossMu.RUnlock()
	r := w.grossRefresh
	p := w.grossProofFor(key.Project)
	if !w.prepared.Load() || r == nil || r.issues.idle == nil || p == nil || p.key != key ||
		!p.evidence.ValidFor(w.source, key.Recipient) {
		return nil
	}
	r.issues.active.Add(1)
	return func() {
		if r.issues.active.Add(-1) == 0 {
			select {
			case r.issues.idle <- struct{}{}:
			default:
			}
		}
	}
}

// The normal poll floor has already elapsed. Never defer recovery, a hold
// or a failed probe. A later scan gets its own counter and wakeup channel.
func (w *BNBObservationWorker) waitWorkspaceIssues(ctx context.Context, report bnbObservationReport, n uint64, err error) bool {
	if w.workspacePilots == nil || err != nil || n == 0 || report.outcome != bnbOutcomeTipChecked || report.reason != "" {
		return true
	}
	if !w.grossMu.TryRLock() {
		return true
	}
	r := w.grossRefresh
	if r == nil || r.finishedAt.IsZero() || r.issues.active.Load() == 0 || len(w.workspaceProofs) == 0 {
		w.grossMu.RUnlock()
		return true
	}
	left := time.Until(r.finishedAt.Add(bnbIssueWindowLimit))
	w.grossMu.RUnlock()
	if left <= 0 {
		return true
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	for r.issues.active.Load() > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case <-r.issues.idle:
			// Another issue may have started after the last idle signal.
		}
	}
	return true
}
