package gateway

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

var (
	ErrBNBObservationDisabled   = errors.New("native BNB observation is not explicitly enabled")
	ErrBNBObservationUnprepared = errors.New("native BNB observation has not prepared its readiness scope")
	ErrBNBObservationCooling    = errors.New("native BNB observation poll is not due")
	ErrBNBInitializationDenied  = errors.New("native BNB initialization was not authorized")
)

// One manually scheduled pass is deliberately bounded even on a long backlog.
// No throughput guarantee follows from this block and wall-clock budget.
type BNBObservationConfig struct {
	Enabled         bool
	MaxBlocks       uint64
	MinPoll         time.Duration
	Budget          time.Duration
	Reserve         *bnbsource.Client // optional; observation only
	ParallelCatchup bool
}

// BNBObservationWorker observes one explicitly configured, pinned source
// and the already-enrolled native BNB watch scope. An explicitly assigned
// independent reserve can cover observations, but never certify issuance.
// The worker enrolls no addresses and books no payments. USDT/USDC cursors and readiness are never consulted.
type BNBObservationWorker struct {
	mu              sync.Mutex
	db              *sql.DB
	store           bnbstore.Store
	readiness       bnbstore.IssuanceReadiness
	source          *bnbsource.Client
	cfg             BNBObservationConfig
	grossRecipient  string
	grossPilot      *bnbstore.GrossPilot
	workspacePilots map[string]bnbstore.GrossPilot
	grossMu         sync.RWMutex
	grossProof      *bnbLiveGrossProof
	workspaceProofs map[string]bnbLiveGrossProof
	grossRefresh    *bnbGrossRefresh
	prepared        atomic.Bool
	checked         atomic.Bool
	next            time.Time
	reserveRoute    bnbReserveRoute
}

type bnbLiveGrossProof struct {
	key      bnbstore.GrossIssueKey
	evidence bnbsource.RecipientEvidence
}

// Never hold this mutex across RPC or when taking a database lock. The
// issuer takes its own SQL locks first, then a short local proof lease.
func (w *BNBObservationWorker) clearGrossProof() {
	w.grossMu.Lock()
	w.grossProof = nil
	clear(w.workspaceProofs)
	var stopped chan struct{}
	if r := w.grossRefresh; r != nil && r.catchingUp {
		// A blocked next step can revoke a partial pass without starting
		// a new one. End that handoff and wake its waiters.
		r.catchingUp = false
		stopped, r.superseded = r.superseded, nil
	}
	w.grossMu.Unlock()
	if stopped != nil {
		close(stopped)
	}
}

func (w *BNBObservationWorker) publishGrossProof(p bnbLiveGrossProof) {
	w.grossMu.Lock()
	if !p.evidence.ValidFor(w.source, p.key.Recipient) {
		w.grossMu.Unlock()
		return
	}
	var publication *bnbGrossPublication
	if w.workspaceProofs != nil {
		w.workspaceProofs[p.key.Project] = p
		if pilot, ok := w.workspacePilots[p.key.Project]; ok && pilot.Recipient == p.key.Recipient && w.grossRefresh != nil {
			publication = w.grossRefresh.workspacePublications[p.key.Project]
		}
	} else if p.key.Recipient == w.grossRecipient {
		w.grossProof = &p
	}
	w.grossMu.Unlock()
	// A ready issuer must be able to recheck its scope without contending
	// with the publication that woke it.
	if publication != nil {
		publication.once.Do(func() { close(publication.ready) })
	}
}

// The caller holds grossMu.
func (w *BNBObservationWorker) grossProofFor(project string) *bnbLiveGrossProof {
	if w.workspaceProofs != nil {
		if p, ok := w.workspaceProofs[project]; ok {
			return &p
		}
		return nil
	}
	return w.grossProof
}

func (w *BNBObservationWorker) pilotFor(project string) *bnbstore.GrossPilot {
	if w.workspacePilots != nil {
		if p, ok := w.workspacePilots[project]; ok {
			return &p
		}
		return nil
	}
	if w.grossPilot != nil && w.grossPilot.Project == project {
		return w.grossPilot
	}
	return nil
}

