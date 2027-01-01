package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Config struct {
	MaxBlocks            uint64
	GroupSize, ResultCap int
	Poll                 time.Duration
	// A method may lag briefly; do not issue on a stalled source.
	ReadyMaxLag uint64
	// Whole seconds; zero leaves the lane under the ordinary trusted-RPC
	// contract. These guard scan coverage, not block finality or ReadyMaxLag.
	PrimaryHistoryMaxAge, ReserveHistoryMaxAge time.Duration
}
type Status struct {
	Finalized, Cursor, Lag                  uint64
	LastCheck                               time.Time
	Error                                   string
	GapRecipient, GapReason                 string
	GapFrom, GapTo                          uint64
	ActiveSource, RecoveryState, HeldSource string
	SourceGeneration, CheckedGeneration     uint64
	RetryAt                                 time.Time
	LastPassOK                              bool
	primaryHTTP429                          bool
}

// PrimaryHTTP429At reports only an active single-source transport refusal.
// The cause is private to the live pass, not a durable gap or a retry policy.
func (s Status) PrimaryHTTP429At(now time.Time) bool {
	return s.primaryHTTP429 && s.ActiveSource == SourcePrimary && s.RecoveryState == "cooldown" &&
		s.HeldSource == "" && s.GapReason == "" && !now.Before(s.LastCheck) && now.Before(s.RetryAt)
}

type Worker struct {
	source          *HTTP
	reserve         *HTTP
	selector        *Failover
	pg              PGStore
	scanner         *Scanner
	reserveScanner  *Scanner
	cfg             Config
	previewWake     chan struct{}
	runMu           sync.Mutex
	mu              sync.RWMutex
	status          Status
	confirmations   confirmationCache
	primaryAttempts uint               // protected by runMu, legacy single lane only
	readyEpoch      uint64             // protected by mu; fences interrupted cursor reads
	gapEpoch        uint64             // protected by mu; fences gap changes during a publication retry
	publication     *cursorPublication // protected by mu

	catchUpArm        sync.Mutex
	catchUpDiagnostic atomic.Pointer[catchUpDiagnostic]
}

func NewWorker(db *sql.DB, endpoint string, cfg Config) (*Worker, error) {
	return NewWorkerWithReserve(db, endpoint, "", cfg)
}

// NewWorkerWithReserve owns one durable scanner loop. Separate core Scanner
// instances keep provider-specific range learning; both share the same store.
func NewWorkerWithReserve(db *sql.DB, endpoint, reserve string, cfg Config) (*Worker, error) {
	return newWorker(db, endpoint, reserve, cfg, NewHTTP)
}

// WorkspaceTokenPoll leaves room for native block reads on the shared RPC.
// This is a scheduling interval only. The issuance freshness limit still
// uses the original Config.Poll.
const WorkspaceTokenPoll = 5 * time.Second

// NewWorkspaceWorker keeps the existing durable USDT scanner and restricts the
// configurable endpoint to public HTTPS.
func NewWorkspaceWorker(db *sql.DB, endpoint string, cfg Config) (*Worker, error) {
	w, err := newWorker(db, endpoint, "", cfg, NewWorkspaceHTTP)
	if err == nil {
		w.previewWake = make(chan struct{}, 1)
		// The Workspace manager creates a new worker on a source generation
		// change. Index retry state belongs only to this installed USDT lane.
		w.scanner.retryWorkspaceIndex = true
	}
	return w, err
}

