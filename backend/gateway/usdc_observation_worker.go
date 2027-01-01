package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

var ErrUSDCObservationDisabled = errors.New("BSC USDC observation is not explicitly enabled")
var errUSDCHeadNotFresh = fmt.Errorf("%w: USDC finalized view not fresh", scanner.ErrUnavailable)

type USDCObservationConfig struct {
	Enabled     bool
	MaxBlocks   uint64
	GroupSize   int
	ReadyMaxLag uint64
}

// USDCObservationWorker stages already-enrolled USDC watches against one
// configured source per pass. The optional paused-issuance recovery profile
// pins one of two qualified lanes. The observer cannot enroll recipients,
// settle money or register migrations.
type USDCObservationWorker struct {
	mu              sync.Mutex
	store           usdcstore.Store
	source          *scanner.HTTP
	scan            scanner.Scanner
	established     bool
	lastGood        scanner.Header
	fair            *usdcFairRotation
	applyGate       usdcApplyGate
	recovery        *scanner.USDCRecovery
	lastRecovery    string
	recoveryReading usdcRecoveryReading

	readyMu     sync.RWMutex
	readyView   usdcReadyView
	readyMaxLag uint64
}

// The caller owns the explicitly selected HTTP client and closes it only
// after the worker is stopped. Existing BSC-USDT workers do not use this path.
func NewUSDCObservationWorker(db *sql.DB, source *scanner.HTTP, cfg USDCObservationConfig) (*USDCObservationWorker, error) {
	return newUSDCObservationWorker(db, source, cfg, false)
}

// The extra argument is an internal laboratory seam. No exported config,
// environment flag, operator setting or ordinary runtime enables it.
func newUSDCObservationWorker(db *sql.DB, source *scanner.HTTP, cfg USDCObservationConfig, fairObservation bool) (*USDCObservationWorker, error) {
	if !cfg.Enabled {
		return nil, ErrUSDCObservationDisabled
	}
	if cfg.MaxBlocks == 0 {
		cfg.MaxBlocks = 64
	}
	if cfg.GroupSize == 0 {
		cfg.GroupSize = 32
	}
	if cfg.ReadyMaxLag == 0 {
		cfg.ReadyMaxLag = 8
	}
	if db == nil || source == nil || cfg.MaxBlocks > 4096 || cfg.GroupSize < 1 || cfg.GroupSize > 256 || cfg.ReadyMaxLag > 256 {
		return nil, scanner.ErrCursor
	}
	w := &USDCObservationWorker{store: usdcstore.Store{DB: db, Fence: usdcstore.NewSettlementFence()}, source: source,
		applyGate: make(usdcApplyGate, 1), readyMaxLag: cfg.ReadyMaxLag,
		scan: scanner.Scanner{TokenScope: scanner.USDCOnly, MaxBlocks: cfg.MaxBlocks, GroupSize: cfg.GroupSize}}
	if fairObservation {
		w.fair = &usdcFairRotation{}
	}
	return w, nil
}

type usdcPinnedSource struct {
	*scanner.HTTP
	head scanner.Header
}

func (p usdcPinnedSource) Finalized(context.Context) (scanner.Header, error) { return p.head, nil }

type usdcObservationRange struct {
	usdcstore.Store
	checkpoint  []scanner.Cursor
	established bool
	recheck     func(context.Context, uint64) (scanner.Header, error)
	end         *scanner.Header
	applyGate   usdcApplyGate
}

func (s usdcObservationRange) SupportsTokenScope(scope scanner.TokenScope) bool {
	return scope == scanner.USDCOnly
}
func (s usdcObservationRange) Snapshot(context.Context) ([]scanner.Cursor, error) {
	return slices.Clone(s.checkpoint), nil
}
func (s usdcObservationRange) CommitRange(ctx context.Context, c []scanner.Cursor, h scanner.Header, e []scanner.Event) error {
	release, err := s.applyGate.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	err = s.CommitObservations(ctx, c, h, e, s.established)
	if err == nil {
		*s.end = h
	} else if s.established && errors.Is(err, scanner.ErrFinality) {
		return errUSDCDurableHold
	}
	return err
}
func (s usdcObservationRange) Halt(ctx context.Context, cs []scanner.Cursor, observed scanner.Header) error {
	if !s.established {
		// A newly established process must not create an incident solely
		// because its candidate source disagreed with a stored checkpoint.
		return scanner.ErrAdmissionContradiction
	}
	if len(cs) == 0 || observed.Height != cs[0].Height {
		// A conflicting view beyond the saved checkpoint did not disprove
		// old evidence. Invalidate source health, not financial history.
		return scanner.ErrInvalid
	}
	again, err := s.recheck(ctx, observed.Height)
	if err != nil {
		return err
	}
	if again != observed {
		return scanner.ErrInvalid
	}
	return holdUSDCCheckpoint(ctx, s.DB, cs, observed)
}

