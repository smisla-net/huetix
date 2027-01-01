package scanner

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Maximum number of distinct persisted checkpoints with automatic failover.
// Larger or internally inconsistent sets need review, not silent sampling.
const maxFailoverAnchors = 64
const qualificationTimeout = 12 * time.Second

var (
	ErrSourceHold             = errors.New("BSC source qualification requires review")
	ErrSourceBehind           = errors.New("BSC finalized head behind durable checkpoint")
	ErrWrongChain             = errors.New("expected BSC mainnet")
	ErrAdmissionContradiction = errors.New("candidate BSC source contradicted its first scan pass")
)

const (
	SourcePrimary = "primary"
	SourceReserve = "reserve"
)

type FailoverStatus struct {
	ActiveSource, RecoveryState string
	HeldSource                  string
	RetryAt                     time.Time
	Generation                  uint64
}

// PinnedPass belongs to exactly one endpoint. Callers must use this source
// (and the already checked Head) for all logs/headers/receipts of one pass.
// No method on Failover dispatches individual RPC calls or silently swaps
// endpoints. An error ends the pass; only a subsequent Begin may switch.
type PinnedPass struct {
	Source Source
	Head   Header
	Lane   string
	// NewAdmission remains true until this lane completes a clean whole pass.
	// Initial chain and checkpoint probes alone don't establish its trust.
	NewAdmission bool
	// ChangedFinalizedTip is true only for a same-height new hash on the
	// established lane. Check durable recipients at that exact height before
	// the normal oldest-first scan pass (which may select another cohort).
	ChangedFinalizedTip bool
	admissionAnchors    []Cursor
	token               uint64
	index               int
}

// GuardStore allows normal advancement only from a complete initial scan;
// an unestablished source cannot put another lane's funds into incident.
// The ordinary established adapter retains its stock Halt and Gap behavior.
func (p PinnedPass) GuardStore(s Store) Store {
	if !p.NewAdmission || s == nil {
		return s
	}
	return admissionStore{Store: s, anchors: p.admissionAnchors}
}

type admissionStore struct {
	Store
	anchors []Cursor
}

type stockAdmissionStore interface {
	commitAdmissionRange(context.Context, []Cursor, Header, []Event) error
}

func (s admissionStore) SupportsTokenScope(scope TokenScope) bool {
	if stock, ok := s.Store.(TokenScopeStore); ok && stock.SupportsTokenScope(scope) {
		_, canStock := s.Store.(stockAdmissionStore)
		_, canScoped := s.Store.(TokenAdmissionStore)
		return canStock || canScoped
	}
	return false
}

func (s admissionStore) Snapshot(ctx context.Context) ([]Cursor, error) {
	cohort, err := s.Store.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if len(cohort) == 0 {
		if len(s.anchors) != 0 {
			return nil, ErrStale
		}
		return cohort, nil
	}
	// If another DB transaction changed the scan obligation after admission
	// probing, requalify instead of establishing trust from a different set.
	for _, cursor := range cohort {
		known := false
		for _, anchor := range s.anchors {
			if cursor.Height == anchor.Height && cursor.Hash == anchor.Hash {
				known = true
				break
			}
		}
		if !known {
			return nil, ErrStale
		}
	}
	return cohort, nil
}

func (s admissionStore) CommitRange(ctx context.Context, cs []Cursor, h Header, events []Event) error {
	if safe, ok := s.Store.(stockAdmissionStore); ok {
		return safe.commitAdmissionRange(ctx, cs, h, events)
	}
	if safe, ok := s.Store.(TokenAdmissionStore); ok {
		return safe.CommitTokenAdmissionRange(ctx, cs, h, events)
	}
	return ErrCursor
}

// On cold admission do not persist remote-response errors as gaps. The one
// exception is an operator-configured age bound after the candidate matched
// the saved parent: its rejection is a local policy result, not a second
// endpoint manufacturing an incident from its scan payload.
func (s admissionStore) Gap(ctx context.Context, cs []Cursor, to uint64, reason error) error {
	if !errors.Is(reason, ErrSourceHistory) {
		return nil
	}
	if gaps, ok := s.Store.(interface {
		Gap(context.Context, []Cursor, uint64, error) error
	}); ok {
		return gaps.Gap(ctx, cs, to, reason)
	}
	return nil
}
func (s admissionStore) Halt(context.Context, []Cursor, Header) error {
	return ErrAdmissionContradiction
}

