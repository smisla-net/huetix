package gateway

import (
	"context"
	"sync"
	"time"
)

// A waiter follows the in-process scan and can cross a scheduling pause
// after committed catch-up progress. Only a current, scoped publication
// allows a SQL recheck. Both transactions still independently fence issuance.
type bnbGrossRefresh struct {
	done                  chan struct{}
	series                <-chan struct{}                 // identity of the first pass in a continuous sequence
	scanDone              <-chan struct{}                 // protected by grossMu
	superseded            chan struct{}                   // protected by grossMu
	catchingUp            bool                            // protected by grossMu
	finishedAt            time.Time                       // protected by grossMu
	rechecking            map[string]string               // previously certified workspace recipients, never evidence
	workspacePublications map[string]*bnbGrossPublication // immutable after this refresh starts
	issues                bnbIssueWindow
}

type bnbGrossPublication struct {
	ready chan struct{}
	once  sync.Once
}

func (w *BNBObservationWorker) beginGrossRefresh() func() {
	w.grossMu.Lock()
	refresh := &bnbGrossRefresh{done: make(chan struct{}), superseded: make(chan struct{})}
	refresh.series = refresh.superseded
	var replaced chan struct{}
	if previous := w.grossRefresh; previous != nil {
		replaced = previous.superseded
		if previous.canContinue() {
			refresh.series, refresh.scanDone = previous.series, previous.scanDone
		}
	}
	if len(w.workspacePilots) != 0 {
		refresh.issues.idle = make(chan struct{}, 1)
		refresh.workspacePublications = make(map[string]*bnbGrossPublication, len(w.workspacePilots))
		for project := range w.workspacePilots {
			refresh.workspacePublications[project] = &bnbGrossPublication{ready: make(chan struct{})}
		}
	}
	if len(w.workspaceProofs) != 0 {
		refresh.rechecking = make(map[string]string, len(w.workspaceProofs))
		for project, proof := range w.workspaceProofs {
			refresh.rechecking[project] = proof.key.Recipient
		}
	}
	w.grossProof = nil
	clear(w.workspaceProofs)
	w.grossRefresh = refresh
	w.grossMu.Unlock()
	if replaced != nil {
		close(replaced)
	}
	return func() {
		w.grossMu.Lock()
		refresh.finishedAt = time.Now()
		w.grossMu.Unlock()
		// Wake after releasing the publication lock: a ready waiter
		// must not fail TryRLock against this very completion.
		close(refresh.done)
	}
}

// Called under the step lock, after committing a partial prefix. The step
// receives the scan loop's context, so cancellation can wake a paused waiter.
func (w *BNBObservationWorker) markGrossCatchup(ctx context.Context) {
	w.grossMu.Lock()
	w.grossRefresh.catchingUp = true
	w.grossRefresh.scanDone = ctx.Done()
	w.grossMu.Unlock()
}

// The caller holds grossMu.
func (r *bnbGrossRefresh) canContinue() bool {
	select {
	case <-r.scanDone:
		return false
	default:
		return r.catchingUp
	}
}

// A settings read can race a healthy scan while its old proof is revoked.
// Wait for at most that scan, without holding a lock or database connection.
// Completion only permits another read of the current capability.
func (w *BNBObservationWorker) waitForStatusRefresh(ctx context.Context, project, recipient string, started time.Time) bool {
	if ctx.Err() != nil || !w.prepared.Load() || !w.grossMu.TryRLock() {
		return false
	}
	refresh := w.grossRefresh
	// A scan may have completed during the first read. Its closed channel
	// permits an immediate retry, but an older failure cannot trigger one.
	wait := refresh != nil && (refresh.finishedAt.IsZero() || !refresh.finishedAt.Before(started)) &&
		recipient != "" && refresh.rechecking[project] == recipient
	w.grossMu.RUnlock()
	if !wait {
		return false
	}
	// Allow a moving full-block scan to finish while leaving the five-second
	// capability handler time to re-read its scope and reauthorize.
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	select {
	case <-refresh.done:
		return ctx.Err() == nil
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}

// Capture is called before a SQL attempt and the returned function only
// after rollback and connection release. No local lock crosses the wait.
func (w *BNBObservationWorker) captureGrossRefresh(project, recipient string) func(context.Context) bool {
	if !w.prepared.Load() {
		return nil
	}
	if w.workspacePilots != nil {
		p := w.pilotFor(project)
		if p == nil || p.Recipient != recipient {
			return nil
		}
	} else if w.grossRecipient == "" || w.grossRecipient != recipient {
		return nil
	}
	if !w.grossMu.TryRLock() {
		return nil
	}
	saved := w.grossRefresh
	following := saved != nil && (saved.finishedAt.IsZero() || saved.catchingUp)
	w.grossMu.RUnlock()
	return func(ctx context.Context) bool {
		return w.waitForGrossPublication(ctx, project, recipient, saved, following)
	}
}

func (w *BNBObservationWorker) waitForGrossPublication(ctx context.Context, project, recipient string, observed *bnbGrossRefresh, following bool) bool {
	for ctx.Err() == nil && w.grossMu.TryRLock() {
		target := w.grossRefresh
		// An idle capture can follow a new scan, or join a known catch-up
		// pause. A waiter already following a scan crosses generations
		// only through a continuous series of passes with committed
		// catch-up progress. The pass after a terminal pass starts a new series.
		if !w.prepared.Load() || target == nil ||
			(following && target != observed && (!observed.canContinue() || target.series != observed.series)) ||
			(!following && target == observed) {
			w.grossMu.RUnlock()
			return false
		}
		stopped := target.scanDone
		select {
		case <-stopped:
			w.grossMu.RUnlock()
			return false
		default:
		}
		if p := w.grossProofFor(project); p != nil {
			ready := p.key.Project == project && p.key.Recipient == recipient &&
				p.evidence.ValidFor(w.source, recipient)
			w.grossMu.RUnlock()
			return ready && ctx.Err() == nil
		}

		var publication, changed <-chan struct{}
		if target.finishedAt.IsZero() {
			changed = target.done
			if p := target.workspacePublications[project]; p != nil {
				publication = p.ready
			}
		} else if target.catchingUp {
			changed = target.superseded
		}
		// A signalled publication without the current proof was revoked.
		// Check under the same lock as the proof so a just-published proof
		// cannot race this check and be mistaken for a revoked one.
		select {
		case <-publication:
			w.grossMu.RUnlock()
			return false
		default:
		}
		w.grossMu.RUnlock()
		if changed == nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-stopped:
			return false
		case <-publication:
		case <-changed:
		}
		observed, following = target, true
	}
	return false
}
