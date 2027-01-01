package scanner

import (
	"context"
	"time"
)

const cursorPublicationWait = 50 * time.Millisecond

// ReadinessSnapshot carries the source status and the private fence for an
// independently read cursor. It is local to the Worker that took it.
type ReadinessSnapshot struct {
	Status
	epoch       uint64
	gapEpoch    uint64
	publication *cursorPublication
}

type cursorPublication struct {
	from, to uint64
	done     chan struct{}
	advanced bool // read only after done closes
}

func (w *Worker) beginCursorPublication(target uint64) *cursorPublication {
	w.mu.Lock()
	defer w.mu.Unlock()
	if target <= w.status.Finalized {
		return nil
	}
	p := &cursorPublication{from: w.status.Finalized, to: target, done: make(chan struct{})}
	w.publication = p
	return p
}

// CursorReadCurrent checks that the source stayed healthy and did not move
// backwards while a cursor was read. A refreshed status never extends the
// lifetime of the original snapshot.
func (w *Worker) CursorReadCurrent(before, after ReadinessSnapshot, now time.Time) bool {
	return w.recipientReadSourceReadyAt(before.Status, now) && w.recipientReadSourceReadyAt(after.Status, now) &&
		after.Finalized >= before.Finalized && before.SourceGeneration == after.SourceGeneration &&
		before.ActiveSource == after.ActiveSource && before.epoch == after.epoch
}

// CursorPublicationCurrent also fences intervening gaps and non-qualifying
// passes. Only a publication retry needs these global gap conditions.
func (w *Worker) CursorPublicationCurrent(before, after ReadinessSnapshot, now time.Time) bool {
	return before.LastPassOK && after.LastPassOK && before.GapReason == "" && after.GapReason == "" &&
		before.gapEpoch == after.gapEpoch && !now.Before(before.RetryAt) && !now.Before(after.RetryAt) &&
		w.CursorReadCurrent(before, after, now)
}

// RetryCursorPublication recognizes an ahead cursor during this worker's own
// forward pass. The returned snapshot can bracket one fresh SQL read. A
// completion is never itself cursor evidence.
func (w *Worker) RetryCursorPublication(ctx context.Context, original ReadinessSnapshot, height uint64) (ReadinessSnapshot, bool) {
	return w.retryCursorPublication(ctx, original, height, time.Now)
}

func (w *Worker) retryCursorPublication(ctx context.Context, original ReadinessSnapshot, height uint64, now func() time.Time) (ReadinessSnapshot, bool) {
	current := w.ReadinessSnapshot()
	p := current.publication
	if p == nil || height <= original.Finalized || p.from != original.Finalized || height > p.to ||
		current.Finalized > p.to || !w.CursorPublicationCurrent(original, current, now()) || ctx.Err() != nil {
		return current, false
	}
	timer := time.NewTimer(cursorPublicationWait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return w.ReadinessSnapshot(), false
	case <-timer.C:
		return w.ReadinessSnapshot(), false
	case <-p.done:
	}
	current = w.ReadinessSnapshot()
	return current, ctx.Err() == nil && p.advanced && current.publication == p && current.Finalized == p.to &&
		current.Finalized-height <= w.cfg.ReadyMaxLag && w.CursorPublicationCurrent(original, current, now())
}