type failoverLane struct {
	source   Source
	retryAt  time.Time
	failures uint
	last     Header
	rejected error
}
type Failover struct {
	op                sync.Mutex
	publish           sync.RWMutex
	status            FailoverStatus
	lanes             [2]failoverLane
	active, preferred int
	sequence, lease   uint64
	hold              error
	now               func() time.Time
}

func NewFailover(primary, reserve Source) (*Failover, error) {
	if primary == nil || reserve == nil {
		return nil, ErrInvalid
	}
	return &Failover{
		lanes: [2]failoverLane{{source: primary}, {source: reserve}}, active: -1, now: time.Now,
		status: FailoverStatus{ActiveSource: "none", RecoveryState: "starting"},
	}, nil
}
func laneName(i int) string {
	if i == 0 {
		return SourcePrimary
	}
	if i == 1 {
		return SourceReserve
	}
	return "none"
}
func (f *Failover) Status() FailoverStatus {
	f.publish.RLock()
	defer f.publish.RUnlock()
	return f.status
}
func (f *Failover) report(i int, state string, retryAt time.Time) {
	f.publish.Lock()
	defer f.publish.Unlock()
	lane := laneName(i)
	// A buyer cache pins this generation, not an endpoint name alone.
	if lane != f.status.ActiveSource || state != f.status.RecoveryState {
		f.status.Generation++
	}
	f.status.ActiveSource = lane
	f.status.RecoveryState = state
	f.status.RetryAt = retryAt
	f.status.HeldSource = ""
	for i, v := range f.lanes {
		if v.rejected == nil {
			continue
		}
		if f.status.HeldSource != "" {
			f.status.HeldSource = "both"
			break
		}
		f.status.HeldSource = laneName(i)
	}
}

func holdFailure(err error) bool {
	return errors.Is(err, ErrSourceHold) || errors.Is(err, ErrFinality) || errors.Is(err, ErrCursor)
}
func retryableSource(err error) bool {
	return errors.Is(err, ErrUnavailable) || errors.Is(err, ErrSourceBehind) || errors.Is(err, ErrRange) || errors.Is(err, ErrInvalid)
}
func (f *Failover) stop(err error) error {
	f.hold = fmt.Errorf("%w: %w", ErrSourceHold, err)
	f.active = -1
	f.report(-1, "hold", time.Time{})
	return f.hold
}
func (f *Failover) cool(i int, err error) {
	lane := &f.lanes[i]
	lane.failures++
	pause := min(10*time.Minute, (5*time.Second)<<min(7, lane.failures-1))
	if delay, limited := providerRetryDelay(err, lane.failures); limited {
		pause = delay
	}
	lane.retryAt = f.now().Add(pause)
	if f.active == i {
		f.active = -1
		// A successful metadata read alone doesn't fix a failed scan. Give
		// the other lane first admission even if our polling scheduler pauses
		// long enough for the failed lane's own cooldown to expire.
		f.preferred = 1 - i
	}
	f.report(-1, "switching", time.Time{})
}
func (f *Failover) reject(i int, err error) {
	f.lanes[i].rejected = fmt.Errorf("%w: %s: %w", ErrSourceHold, laneName(i), err)
	if f.active == i {
		f.active = -1
		f.preferred = 1 - i
	}
	f.report(-1, "hold", time.Time{})
}

func (f *Failover) exhausted() error {
	var at time.Time
	var rejected error
	for _, lane := range f.lanes {
		if lane.rejected != nil {
			rejected = errors.Join(rejected, lane.rejected)
			continue
		}
		if !lane.retryAt.IsZero() && (at.IsZero() || lane.retryAt.Before(at)) {
			at = lane.retryAt
		}
	}
	if rejected != nil {
		f.report(-1, "hold", at)
		return rejected
	}
	f.report(-1, "cooldown", at)
	return fmt.Errorf("%w: no qualified BSC endpoint currently available", ErrUnavailable)
}

