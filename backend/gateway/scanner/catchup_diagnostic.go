package scanner

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	catchUpDiagnosticLimit  = 10
	catchUpDiagnosticBudget = 30 * time.Second
)

// CatchUpPassDiagnostic is a timing-only projection. It contains no heights,
// endpoint/recipient identifiers, result bodies, or error text. CommittedSpan
// only reports an acknowledged CommitRange; zero does not resolve an ambiguous
// write outcome. LearnedSpan is meaningful only when ScannerEntered is true.
type CatchUpPassDiagnostic struct {
	CommittedSpan                      uint64
	ScannerEntered                     bool
	LearnedSpan                        uint64
	RangeHalves, GroupHalves, RPCCalls int
	Elapsed, RPCElapsed                time.Duration
	CommitRangeElapsed, OtherElapsed   time.Duration
	// Fixed category, never provider/storage error text.
	Outcome string
}

// CatchUpDiagnosticReport is produced once. Completion is "limit" or "deadline".
// RPCElapsed is wall time in logical HTTP.call invocations, including existing
// retries. CommitRangeElapsed is only the commit-range store operation, not
// total PG time. OtherElapsed includes other SQL, local work and scheduling.
type CatchUpDiagnosticReport struct {
	Completion string
	Passes     []CatchUpPassDiagnostic
}

type catchUpDiagnostic struct {
	mu       sync.Mutex
	end      time.Time
	report   chan CatchUpDiagnosticReport
	entries  []CatchUpPassDiagnostic
	timer    *time.Timer
	finished bool
}

// ArmCatchUpDiagnostic requests one bounded window on this BSC USDT worker.
// No caller is mounted by default. It does not alter scheduling or deadline
// behavior for the worker: it observes only completed passes that began while
// lag was above the issuance limit, and excludes a pass still running at cutoff.
// The one-result buffer makes the handoff independent of consumer progress.
func (w *Worker) ArmCatchUpDiagnostic() (<-chan CatchUpDiagnosticReport, bool) {
	if w == nil || w.source == nil {
		return nil, false
	}
	w.catchUpArm.Lock()
	defer w.catchUpArm.Unlock()
	now := time.Now()
	if previous := w.catchUpDiagnostic.Load(); previous != nil && previous.open(now) {
		return nil, false
	}
	d := startCatchUpDiagnostic(now, catchUpDiagnosticBudget)
	w.catchUpDiagnostic.Store(d)
	return d.report, true
}

func startCatchUpDiagnostic(now time.Time, budget time.Duration) *catchUpDiagnostic {
	d := &catchUpDiagnostic{end: now.Add(budget), report: make(chan CatchUpDiagnosticReport, 1),
		entries: make([]CatchUpPassDiagnostic, 0, catchUpDiagnosticLimit)}
	d.mu.Lock()
	d.timer = time.AfterFunc(time.Until(d.end), func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.finishLocked("deadline")
	})
	d.mu.Unlock()
	return d
}

func (d *catchUpDiagnostic) open(now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.finished && now.Before(d.end)
}

func (d *catchUpDiagnostic) finishLocked(reason string) {
	if d.finished {
		return
	}
	d.finished = true
	d.timer.Stop()
	d.report <- CatchUpDiagnosticReport{Completion: reason, Passes: d.entries}
	close(d.report)
	d.entries = nil
}

func (d *catchUpDiagnostic) add(p CatchUpPassDiagnostic, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return
	}
	if !now.Before(d.end) {
		d.finishLocked("deadline")
		return
	}
	d.entries = append(d.entries, p)
	if len(d.entries) == catchUpDiagnosticLimit {
		d.finishLocked("limit")
	}
}

type catchUpTraceKey struct{}

type catchUpPassTrace struct {
	target *catchUpDiagnostic
	began  time.Time
	entry  CatchUpPassDiagnostic
}

func catchUpTraceFrom(ctx context.Context) *catchUpPassTrace {
	trace, _ := ctx.Value(catchUpTraceKey{}).(*catchUpPassTrace)
	return trace
}

func (w *Worker) beginCatchUpTrace() *catchUpPassTrace {
	d := w.catchUpDiagnostic.Load()
	if d == nil {
		return nil
	}
	now := time.Now()
	if !d.open(now) {
		// Keep the default path free of the diagnostic lock after completion.
		w.catchUpDiagnostic.CompareAndSwap(d, nil)
		return nil
	}
	w.mu.RLock()
	lag := w.status.Lag
	w.mu.RUnlock()
	if lag <= w.cfg.ReadyMaxLag {
		return nil
	}
	return &catchUpPassTrace{target: d, began: now}
}

func (p *catchUpPassTrace) finish(advanced bool, err error, now time.Time) {
	p.entry.Outcome = diagnosticOutcome(advanced, err)
	p.entry.Elapsed = now.Sub(p.began)
	p.entry.OtherElapsed = max(0, p.entry.Elapsed-p.entry.RPCElapsed-p.entry.CommitRangeElapsed)
	p.target.add(p.entry, now)
}

func diagnosticOutcome(advanced bool, err error) string {
	var throttle *rpcCooldownError
	switch {
	case err == nil && advanced:
		return "advanced"
	case err == nil:
		return "no_progress"
	case errors.As(err, &throttle):
		return "throttled"
	case errors.Is(err, ErrRange):
		return "range"
	case errors.Is(err, ErrSourceHistory):
		return "source_history"
	case errors.Is(err, ErrSourceBehind):
		return "source_behind"
	case errors.Is(err, ErrAdmissionContradiction):
		return "admission_contradiction"
	case errors.Is(err, ErrSourceHold):
		return "source_hold"
	case errors.Is(err, ErrFinality):
		return "finality"
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrCursor):
		return "invalid"
	case errors.Is(err, ErrUnavailable):
		return "unavailable"
	case errors.Is(err, ErrStale):
		return "stale"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	default:
		return "other"
	}
}
