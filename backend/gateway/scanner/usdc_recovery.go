package scanner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// USDCRecovery is an optional drain-only pair. One Step owns one complete
// pinned range; every candidate must first match ALL recoverable checkpoint
// hashes, not just the oldest watch or the issuing project's address.
// Separate Scanner instances keep learned provider limits on their own lane.
type USDCRecovery struct {
	selector         *Failover
	primary, reserve *HTTP
	front, back      Scanner
	mu, coldMu       sync.Mutex
	lastGood         Header
	anchorFloor      uint64
	coldFailure      atomic.Pointer[usdcColdFailure]
}

type usdcColdFailure struct {
	generation uint64
	reason     error
}

func NewUSDCRecovery(primary, reserve *HTTP, primaryAge, reserveAge time.Duration, maxBlocks uint64) (*USDCRecovery, error) {
	if primary == nil || reserve == nil || primary == reserve || primary.endpoint == reserve.endpoint ||
		primaryAge <= 0 || primaryAge%time.Second != 0 || reserveAge <= 0 || reserveAge%time.Second != 0 ||
		maxBlocks == 0 || maxBlocks > 128 {
		return nil, ErrInvalid
	}
	selector, err := NewFailover(primary, reserve)
	if err != nil {
		return nil, err
	}
	return &USDCRecovery{selector: selector, primary: primary, reserve: reserve,
		front: Scanner{TokenScope: USDCOnly, GroupSize: 32, MaxBlocks: maxBlocks, historyMaxAgeSeconds: uint64(primaryAge / time.Second)},
		back:  Scanner{TokenScope: USDCOnly, GroupSize: 32, MaxBlocks: maxBlocks, historyMaxAgeSeconds: uint64(reserveAge / time.Second)}}, nil
}

func (r *USDCRecovery) Status() FailoverStatus { return r.selector.Status() }

// Cold revalidation has its own exact anchor and receipt checks. Never
// use the selection while the lane is unqualified or held. The caller
// must recheck the generation after provider I/O, before issuing a permit.
func (r *USDCRecovery) ColdSource() (*HTTP, uint64) {
	s := r.Status()
	if s.RecoveryState == "ready" && r.coldFailure.Load() == nil {
		switch s.ActiveSource {
		case SourcePrimary:
			return r.primary, s.Generation
		case SourceReserve:
			return r.reserve, s.Generation
		}
	}
	return nil, 0
}

// RejectCold queues evidence from a pinned cold receipt read. The consumer
// owns the apply gate here: it must never wait for a scanner holding mu.
// Only the next observation pass may rotate, and only for this generation.
func (r *USDCRecovery) RejectCold(generation uint64, reason error) {
	r.coldMu.Lock()
	defer r.coldMu.Unlock()
	if generation == 0 || reason == nil || r.Status().Generation != generation {
		return
	}
	if errors.Is(reason, ErrAdmissionContradiction) || errors.Is(reason, ErrWrongChain) {
		reason = ErrSourceHold
	} else if !retryableSource(reason) {
		return
	}
	r.coldFailure.CompareAndSwap(nil, &usdcColdFailure{generation, reason})
}

// TryPinCold is the commit fence, not an advisory status recheck. The
// caller already holds applyGate, so it must never wait behind a scan
// which might need that gate. Lock through Consume (including its PG
// COMMIT) and forget the transient cold permit before releasing. All
// selector mutations are inside Step, and all cold notices take coldMu.
func (r *USDCRecovery) TryPinCold(source *HTTP, generation uint64) (func(), bool) {
	if source == nil || generation == 0 || !r.mu.TryLock() {
		return nil, false
	}
	r.coldMu.Lock()
	unpin := func() {
		r.coldMu.Unlock()
		r.mu.Unlock()
	}
	if active, epoch := r.ColdSource(); active != source || epoch != generation {
		unpin()
		return nil, false
	}
	return unpin, true
}

