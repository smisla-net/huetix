package gateway

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

type usdcFinalizedReader interface {
	Finalized(context.Context) (scanner.Header, error)
	Header(context.Context, uint64) (scanner.Header, error)
	Receipt(context.Context, string) (scanner.Receipt, error)
}

func sourceQuantity(n uint64) string { return "0x" + strconv.FormatUint(n, 16) }

// Independently verify an old staged payment after a cold process start or
// when its in-memory verification was evicted. No RPC result is persisted as
// a new payment; Consumer may use the original evidence only at the same DB
// anchor under lock. All methods are pinned to the standalone USDC source.
func validateUSDCPending(ctx context.Context, source usdcFinalizedReader, pending usdcstore.PendingEvidence) error {
	return validateUSDCPendingHistory(ctx, source, pending, nil, 0)
}

func validateUSDCPendingHistory(ctx context.Context, source usdcFinalizedReader, pending usdcstore.PendingEvidence, recovery *scanner.USDCRecovery, maxAge uint64) error {
	if source == nil {
		return scanner.ErrUnavailable
	}
	e, anchor := pending.Event, pending.Anchor
	if e.ChainID != 56 || e.Contract != usdcstore.Contract || len(e.Topics) != 3 || e.Topics[0] != scanner.Transfer ||
		e.BlockHeight == 0 || e.BlockHeight > anchor.Height {
		return scanner.ErrInvalid
	}
	head, err := source.Finalized(ctx) // stock client rechecks BSC chain 56
	if err != nil {
		return err
	}
	if age := time.Since(time.Unix(int64(head.Time), 0)); head.Height < anchor.Height || age > time.Minute || age < -10*time.Second {
		return scanner.ErrUnavailable
	}
	// A staged event outside both source histories is a scoped hold,
	// not a provider failure. Do not rotate away from a qualified B.
	if recovery != nil && e.BlockTime < recovery.HistoryFloor(head.Time) {
		return usdcstore.ErrSettlementUnverified
	}
	if maxAge != 0 && (e.BlockTime == 0 || e.BlockTime > head.Time || head.Time-e.BlockTime > maxAge) {
		return scanner.ErrSourceHistory
	}
	checkpoint, err := source.Header(ctx, anchor.Height)
	if err != nil {
		return err
	}
	if checkpoint != anchor {
		return scanner.ErrAdmissionContradiction
	}
	numbered := checkpoint
	if head.Height != anchor.Height {
		numbered, err = source.Header(ctx, head.Height)
		if err != nil {
			return err
		}
	}
	if numbered != head {
		return scanner.ErrAdmissionContradiction
	}
	h := checkpoint
	if h.Height != e.BlockHeight {
		h, err = source.Header(ctx, e.BlockHeight)
		if err != nil {
			return err
		}
	}
	if h != (scanner.Header{Height: e.BlockHeight, Hash: e.BlockHash, Time: e.BlockTime}) {
		return scanner.ErrAdmissionContradiction
	}
	r, err := scanner.ReadEventReceipt(ctx, source, e)
	if err != nil {
		return err
	}
	block, index := sourceQuantity(e.BlockHeight), sourceQuantity(e.TxIndex)
	if r.Status != "0x1" || !strings.EqualFold(r.Tx, e.TxHash) || !strings.EqualFold(r.BlockHash, e.BlockHash) ||
		r.Number != block || r.TxIndex != index || e.Ordinal >= uint64(len(r.Logs)) || len(r.Logs) > 4096 {
		return scanner.ErrAdmissionContradiction
	}
	var prev uint64
	for i, l := range r.Logs {
		ix, err := strconv.ParseUint(strings.TrimPrefix(l.Index, "0x"), 16, 64)
		if err != nil || l.Index != sourceQuantity(ix) || (i > 0 && (prev == math.MaxUint64 || ix != prev+1)) ||
			l.Removed || !strings.EqualFold(l.Tx, e.TxHash) || !strings.EqualFold(l.BlockHash, e.BlockHash) || l.Number != block || l.TxIndex != index {
			return scanner.ErrInvalid
		}
		prev = ix
	}
	log := r.Logs[e.Ordinal]
	if log.Index != sourceQuantity(e.GlobalIndex) || !strings.EqualFold(log.Address, e.Contract) ||
		!strings.EqualFold(log.Data, e.Data) || !slices.EqualFunc(log.Topics, e.Topics, strings.EqualFold) {
		return scanner.ErrAdmissionContradiction
	}
	return nil
}