func newWorker(db *sql.DB, endpoint, reserve string, cfg Config, open func(string, int) (*HTTP, error)) (*Worker, error) {
	if db == nil || reserve != "" && endpoint == reserve ||
		cfg.PrimaryHistoryMaxAge < 0 || cfg.PrimaryHistoryMaxAge%time.Second != 0 ||
		cfg.ReserveHistoryMaxAge < 0 || cfg.ReserveHistoryMaxAge%time.Second != 0 ||
		reserve == "" && cfg.ReserveHistoryMaxAge != 0 {
		return nil, ErrInvalid
	}
	if cfg.MaxBlocks == 0 {
		cfg.MaxBlocks = 512
	}
	if cfg.GroupSize == 0 {
		cfg.GroupSize = 32
	}
	if cfg.ResultCap == 0 {
		cfg.ResultCap = 1000
	}
	if cfg.Poll == 0 {
		cfg.Poll = 2 * time.Second
	}
	if cfg.ReadyMaxLag == 0 {
		cfg.ReadyMaxLag = 64
	}
	if cfg.Poll < 50*time.Millisecond || cfg.Poll > 20*time.Second || cfg.GroupSize < 1 || cfg.GroupSize > 256 || cfg.MaxBlocks > 65536 {
		return nil, ErrInvalid
	}
	rpc, e := open(endpoint, cfg.ResultCap)
	if e != nil {
		return nil, e
	}
	p := PGStore{db}
	w := &Worker{source: rpc, pg: p, cfg: cfg}
	w.scanner = &Scanner{
		Source: rpc, Store: p, MaxBlocks: cfg.MaxBlocks, GroupSize: cfg.GroupSize,
		historyMaxAgeSeconds: uint64(cfg.PrimaryHistoryMaxAge / time.Second),
		usdtRangeGrowth:      newBSCUSDTRangeGrowth(cfg.ReadyMaxLag),
	}
	if reserve != "" {
		backup, err := open(reserve, cfg.ResultCap)
		if err != nil {
			rpc.Close()
			return nil, err
		}
		selector, err := NewFailover(rpc, backup)
		if err != nil {
			rpc.Close()
			backup.Close()
			return nil, err
		}
		w.reserve = backup
		w.reserveScanner = &Scanner{
			Source: backup, Store: p, MaxBlocks: cfg.MaxBlocks, GroupSize: cfg.GroupSize,
			historyMaxAgeSeconds: uint64(cfg.ReserveHistoryMaxAge / time.Second),
			usdtRangeGrowth:      newBSCUSDTRangeGrowth(cfg.ReadyMaxLag),
		}
		w.selector = selector
	}
	return w, nil
}

// confirmedSource reuses the one checked chain/finalized observation per tick.
type confirmedSource struct {
	Source
	head Header
}

func (s confirmedSource) Finalized(context.Context) (Header, error) { return s.head, nil }
func (s confirmedSource) LogsForTokens(ctx context.Context, from, to uint64, addresses []string, scope TokenScope) ([]Log, error) {
	route, ok := s.Source.(TokenLogSource)
	if !ok {
		return nil, ErrCursor
	}
	return route.LogsForTokens(ctx, from, to, addresses, scope)
}

type workerScanStore interface {
	Store
	RegisterNew(context.Context, Header) error
}

func runPinnedRange(ctx context.Context, scan *Scanner, source Source, head Header, store workerScanStore, pass PinnedPass) (bool, error) {
	if err := checkTokenScope(scan.TokenScope, source, store); err != nil {
		return false, err
	}
	scan.Source, scan.Store = confirmedSource{source, head}, store
	if !pass.NewAdmission {
		if err := store.RegisterNew(ctx, head); err != nil {
			return false, err
		}
		return scan.Step(ctx)
	}

	// With no eligible cursors, Step can succeed without asking for any
	// numeric header. A bounded first range can also end below the head.
	// Independently verify the exact head before letting a new source
	// establish recipient coordinates at that height.
	numeric, err := source.Header(ctx, head.Height)
	if err != nil {
		return false, err
	}
	if !goodHeader(numeric) {
		return false, ErrInvalid
	}
	if numeric != head {
		return false, ErrAdmissionContradiction
	}
	scan.Store = pass.GuardStore(store)
	advanced, err := scan.Step(ctx)
	if err != nil {
		return advanced, err
	}
	// On a stale or failed pass do not install any fresh recipient anchor
	// or imply completed qualification. Finish sees the original error.
	return advanced, store.RegisterNew(ctx, head)
}

func (w *Worker) Status() Status {
	return w.ReadinessSnapshot().Status
}

func (w *Worker) ReadinessSnapshot() ReadinessSnapshot {
	w.mu.RLock()
	s, epoch, gapEpoch, publication := w.status, w.readyEpoch, w.gapEpoch, w.publication
	w.mu.RUnlock()
	if w.selector != nil {
		selection := w.selector.Status()
		s.ActiveSource, s.RecoveryState, s.HeldSource = selection.ActiveSource, selection.RecoveryState, selection.HeldSource
		s.SourceGeneration, s.RetryAt = selection.Generation, selection.RetryAt
	} else if w.source != nil {
		s.ActiveSource, s.RecoveryState = "primary", "disabled"
		if time.Now().Before(s.RetryAt) {
			s.RecoveryState = "cooldown"
		}
	}
	return ReadinessSnapshot{Status: s, epoch: epoch, gapEpoch: gapEpoch, publication: publication}
}