// Begin qualifies a new candidate against every distinct usable saved
// checkpoint, before returning any permission to operate on the scanner
// store. Read fresh checkpoints only on the first pin / switching provider;
// subsequent passes on the same lane retain stock per-cohort verification.
// Wrong chain or saved hash on a candidate parks that lane for operator
// review; it never prevents a healthy, requalified other lane from resuming.
// A contradiction from an already trusted pass or damaged PG anchor set
// stops all automatic switching. Merely lagged/rate-limited sources can retry.
func (f *Failover) Begin(ctx context.Context, load func(context.Context) ([]Cursor, error)) (PinnedPass, error) {
	if f == nil || load == nil {
		return PinnedPass{}, ErrInvalid
	}
	f.op.Lock()
	defer f.op.Unlock()
	if f.hold != nil {
		return PinnedPass{}, f.hold
	}
	if f.lease != 0 {
		return PinnedPass{}, fmt.Errorf("%w: another source pass is pinned", ErrUnavailable)
	}
	first := f.preferred
	if f.active >= 0 {
		first = f.active
	}
	order := [2]int{first, 1 - first}
	var anchors []Cursor
	loaded := false
	var lastErr error
	for _, i := range order {
		if err := ctx.Err(); err != nil {
			return PinnedPass{}, err
		}
		lane := &f.lanes[i]
		if lane.rejected != nil || f.now().Before(lane.retryAt) {
			continue
		}
		changed := i != f.active
		if changed && !loaded {
			var err error
			anchors, err = load(ctx)
			if err != nil {
				if holdFailure(err) {
					return PinnedPass{}, f.stop(err)
				}
				f.report(-1, "blocked", time.Time{})
				return PinnedPass{}, err
			}
			anchors, err = checkpointSet(anchors)
			if err != nil {
				return PinnedPass{}, f.stop(err)
			}
			loaded = true
		}
		if changed {
			f.report(-1, "switching", time.Time{})
		}
		probe, cancel := context.WithTimeout(ctx, qualificationTimeout)
		head, err := lane.source.Finalized(probe)
		if err == nil {
			switch {
			case !goodHeader(head) || head.Height == 0 || head.Time == 0:
				err = ErrInvalid
			case !freshFinalized(head, f.now()):
				err = fmt.Errorf("%w: stale finalized timestamp", ErrUnavailable)
			case lane.last.Height > head.Height:
				err = ErrSourceBehind
			case changed:
				err = qualifyAnchors(probe, lane.source, head, anchors)
			}
		}
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return PinnedPass{}, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("%w: source qualification timed out", ErrUnavailable)
			}
			if errors.Is(err, ErrWrongChain) || changed && errors.Is(err, ErrFinality) {
				if !changed {
					// An established source changing chain is not transport.
					return PinnedPass{}, f.stop(err)
				}
				f.reject(i, err)
				continue
			}
			if holdFailure(err) {
				return PinnedPass{}, f.stop(err)
			}
			if !retryableSource(err) {
				f.report(-1, "blocked", time.Time{})
				return PinnedPass{}, err
			}
			lastErr = errors.Join(lastErr, err)
			f.cool(i, err)
			continue
		}
		contradictedTip := !changed && lane.last.Height == head.Height && lane.last.Hash != head.Hash
		f.active = i
		// Keep the last completed tip until Finish. If the PG incident write
		// cannot be attempted/confirmed, the next pass will check it again.
		if changed || contradictedTip || f.Status().RecoveryState != "ready" {
			f.report(i, "switching", time.Time{})
		}
		f.sequence++
		f.lease = f.sequence
		return PinnedPass{Source: lane.source, Head: head, Lane: laneName(i), NewAdmission: changed, ChangedFinalizedTip: contradictedTip, admissionAnchors: anchors, token: f.lease, index: i}, nil

	}
	stateErr := f.exhausted()
	if lastErr != nil {
		return PinnedPass{}, errors.Join(lastErr, stateErr)
	}
	return PinnedPass{}, stateErr
}