func (w *BNBObservationWorker) grossProofKey(project, recipient string) (bnbstore.GrossIssueKey, bool) {
	w.grossMu.RLock()
	defer w.grossMu.RUnlock()
	p := w.grossProofFor(project)
	if p == nil || p.key.Project != project || p.key.Recipient != recipient ||
		!p.evidence.ValidFor(w.source, recipient) {
		return bnbstore.GrossIssueKey{}, false
	}
	return p.key, true
}

func (w *BNBObservationWorker) holdGrossProof(key bnbstore.GrossIssueKey) (func() bool, func()) {
	// A waiting revocation is a failed readiness check, not a queue to
	// join with a database connection and scoped SQL locks held.
	if !w.grossMu.TryRLock() {
		return nil, nil
	}
	p := w.grossProofFor(key.Project)
	if !w.prepared.Load() || p == nil || p.key != key || !p.evidence.ValidFor(w.source, key.Recipient) {
		w.grossMu.RUnlock()
		return nil, nil
	}
	return func() bool { return p.evidence.ValidFor(w.source, key.Recipient) }, w.grossMu.RUnlock
}

func NewBNBObservationWorker(db *sql.DB, source *bnbsource.Client, cfg BNBObservationConfig) (*BNBObservationWorker, error) {
	return newBNBObservationWorker(db, source, cfg, 8)
}

func newBNBObservationWorker(db *sql.DB, source *bnbsource.Client, cfg BNBObservationConfig, limit uint64) (*BNBObservationWorker, error) {
	if !cfg.Enabled {
		return nil, ErrBNBObservationDisabled
	}
	if cfg.MaxBlocks == 0 {
		cfg.MaxBlocks = 4
	}
	if cfg.MinPoll == 0 {
		cfg.MinPoll = time.Second
	}
	if cfg.Budget == 0 {
		cfg.Budget = 15 * time.Second
	}
	if db == nil || source == nil || cfg.Reserve == source || cfg.MaxBlocks > limit || cfg.MinPoll < 500*time.Millisecond ||
		cfg.MinPoll > time.Minute || cfg.Budget < time.Second || cfg.Budget > 30*time.Second {
		return nil, bnbstore.ErrInvalid
	}
	return &BNBObservationWorker{
		db: db, store: bnbstore.Store{DB: db}, readiness: bnbstore.IssuanceReadiness{DB: db}, source: source, cfg: cfg,
	}, nil
}