// Caller holds r.mu. Failover is private to this pair; no pass is pinned.
func (r *USDCRecovery) applyColdFailure() {
	f := r.selector
	f.op.Lock()
	defer f.op.Unlock()
	notice := r.coldFailure.Swap(nil)
	if notice == nil || f.active < 0 || f.Status().Generation != notice.generation {
		return
	}
	if errors.Is(notice.reason, ErrSourceHold) {
		f.stop(notice.reason)
	} else {
		f.cool(f.active, notice.reason)
	}
}

// HistoryFloor is the earliest parent either configured lane could
// cover. This is only a scheduling cutoff. The scanner still checks
// its own lane's exact age from the matching header before getLogs.
func (r *USDCRecovery) HistoryFloor(at uint64) uint64 {
	depth := max(r.front.historyMaxAgeSeconds, r.back.historyMaxAgeSeconds)
	return at - min(at, depth)
}

// ColdHistorySeconds returns the same configured historical depth used
// for logs, including for a previously staged event below the saved head.
func (r *USDCRecovery) ColdHistorySeconds(source *HTTP) uint64 {
	if source == r.primary {
		return r.front.historyMaxAgeSeconds
	}
	if source == r.reserve {
		return r.back.historyMaxAgeSeconds
	}
	return 0
}

func (r *USDCRecovery) Close() { r.reserve.Close() }

// Step has no registration, pricing or issuance path. The production Store
// invokes the existing guarded USDC transaction; no candidate may overwrite
// or quarantine an existing checkpoint on a conflicting response.
func (r *USDCRecovery) Step(ctx context.Context, load func(context.Context, uint64) ([]Cursor, error), selectStore func(context.Context, uint64) (Store, error)) (head Header, advanced bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applyColdFailure()
	// The lower bound on a fresh finalized timestamp lets us leave
	// definitely expired watches untouched even if their old headers
	// no longer exist. Never reintroduce an omitted watch on a clock
	// rollback without a fresh admission (new process / profile).
	pass, err := r.selector.Begin(ctx, func(ctx context.Context) ([]Cursor, error) {
		earliest := time.Now().Add(-time.Minute).Unix()
		if earliest <= 0 {
			return nil, ErrUnavailable
		}
		r.anchorFloor = max(r.anchorFloor, r.HistoryFloor(uint64(earliest)))
		return load(ctx, r.anchorFloor)
	})
	if err != nil {
		return Header{}, false, err
	}
	defer func() {
		// A timed-out provider read is not authority to retry a storage
		// write on another source. In particular, propagate the storage
		// outcome unchanged even if the parent deadline elapsed.
		r.selector.Finish(pass, err)
	}()
	head = pass.Head
	if age := time.Since(time.Unix(int64(head.Time), 0)); age > time.Minute || age < -10*time.Second {
		return head, false, ErrUnavailable
	}
	if head.Height < r.lastGood.Height {
		return head, false, ErrSourceBehind
	}
	if pass.ChangedFinalizedTip || head.Height == r.lastGood.Height && head != r.lastGood {
		if pass.NewAdmission {
			return head, false, ErrAdmissionContradiction
		}
		return head, false, ErrSourceHold
	}
	if pass.NewAdmission {
		h, readErr := pass.Source.Header(ctx, head.Height)
		if readErr != nil {
			return head, false, readErr
		}
		if h != head {
			return head, false, ErrAdmissionContradiction
		}
	}
	// Select the oldest still reachable cohort at this exact finalized
	// time. A shorter lane must fail over, not silently drop its debt.
	store, err := selectStore(ctx, max(r.anchorFloor, r.HistoryFloor(head.Time)))
	if err != nil {
		return head, false, err
	}
	scan := &r.front
	if pass.Lane == SourceReserve {
		scan = &r.back
	}
	scan.Source, scan.Store = confirmedSource{pass.Source, head}, pass.GuardStore(store)
	advanced, err = scan.Step(ctx)
	scan.Source, scan.Store = nil, nil
	if errors.Is(err, ErrAdmissionContradiction) && !pass.NewAdmission {
		return head, false, errors.Join(ErrSourceHold, err)
	}
	if err == nil {
		r.lastGood = head
	}
	return head, advanced, err
}