// usdcApplyGate keeps the exact durable anchor stable during a cold
// application by this single mounted USDC observer/consumer. The range
// committer takes it before its PG transaction. A cold source probe never
// holds a PG transaction or fence lock. Other rails and warm applies do
// not take it.
type usdcApplyGate chan struct{}

func (g usdcApplyGate) acquire(ctx context.Context) (func(), error) {
	if g == nil {
		return nil, usdcstore.ErrSettlementUnverified
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case g <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-g
			return nil, err
		}
		return func() { <-g }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type usdcPendingAdmission struct {
	ctx     context.Context
	release func()
}

// Warm events get a permit from the actual staging commit without taking
// the gate. Cold/uncovered evidence requires one bounded scope extending
// through Consume so an ordinary watch advance cannot invalidate every
// successful exact proof before it is used. Durable or pending holds still
// take priority; Consumer independently checks its DB scope and local fence.
func (r *usdcRuntime) admitPending(ctx context.Context, key settlement.Key, probes *int) (usdcPendingAdmission, error) {
	var no usdcPendingAdmission
	if r.fence == nil {
		return no, usdcstore.ErrSettlementUnverified
	}
	store := usdcstore.Store{DB: r.db}
	p, err := store.ReadPendingEvidence(ctx, key)
	if err != nil {
		return no, err
	}
	address := p.Event.Recipient
	if r.fence.Blocked(address) {
		return no, usdcstore.ErrSettlementUnverified
	}
	if r.fence.Allowed(key, address, p.Anchor) {
		return usdcPendingAdmission{ctx: ctx, release: func() {}}, nil
	}
	if r.source == nil || r.observation == nil || *probes <= 0 {
		return no, usdcstore.ErrSettlementUnverified
	}
	// The existing batch also limits all work. This tighter bound covers
	// gate wait, refreshed read, at most 1.5s pinned RPC, and Consume.
	endPriority := r.source.USDCFinancialScope()
	cold, stop := context.WithTimeout(ctx, 3*time.Second)
	unlock, err := r.observation.applyGate.acquire(cold)
	if err != nil {
		endPriority()
		stop()
		return no, err
	}
	release := func() {
		unlock()
		stop()
		endPriority()
	}
	// A competing commit may have reached a newer anchor before this
	// slot. Fetch the exact current tuple after acquiring it.
	p, err = store.ReadPendingEvidence(cold, key)
	if err != nil {
		release()
		return no, err
	}
	if p.Event.Recipient != address || r.fence.Blocked(address) {
		release()
		return no, usdcstore.ErrSettlementUnverified
	}
	if !r.fence.Allowed(key, address, p.Anchor) {
		*probes = *probes - 1
		probe, cancel := context.WithTimeout(cold, 1500*time.Millisecond)
		source := r.source
		var generation uint64
		recovery := r.observation.recovery
		if recovery != nil {
			source, generation = recovery.ColdSource()
		}
		if source == nil {
			err = usdcstore.ErrSettlementUnverified
		} else if recovery == nil {
			err = validateUSDCPending(probe, source, p)
		} else {
			err = validateUSDCPendingHistory(probe, source, p, recovery, recovery.ColdHistorySeconds(source))
			if err != nil {
				if probe.Err() == context.DeadlineExceeded && cold.Err() == nil {
					err = scanner.ErrUnavailable
				}
				recovery.RejectCold(generation, err)
			} else if unpin, ok := recovery.TryPinCold(source, generation); !ok {
				err = usdcstore.ErrSettlementUnverified
			} else {
				// Never leave a cold permit reusable after an error,
				// rollback or unknown commit in this generation.
				done := release
				release = func() {
					r.fence.Forget(key)
					unpin()
					done()
				}
			}
		}
		cancel()
		if err != nil {
			release()
			return no, err
		}
		r.fence.AdmitVerified(p)
	}
	return usdcPendingAdmission{ctx: cold, release: release}, nil
}