// Finish records how the single pinned pass ended. Storage failures and a
// stale CAS do not rotate RPC endpoints. If the scanner reported a real
// finalized contradiction, don't mask its already durable incident.
func (f *Failover) Finish(pass PinnedPass, err error) {
	if f == nil {
		return
	}
	f.op.Lock()
	defer f.op.Unlock()
	if pass.token == 0 || pass.token != f.lease || pass.index != f.active {
		return
	}
	f.lease = 0
	if err == nil || errors.Is(err, ErrStale) && !pass.NewAdmission && !pass.ChangedFinalizedTip {
		lane := &f.lanes[pass.index]
		lane.last = pass.Head
		lane.failures = 0
		lane.retryAt = time.Time{}
		f.report(pass.index, "ready", time.Time{})
		return
	}
	if pass.NewAdmission && errors.Is(err, ErrAdmissionContradiction) {
		f.reject(pass.index, err)
		return
	}

	if holdFailure(err) {
		f.stop(err)
		return
	}
	if retryableSource(err) {
		f.cool(pass.index, err)
		return
	}
	if pass.NewAdmission {
		// A failed write or a stale CAS cannot stand in for a completed
		// candidate scan. Retry this lane, but force every anchor check again.
		f.active = -1
		f.preferred = pass.index
		f.report(-1, "blocked", time.Time{})
		return
	}
	f.report(pass.index, "blocked", time.Time{})
}

func freshFinalized(h Header, now time.Time) bool {
	age := now.Sub(time.Unix(int64(h.Time), 0))
	return age <= 2*time.Minute && age >= -30*time.Second
}
func checkpointSet(rows []Cursor) ([]Cursor, error) {
	if len(rows) > maxFailoverAnchors {
		return nil, fmt.Errorf("%w: too many distinct durable anchors", ErrCursor)
	}
	byHeight := map[uint64]string{}
	for _, c := range rows {
		if c.Height == 0 || !goodHeader(Header{Height: c.Height, Hash: c.Hash}) {
			return nil, ErrCursor
		}
		if prev, exists := byHeight[c.Height]; exists && prev != c.Hash {
			return nil, fmt.Errorf("%w: stored checkpoints disagree", ErrCursor)
		}
		byHeight[c.Height] = c.Hash
	}
	out := make([]Cursor, 0, len(byHeight))
	for height, hash := range byHeight {
		out = append(out, Cursor{Height: height, Hash: hash})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Height > out[j].Height })
	return out, nil
}
func qualifyAnchors(ctx context.Context, s Source, head Header, anchors []Cursor) error {
	if len(anchors) > 0 && anchors[0].Height > head.Height {
		return ErrSourceBehind
	}
	for _, anchor := range anchors {
		got := head
		if anchor.Height != head.Height {
			var err error
			got, err = s.Header(ctx, anchor.Height)
			if err != nil {
				return err
			}
		}
		if !goodHeader(got) || got.Height != anchor.Height {
			return ErrInvalid
		}
		if got.Hash != anchor.Hash {
			return fmt.Errorf("%w: saved height %d", ErrFinality, anchor.Height)
		}
	}
	return nil
}

// FailoverAnchors is a read-only DB snapshot of every distinct usable cursor
// across current and retained recipients. An existing incident is never
// repaired, advanced or unquarantined by selecting another endpoint.
func (p PGStore) FailoverAnchors(ctx context.Context) ([]Cursor, error) {
	if p.DB == nil {
		return nil, ErrInvalid
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT DISTINCT height,block_hash FROM huetix_m0.scan_cursors
  WHERE NOT incident ORDER BY height DESC,block_hash LIMIT $1`, maxFailoverAnchors+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Cursor, 0)
	for rows.Next() {
		var c Cursor
		if err = rows.Scan(&c.Height, &c.Hash); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return checkpointSet(out)
}

// HaltContradictedTip is only for a ChangedFinalizedTip on an established
// source. Existence at the exact finalized height is necessary; an earlier
// observed but never durable header is not authority to quarantine funds.
// Existing Halt revalidates the cohort and quarantines relevant pending
// inbox rows atomically with the incident and cursor flag.
func (p PGStore) HaltContradictedTip(ctx context.Context, h Header) (bool, error) {
	if p.DB == nil || !goodHeader(h) || h.Height == 0 {
		return false, ErrInvalid
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT recipient,height,block_hash FROM huetix_m0.scan_cursors
  WHERE height=$1 AND block_hash<>$2 AND NOT incident ORDER BY recipient`, h.Height, h.Hash)
	if err != nil {
		return false, err
	}
	var conflicting []Cursor
	for rows.Next() {
		var c Cursor
		if err = rows.Scan(&c.Recipient, &c.Height, &c.Hash); err != nil {
			rows.Close()
			return false, err
		}
		conflicting = append(conflicting, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(conflicting) == 0 {
		return false, err
	}
	if err = p.Halt(ctx, conflicting, h); err != nil {
		return false, err
	}
	return true, nil
}