// Prepare invalidates old native issuance certificates before an external
// startup coordinator can expose its issuer. It makes no RPC call, leaves
// sticky holds intact and never changes the durable coverage frontier.
func (w *BNBObservationWorker) Prepare(ctx context.Context) error {
	if w == nil || w.source == nil {
		return ErrBNBObservationDisabled
	}
	if ctx == nil {
		return bnbstore.ErrInvalid
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clearGrossProof()
	w.checked.Store(false)
	w.prepared.Store(false)
	snap, err := w.store.Snapshot(ctx)
	if err != nil && !errors.Is(err, bnbstore.ErrUninitialized) {
		return err
	}
	if err == nil {
		if err = w.invalidate(ctx, snap); err != nil {
			return err
		}
	}
	w.prepared.Store(true)
	return nil
}

// Initialize is an explicit trusted startup command, separate from Prepare
// and Step. authorize must check the operator's grant for a first native
// anchor before RPC. It must not just check a caller-supplied HTTP bool or
// height. Existing native obligations and the singleton prohibit rebasing.
func (w *BNBObservationWorker) Initialize(ctx context.Context, authorize func(context.Context) error) error {
	if w == nil || w.source == nil {
		return ErrBNBObservationDisabled
	}
	if ctx == nil || authorize == nil {
		return ErrBNBInitializationDenied
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.prepared.Load() {
		return ErrBNBObservationUnprepared
	}
	if err := authorize(ctx); err != nil {
		return err
	}
	if _, err := w.store.Snapshot(ctx); !errors.Is(err, bnbstore.ErrUninitialized) {
		if err == nil {
			return bnbstore.ErrConflict
		}
		return err
	}
	var virgin bool
	err := w.db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM huetix_m0.bnb_watch)
	   AND NOT EXISTS(SELECT FROM huetix_m0.bnb_observations)
	   AND NOT EXISTS(SELECT FROM huetix_m0.orders WHERE method=$1)`, bnbsource.Method).Scan(&virgin)
	if err != nil {
		return bnbstore.ErrUnavailable
	}
	if !virgin {
		return bnbstore.ErrConflict
	}
	bound, err := w.source.Bound(ctx)
	if err != nil {
		return err
	}
	if !freshBNBHead(bound.Head()) {
		return bnbsource.ErrUnavailable
	}
	return w.store.Initialize(ctx, bound)
}

func freshBNBHead(head bnbsource.Header) bool {
	age := time.Since(time.Unix(int64(head.Timestamp), 0))
	return head.Height > 0 && head.Timestamp > 0 && age >= 0 && age <= time.Minute
}

// Step verifies at most the configured number of consecutive blocks from the
// stored frontier. Reaching the source's freshly pinned, exact boundary is
// required for new issuance; partial progress does not certify. No reset,
// skip, background loop or implicit bootstrap happens here.
func (w *BNBObservationWorker) Step(ctx context.Context) (uint64, error) {
	return w.step(ctx, nil)
}

func (w *BNBObservationWorker) step(ctx context.Context, report *bnbObservationReport) (advanced uint64, resultErr error) {
	report.at(bnbStagePersistence)
	if report != nil {
		defer func() { report.complete(advanced, resultErr) }()
	}
	if w == nil || w.source == nil {
		return 0, ErrBNBObservationDisabled
	}
	if ctx == nil {
		return 0, bnbstore.ErrInvalid
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.prepared.Load() {
		return 0, ErrBNBObservationUnprepared
	}
	snap, err := w.store.Snapshot(ctx)
	if err != nil || len(snap.Watches) == 0 {
		w.clearGrossProof()
		w.checked.Store(false)
		if err == nil {
			report.status(bnbOutcomeBlocked, bnbReasonNoWatches)
		}
		return 0, err
	}
	if snap.Held {
		w.clearGrossProof()
		w.checked.Store(false)
		report.failed(bnbstore.ErrFrontierHeld)
		return 0, errors.Join(bnbstore.ErrFrontierHeld, w.finishPersistedNativeHold(ctx, snap))
	}
	if snap.ProbePending {
		w.clearGrossProof()
		w.checked.Store(false)
		return 0, bnbstore.ErrFrontierProbePending
	}
	if now := time.Now(); now.Before(w.next) {
		return 0, ErrBNBObservationCooling
	} else {
		w.next = now.Add(w.cfg.MinPoll)
		if report != nil {
			report.nextPoll = w.next
		}
	}
	// Opening another probe revokes the prior local witness before any
	// PostgreSQL or network operation. Receipts use the existing durable fence.
	finishRefresh := w.beginGrossRefresh()
	defer finishRefresh()
	var applied uint64
	fail := func(reason error) (uint64, error) {
		report.failed(reason)
		w.clearGrossProof()
		w.checked.Store(false)
		// Bound the DB close independently of a provider timeout. Never
		// reopen issuance from an old PG certificate on transport failure.
		closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		newer, readErr := w.store.Snapshot(closeCtx)
		if readErr == nil {
			snap = newer
		}
		return applied, errors.Join(reason, w.invalidate(closeCtx, snap), readErr)
	}
	// Commit a durable checking ticket BEFORE the remote finalized reads.
	// No SQL lock crosses that network boundary. A different process cannot
	// finish an interrupted probe merely because it sees a newer head.
	// A live source rotation must not cancel COMMIT readback and lose the
	// ticket. A cancelled scan below still closes that exact durable probe.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	arm, closeArm := context.WithTimeout(context.WithoutCancel(ctx), bnbProbeWriteBudget)
	probe, err := w.store.ArmFrontierProbe(arm, snap)
	closeArm()
	if err != nil {
		return fail(err)
	}
	scan, cancel := context.WithTimeout(ctx, w.cfg.Budget)
	defer cancel()
	report.at(bnbStageBoundary)
	source, bound, probeErr := w.chooseBNBSource(scan, snap)
	if w.cfg.Reserve != nil {
		if source == w.cfg.Reserve {
			report.reading(bnbLaneReserve)
		} else if source == w.source {
			report.reading(bnbLanePrimary)
		}
	}
	head := bound.Head()
	if probeErr == nil && freshBNBHead(head) && snap.Anchor.Height == head.Height && snap.Anchor.Hash != head.Hash {
		w.checked.Store(false)
		report.cause(bnbReasonTipMismatch)
		if err := w.finishNativeProbe(ctx, probe, &bound); err != nil {
			return fail(err) // durable checking still fences new settlement
		}
		snap.Held = true
		if err := w.finishPersistedNativeHold(ctx, snap); err != nil {
			return fail(err) // the exact contradictory hash is already sticky
		}
		return 0, bnbstore.ErrConflict
	}
	ordinary := probeErr
	if ordinary == nil {
		switch {
		case !freshBNBHead(head):
			report.cause(bnbReasonStaleHead)
			ordinary = bnbsource.ErrUnavailable
		case head.Height < snap.Anchor.Height:
			report.cause(bnbReasonBehindCursor)
			ordinary = bnbsource.ErrOutsideBoundary
		case head.Height == snap.Anchor.Height && head.Timestamp != snap.BlockTime:
			report.cause(bnbReasonTipMismatch)
			ordinary = bnbsource.ErrEvidence
		}
	}
	if ordinary != nil {
		// Close this classified ticket for old settlement without
		// publishing an accepted head. Even before invalidation, an old
		// readiness row cannot authorize issuance under the new ticket.
		report.failed(ordinary)
		return fail(errors.Join(ordinary, w.finishNativeProbe(ctx, probe, nil)))
	}
	report.observeLag(snap.Anchor.Height, head.Height)
	report.at(bnbStagePersistence)
	if err := w.acceptNativeProbe(ctx, probe, bound); err != nil {
		return fail(err)
	}
	if w.cfg.Reserve != nil {
		w.reserveRoute.accept(bound)
	}
	if snap.Anchor.Height < head.Height {
		w.checked.Store(false)
		if err := w.invalidate(scan, snap); err != nil {
			return fail(err)
		}
	}
	commit := func(block bnbsource.CoveredBlock, speculative bool) error {
		report.at(bnbStagePersistence)
		ok, err := w.store.CommitBlock(scan, snap, block)
		if err != nil {
			return err
		}
		if ok {
			applied++
		}
		generation := snap.Generation
		current, err := w.store.Snapshot(scan)
		if err != nil {
			return err
		}
		snap = current
		// No later read for the original generation survives a scope change.
		if snap.Anchor != block.Header.Anchor() || snap.BlockTime != block.Header.Timestamp ||
			(speculative && snap.Generation != generation) {
			return bnbstore.ErrStale
		}
		report.observeLag(snap.Anchor.Height, head.Height)
		report.at(bnbStageContinuation)
		return nil
	}
	if w.workspacePilots != nil && w.cfg.ParallelCatchup && snap.Anchor.Height < head.Height {
		report.at(bnbStageContinuation)
		limit := min(w.cfg.MaxBlocks, head.Height-snap.Anchor.Height)
		err := source.WalkWorkspace(scan, bound, snap.Anchor, snap.BlockTime, snap.Addresses(), limit, func(block bnbsource.CoveredBlock) (bool, error) {
			if err := commit(block, true); err != nil {
				return false, err
			}
			// Drain the last few admitted reads before the pass expires.
			deadline, timed := scan.Deadline()
			return !timed || time.Until(deadline) >= bnbsource.WorkspaceDrainBudget, nil
		})
		if err != nil {
			return fail(err)
		}
	} else {
		for checked := uint64(0); snap.Anchor.Height < head.Height && checked < w.cfg.MaxBlocks; {
			report.at(bnbStageContinuation)
			var blocks []bnbsource.CoveredBlock
			var readErr error
			width := min(uint64(bnbsource.MaxCoverageWindow), w.cfg.MaxBlocks-checked, head.Height-snap.Anchor.Height)
			if w.cfg.ParallelCatchup && width == bnbsource.MaxCoverageWindow {
				blocks, readErr = source.ReadWindow(scan, bound, snap.Anchor, snap.BlockTime, snap.Addresses(), int(width))
			} else {
				var block bnbsource.CoveredBlock
				block, readErr = source.ReadBlock(scan, bound, snap.Anchor, snap.Addresses())
				if readErr == nil {
					blocks = []bnbsource.CoveredBlock{block}
				}
			}
			for _, block := range blocks {
				if err := commit(block, len(blocks) > 1); err != nil {
					return fail(err)
				}
				checked++
			}
			if readErr != nil {
				if w.cfg.Reserve != nil && source == w.source {
					w.reserveRoute.primaryUnavailable(readErr)
				}
				return fail(readErr)
			}
		}
	}
	if snap.Anchor != head.Anchor() || snap.BlockTime != head.Timestamp {
		if applied > 0 && snap.Anchor.Height < head.Height {
			w.markGrossCatchup(ctx)
		}
		report.partial(snap.Anchor.Height, head.Height)
		return applied, nil // bounded progress; still unavailable to new issuance
	}
	if source != w.source {
		// The cursor was covered, but the pilot's current issuance
		// approval remains scoped to its original configured source.
		report.status(bnbOutcomeTipChecked, "reserve_settlement_only")
		return applied, nil
	}
	report.at(bnbStageProof)
	if !freshBNBHead(head) {
		report.cause(bnbReasonStaleHead)
		return fail(bnbsource.ErrUnavailable)
	}
	if w.workspacePilots != nil {
		if w.certifyWorkspaceWatches(scan, snap, bound, probe) {
			report.status(bnbOutcomeTipChecked, "")
		} else {
			report.status(bnbOutcomeTipChecked, bnbReasonNoEligibleProof)
		}
		w.checked.Store(true)
		return applied, nil
	}
	var pin bnbsource.RecipientEvidence
	if w.grossRecipient != "" {
		// This is an issuance certificate, not a historical payment
		// prerequisite. Cover old obligations even if the current
		// recipient no longer qualifies for new orders.
		pin, err = w.source.CheckGrossDirectRecipient(scan, bound, w.grossRecipient)
		if err != nil || !pin.ValidFor(w.source, w.grossRecipient) {
			if err == nil {
				report.cause(bnbReasonProofNotReady)
			}
			return fail(errors.Join(bnbsource.ErrUnavailable, err))
		}
	}
	report.status(bnbOutcomeTipChecked, "")
	for _, watch := range snap.Watches {
		opted, err := w.currentOptIn(scan, watch.ProjectID, watch.Recipient)
		if err != nil {
			return fail(err)
		}
		if !opted {
			if err = w.readiness.Unavailable(scan, watch.ProjectID, watch.Recipient); err != nil {
				return fail(err)
			}
			report.status(bnbOutcomeTipChecked, bnbReasonNoEligibleProof)
			continue // existing obligations remain watched
		}
		if w.grossRecipient == "" {
			err = w.readiness.Certify(scan, watch.ProjectID, watch.Recipient, bound, probe)
		} else {
			err = w.readiness.CertifyGross(scan, watch.ProjectID, watch.Recipient, bound, probe, w.source, pin)
			if err == nil {
				w.publishGrossProof(bnbLiveGrossProof{key: probe.GrossIssueKey(head, watch.ProjectID, watch.Recipient), evidence: pin})
			}
		}
		if err != nil && !errors.Is(err, orderstore.ErrPaymentNotReady) {
			return fail(err)
		}
		if err != nil {
			report.status(bnbOutcomeTipChecked, bnbReasonProofNotReady)
		}
		// A held watch or one awaiting new-generation coverage cannot
		// certify. Other projects' independent readiness is not inferred
		// from it; Ready/issuer check the actual individual durable proof.
	}
	w.checked.Store(true)
	return applied, nil
}

// One wallet's rejected or unavailable code proof does not revoke other
// wallets' certificates. Each lease binds the same durable scan ticket and
// the exact project/address. Bound concurrent requests to the shared RPC.
func (w *BNBObservationWorker) certifyWorkspaceWatches(ctx context.Context, snap bnbstore.Snapshot, bound bnbsource.Boundary, probe bnbstore.FrontierProbe) bool {
	var wg sync.WaitGroup
	var ready atomic.Bool
	width := min(4, len(snap.Watches))
	for lane := range width {
		wg.Go(func() {
			for i := lane; i < len(snap.Watches) && ctx.Err() == nil; i += width {
				watch := snap.Watches[i]
				p := w.pilotFor(watch.ProjectID)
				if p == nil || p.Recipient != watch.Recipient {
					continue
				}
				enabled, err := bscsettings.BNBEnabled(ctx, w.db, p.Project, p.WorkspaceGeneration, false)
				if err != nil || !enabled {
					continue
				}
				boundCallback, err := w.store.GrossCallbackCompatible(ctx, *p)
				if err != nil || !boundCallback {
					continue
				}
				pin, err := w.source.CheckGrossDirectRecipient(ctx, bound, watch.Recipient)
				if err != nil || w.readiness.CertifyGross(ctx, watch.ProjectID, watch.Recipient, bound, probe, w.source, pin) != nil {
					continue
				}
				w.publishGrossProof(bnbLiveGrossProof{
					key: probe.GrossIssueKey(bound.Head(), watch.ProjectID, watch.Recipient), evidence: pin,
				})
				ready.Store(true)
			}
		})
	}
	wg.Wait()
	return ready.Load()
}

func (w *BNBObservationWorker) invalidate(ctx context.Context, snap bnbstore.Snapshot) error {
	var result error
	for _, watch := range snap.Watches {
		if err := w.readiness.Unavailable(ctx, watch.ProjectID, watch.Recipient); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (w *BNBObservationWorker) currentOptIn(ctx context.Context, project, recipient string) (bool, error) {
	if w.grossPilot != nil {
		if w.grossPilot.Project != project || w.grossPilot.Recipient != recipient {
			return false, nil
		}
		return w.store.GrossCallbackCompatible(ctx, *w.grossPilot)
	}

	var yes bool
	err := w.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.projects p
	 JOIN huetix_m0.bnb_gross_pilot g ON (g.project_id,g.recipient,g.callback_version)=(p.id,p.current_address,p.callback_version)
	 WHERE (p.id,p.current_address,g.callback_profile)=($1,$2,$3))`,
		project, recipient, bnbstore.NativeCallbackProfile).Scan(&yes)
	return yes, err
}

// Ready is an address-scoped read of a fresh certificate, not authorization
// or a substitute for the issuer's transaction locks. It issues no RPC.
func (w *BNBObservationWorker) Ready(ctx context.Context, project, recipient string) (bool, error) {
	if w == nil || w.source == nil || !w.prepared.Load() || !w.checked.Load() || project == "" || recipient == "" {
		return false, nil
	}
	if ctx == nil {
		return false, bnbstore.ErrInvalid
	}
	key, ok := w.grossProofKey(project, recipient)
	if !ok {
		return false, nil
	}
	p := w.pilotFor(project)
	if p == nil {
		return false, nil
	}
	yes, err := w.store.GrossIssuanceReady(ctx, *p, key)
	current, ok := w.grossProofKey(project, recipient)
	return yes && ok && current == key && w.prepared.Load() && w.checked.Load(), err
}