func (w *Worker) sourceChecked(st Status) bool {
	return w.selector == nil || st.RecoveryState == "ready" && st.LastPassOK && st.SourceGeneration == st.CheckedGeneration &&
		(st.ActiveSource == "primary" || st.ActiveSource == "reserve")
}

// ErrStale when racing a second worker is a benign readback/retry condition.
func (w *Worker) Step(ctx context.Context) (advanced bool, err error) {
	w.runMu.Lock()
	defer w.runMu.Unlock()
	var passFailure error
	var growthScan *Scanner
	resetGrowth := func() {
		w.scanner.finishUSDTGrowth(false)
		w.reserveScanner.finishUSDTGrowth(false)
	}
	if trace := w.beginCatchUpTrace(); trace != nil {
		ctx = context.WithValue(ctx, catchUpTraceKey{}, trace)
		defer func() {
			outcome := err
			if outcome == nil {
				outcome = passFailure
			}
			if growthScan != nil && trace.entry.ScannerEntered {
				trace.entry.LearnedSpan = growthScan.learned.Load()
			}
			trace.finish(advanced, outcome, time.Now())
		}()
	}
	if w.selector == nil {
		w.mu.RLock()
		retryAt := w.status.RetryAt
		w.mu.RUnlock()
		if time.Now().Before(retryAt) {
			resetGrowth()
			return false, fmt.Errorf("%w: endpoint cooldown", ErrUnavailable)
		}
	}
	var h Header
	var publication *cursorPublication
	var pass PinnedPass
	var pinned bool
	var lastSourceGeneration uint64
	if w.selector != nil {
		lastSourceGeneration = w.selector.Status().Generation
	}
	defer func() {
		var selected FailoverStatus
		if w.selector != nil {
			if pinned {
				result := err
				if result == nil {
					result = passFailure
				}
				w.selector.Finish(pass, result)
			}
			selected = w.selector.Status()
		}
		w.mu.Lock()
		w.status.LastCheck = time.Now().UTC()
		passOK := err == nil && passFailure == nil
		if w.status.LastPassOK != passOK || h.Hash != "" && h.Height < w.status.Finalized {
			// Fence a healthy -> refused -> healthy or lower-tip sequence
			// even if the selector stayed with the same source.
			w.readyEpoch++
		}
		w.status.LastPassOK = passOK
		// Reset on every completed pass. A mixed/combined error is not attribution.
		limit, direct := err.(*rpcCooldownError)
		w.status.primaryHTTP429 = w.selector == nil && direct && limit.http429
		if w.selector == nil {
			if delay, throttled := providerRetryDelay(err, w.primaryAttempts+1); throttled {
				if w.primaryAttempts < 32 {
					w.primaryAttempts++
				}
				w.status.RetryAt = w.status.LastCheck.Add(max(w.cfg.Poll, delay))
			} else if err == nil {
				w.primaryAttempts = 0
				w.status.RetryAt = time.Time{}
			}
		}
		if h.Hash != "" {
			w.status.Finalized = h.Height
		}
		if err != nil {
			switch {
			case errors.Is(err, ErrSourceHold):
				w.status.Error = ErrSourceHold.Error()
			case errors.Is(err, ErrAdmissionContradiction):
				w.status.Error = ErrAdmissionContradiction.Error()
			case errors.Is(err, ErrSourceBehind):
				w.status.Error = ErrSourceBehind.Error()
			case errors.Is(err, ErrInvalid), errors.Is(err, ErrUnavailable), errors.Is(err, ErrRange), errors.Is(err, ErrFinality), errors.Is(err, ErrCursor):
				w.status.Error = err.Error()
			default:
				w.status.Error = "scanner storage or connection unavailable"
			}
		} else {
			w.status.Error = ""
			if pinned && passFailure == nil && selected.RecoveryState == "ready" && selected.ActiveSource == pass.Lane {
				w.status.CheckedGeneration = selected.Generation
			}
		}
		w.mu.Unlock()
		if publication != nil {
			publication.advanced = advanced && passOK
			close(publication.done)
		}
		if w.selector != nil && (lastSourceGeneration != selected.Generation || selected.RecoveryState != "ready") {
			w.ClearConfirmations()
		}
		steady := w.selector == nil || (pinned && !pass.NewAdmission &&
			lastSourceGeneration == selected.Generation && selected.RecoveryState == "ready" && selected.ActiveSource == pass.Lane)
		if steady && advanced && err == nil && passFailure == nil {
			growthScan.finishUSDTGrowth(true)
		} else {
			resetGrowth()
		}
	}()
	source, scan := Source(w.source), w.scanner
	if w.selector == nil {
		h, err = source.Finalized(ctx)
	} else {
		pass, err = w.selector.Begin(ctx, w.pg.FailoverAnchors)
		if err == nil {
			pinned = true
			source, h = pass.Source, pass.Head
			switch pass.Lane {
			case "primary":
				scan = w.scanner
			case "reserve":
				scan = w.reserveScanner
			default:
				return false, ErrInvalid
			}
		}
	}
	if err != nil {
		return false, err
	}
	age := time.Since(time.Unix(int64(h.Time), 0))
	if age > 2*time.Minute || age < -30*time.Second {
		return false, fmt.Errorf("%w: stale finalized timestamp", ErrUnavailable)
	}
	if pinned && pass.ChangedFinalizedTip {
		w.ClearConfirmations()
		// An established lane contradicted its own finalized tip. Sweep
		// only durable cohorts at this exact height, before the ordinary
		// oldest cohort can hide the contradiction. A rejected alternate
		// never receives this authority.
		held, sweepErr := w.pg.HaltContradictedTip(ctx, h)
		if sweepErr != nil {
			return false, sweepErr
		}
		if held {
			return false, ErrFinality
		}
	}
	// The entire range, including verification and the transaction, uses the
	// exact lane/head returned by Begin; there is no mid-range fallback.
	if pass.NewAdmission {
		// Do not use progress from any previous qualification to probe a
		// larger span during a new source admission.
		resetGrowth()
	}
	if !pass.NewAdmission && !pass.ChangedFinalizedTip {
		publication = w.beginCursorPublication(h.Height)
	}
	growthScan = scan
	advanced, err = runPinnedRange(ctx, scan, source, h, w.pg, pass)
	// Preserve and expose the oldest blocked range even across process restart.
	// Known obligations without any durable cursor are a distinct visible gap.
	var recipient, reason string
	var from, to uint64
	gerr := w.pg.DB.QueryRowContext(ctx, `SELECT recipient,why,lo,hi FROM (
 SELECT recipient,COALESCE(last_error,'finalized contradiction') AS why,COALESCE(gap_from,height+1) AS lo,COALESCE(gap_to,height+1) AS hi FROM huetix_m0.scan_cursors WHERE incident OR last_error IS NOT NULL
 UNION ALL SELECT r.address,'issued obligations lack a durable cursor',COALESCE(r.start_height,0),COALESCE(r.start_height,0) FROM huetix_m0.recipients r WHERE NOT EXISTS(SELECT 1 FROM huetix_m0.scan_cursors c WHERE c.recipient=r.address) AND (r.start_height IS NOT NULL OR EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.recipient=r.address))
 ) g ORDER BY lo,recipient LIMIT 1`).Scan(&recipient, &reason, &from, &to)
	if gerr != nil && !errors.Is(gerr, sql.ErrNoRows) && err == nil {
		err = gerr
	}
	w.mu.Lock()
	if recipient != w.status.GapRecipient || reason != w.status.GapReason || from != w.status.GapFrom || to != w.status.GapTo {
		w.gapEpoch++
	}
	w.status.GapRecipient = recipient
	w.status.GapReason = reason
	w.status.GapFrom = from
	w.status.GapTo = to
	w.mu.Unlock()
	if errors.Is(err, ErrStale) {
		// Preserve the provider selector's actual outcome even though the
		// run loop treats a benign cursor CAS race as a retry, not an error.
		passFailure = err
		err = nil
	}
	if err == nil {
		var height sql.NullInt64
		if err = w.pg.DB.QueryRowContext(ctx, "SELECT min(height) FROM huetix_m0.scan_cursors WHERE NOT incident").Scan(&height); err != nil {
			return false, err
		}
		w.mu.Lock()
		if height.Valid {
			w.status.Cursor = uint64(height.Int64)
			if h.Height > w.status.Cursor {
				w.status.Lag = h.Height - w.status.Cursor
			} else {
				w.status.Lag = 0
			}
		}
		w.mu.Unlock()
	}
	return
}