// Step reads at most one bounded range, against one pinned endpoint. When
// no USDC watch has been explicitly enrolled it does not call RPC or change
// either rail. A skipped, stale or failed initial pass does not establish a
// source. Previously enrolled invoices remain observable after callback
// opt-out. The issuer's readiness check applies only to new obligations.
func (w *USDCObservationWorker) Step(ctx context.Context) (bool, error) {
	return w.step(ctx, nil)
}

func (w *USDCObservationWorker) stepForSchedule(ctx context.Context) (advanced, caughtUp bool, err error) {
	advanced, err = w.step(ctx, &caughtUp)
	return
}

func (w *USDCObservationWorker) step(ctx context.Context, caughtUp *bool) (bool, error) {
	if w == nil || w.source == nil {
		return false, ErrUSDCObservationDisabled
	}
	if ctx == nil {
		return false, scanner.ErrCursor
	}
	defer w.source.USDCFinancialScope()()
	w.mu.Lock()
	defer w.mu.Unlock()
	acceptGrowth := false
	defer func() { w.scan.FinishWorkspaceUSDCRangeGrowth(acceptGrowth && ctx.Err() == nil) }()
	fail := func(err error) (bool, error) {
		w.established = false
		w.clearReadyView()
		if w.recovery != nil {
			w.readyMu.Lock()
			w.recoveryReading = usdcRecoveryReading{}
			w.readyMu.Unlock()
		}
		return false, err
	}
	didReconcile, reconcileErr := w.store.ReconcileOne(ctx)
	if errors.Is(reconcileErr, scanner.ErrFinality) {
		reconcileErr = nil // the saved proof is now a durable incident
	}
	cp, err := w.store.Snapshot(ctx)
	if err != nil {
		return fail(err)
	}
	if len(cp) == 0 {
		if didReconcile {
			return false, reconcileErr
		}
		return fail(nil)
	}
	if w.recovery != nil {
		return w.recoverUSDC(ctx, cp, caughtUp, didReconcile, reconcileErr)
	}
	head, err := w.source.Finalized(ctx)
	if err != nil {
		return fail(err)
	}
	if age := time.Since(time.Unix(int64(head.Time), 0)); head.Height == 0 || head.Time == 0 || age > time.Minute || age < -10*time.Second {
		return fail(errUSDCHeadNotFresh)
	}
	if head.Height < cp[0].Height || head.Height < w.lastGood.Height {
		return fail(scanner.ErrSourceBehind)
	}
	if !w.established {
		numeric, err := w.source.Header(ctx, head.Height)
		if err != nil {
			return fail(err)
		}
		if numeric != head {
			return fail(scanner.ErrAdmissionContradiction)
		}
	}
	if w.fair != nil {
		cp, err = w.fair.choose(ctx, head, cp, w.store.SelectFairObservation)
		if err != nil {
			return fail(err)
		}
	}
	steady := w.established && !didReconcile && reconcileErr == nil &&
		(head.Height != w.lastGood.Height || head == w.lastGood)
	if !steady {
		w.scan.FinishWorkspaceUSDCRangeGrowth(false)
	}
	w.scan.Source = usdcPinnedSource{w.source, head}
	var end scanner.Header
	w.scan.Store = usdcObservationRange{Store: w.store, checkpoint: cp, established: w.established,
		recheck: w.source.Header, end: &end, applyGate: w.applyGate}
	advanced, err := w.scan.Step(ctx)
	var pending *usdcstore.PendingCanonicalConflict
	if errors.As(err, &pending) {
		// Exact conflict is still retained by the scoped fence. An
		// unavailable incident write neither dequalifies this source nor
		// invalidates unrelated established recipients' attestations.
		return false, err
	}
	if errors.Is(err, errUSDCDurableHold) {
		w.updateReadyView(head, cp, scanner.Header{})
		w.lastGood = head
		return false, err
	}
	if err != nil {
		return fail(err)
	}
	if !advanced {
		// The cohort is already at the exact verified head. This can
		// renew proof for a checked durable checkpoint without jumping.
		end = head
	}
	w.updateReadyView(head, cp, end)
	w.lastGood = head
	w.established = w.established || advanced
	if caughtUp != nil && advanced && end == head && !didReconcile && reconcileErr == nil {
		*caughtUp = usdcCaughtUpForSchedule(ctx, w.store.DB, head)
	}
	acceptGrowth = steady && advanced
	return advanced, nil
}

// This optional scalar decision runs once after a successful stock commit at
// the pinned head. In-memory blocked watches may conservatively retain fast
// polling. An empty, split or oversized scope, or a query failure, stays fast.
// The sort uses the existing partial (height, recipient) cursor index.
func usdcCaughtUpForSchedule(ctx context.Context, db *sql.DB, head scanner.Header) bool {
	check, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	var caughtUp bool
	err := db.QueryRowContext(check, `SELECT count(*) BETWEEN 1 AND 256
	   AND coalesce(bool_and((height,block_hash)=($1,$2)),false)
	   FROM (SELECT height,block_hash FROM huetix_m0.usdc_scan_cursors WHERE NOT incident
	         ORDER BY height,recipient LIMIT 257) AS scopes`, head.Height, head.Hash).Scan(&caughtUp)
	return err == nil && check.Err() == nil && caughtUp
}