// RecipientReadSourceReady is the source precondition of the per-recipient
// guard. A diagnostic caller brackets its observation with this same check.
func (w *Worker) RecipientReadSourceReady(st Status) bool {
	return w.recipientReadSourceReadyAt(st, time.Now())
}

func (w *Worker) recipientReadSourceReadyAt(st Status, now time.Time) bool {
	age := now.Sub(st.LastCheck)
	return w.sourceChecked(st) && st.Error == "" && !st.LastCheck.IsZero() &&
		age >= 0 && age <= 2*w.cfg.Poll+20*time.Second
}

func (w *Worker) Ready(ctx context.Context, address string) (bool, error) {
	return w.readyWithClock(ctx, address, time.Now)
}

func (w *Worker) readyWithClock(ctx context.Context, address string, now func() time.Time) (bool, error) {
	a := strings.ToLower(address)
	if !hexN(a, 20) {
		return false, nil
	}
	before := w.ReadinessSnapshot()
	if !w.recipientReadSourceReadyAt(before.Status, now()) {
		return false, nil
	}
	read := func() (uint64, error) {
		var height uint64
		err := w.pg.DB.QueryRowContext(ctx, `SELECT c.height FROM huetix_m0.scan_cursors c JOIN huetix_m0.recipients r ON r.address=c.recipient WHERE c.recipient=$1 AND NOT c.incident AND c.checked AND c.last_error IS NULL AND r.start_height IS NOT NULL`, a).Scan(&height)
		return height, err
	}
	height, err := read()
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	original := before
	retried := height > before.Finalized
	if retried {
		var retry bool
		before, retry = w.retryCursorPublication(ctx, original, height, now)
		if !retry {
			return false, ctx.Err()
		}
		height, err = read()
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	// The cursor must be admissible on both bracketing source snapshots.
	if height > before.Finalized || before.Finalized-height > w.cfg.ReadyMaxLag {
		return false, nil
	}
	after := w.ReadinessSnapshot()
	checkedAt := now()
	if retried && !w.CursorPublicationCurrent(original, after, checkedAt) {
		return false, nil
	}
	return w.CursorReadCurrent(before, after, checkedAt) && after.Finalized-height <= w.cfg.ReadyMaxLag, nil
}

func (w *Worker) pollDelay(advanced bool, err error, st Status) time.Duration {
	if err == nil && advanced && st.Lag > 0 {
		return 10 * time.Millisecond
	}
	if w.previewWake != nil && err == nil && st.LastPassOK && st.Lag == 0 && st.Cursor != 0 && st.Cursor == st.Finalized &&
		st.GapReason == "" && st.Error == "" && st.RecoveryState != "cooldown" {
		w.confirmations.mu.Lock()
		idle := !w.confirmations.inFlight && len(w.confirmations.candidates) == 0
		w.confirmations.mu.Unlock()
		if idle {
			return max(w.cfg.Poll, WorkspaceTokenPoll)
		}
	}
	return w.cfg.Poll
}

func (w *Worker) waitForPoll(ctx context.Context, advanced bool, err error, st Status) {
	delay := w.pollDelay(advanced, err, st)
	var extra time.Duration
	if st.RecoveryState == "cooldown" {
		retry := time.Until(st.RetryAt)
		if w.selector != nil {
			// The selector owns both independent cooldowns; an early
			// wake may check local status but never bypasses either.
			retry = min(retry, time.Minute)
		}
		delay = max(delay, retry)
	} else if delay > w.cfg.Poll {
		extra, delay = delay-w.cfg.Poll, w.cfg.Poll
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	// A newly observed Waiting invoice can interrupt only the extra idle
	// time, never the ordinary poll or an endpoint cooldown.
	if extra > 0 {
		timer.Reset(extra)
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-w.previewWake:
		}
	}
}

func (w *Worker) Run(ctx context.Context) {
	defer w.source.Close()
	if w.reserve != nil {
		defer w.reserve.Close()
	}
	for ctx.Err() == nil {
		advanced, e := w.Step(ctx)
		w.waitForPoll(ctx, advanced, e, w.Status())
	}
}
