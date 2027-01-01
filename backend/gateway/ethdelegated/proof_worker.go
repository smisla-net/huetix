// Package ethdelegated contains the background proof stage for EIP-7702
// native receiving. The durable discovery cursor and settlement are separate;
// no network request takes place inside a database transaction.
package ethdelegated

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const proofLease = 45 * time.Second // comfortably longer than the 18s source operation

type Claim struct {
	Tx                   ethnative.Event
	ObservedFinal        ethsource.Header
	PinnedCode           string
	LeaseEpoch, Attempts int64
}

type Outcome string

const (
	Positive     Outcome = "positive"
	Reverted     Outcome = "reverted"
	Outside      Outcome = "outside_profile"
	FeeRecipient Outcome = "fee_recipient"
	Retry        Outcome = "retry"
)

type Completion struct {
	Outcome          Outcome
	Proof            *ethnative.DelegatedNetCredit
	SourceGeneration string
	RetryAt          time.Time
	Category         string
}

type ProofQueue interface {
	// Claim locks and leases only one due delegated proof; the operation must
	// finish before source I/O. Only admitted immutable discovery facts can
	// reach this method.
	Claim(context.Context, time.Duration) (Claim, bool, error)
	// Complete performs the exact lease-epoch CAS and atomic terminal
	// proof/decision write. False means the lease was lost or expired.
	Complete(context.Context, Claim, Completion) (bool, error)
}

type ProofSource interface {
	ProveDelegatedTransfer(context.Context, ethsource.Header, ethnative.Event, string) (*ethnative.DelegatedNetCredit, error)
}

type Worker struct {
	queue      ProofQueue
	source     ProofSource
	generation string
	now        func() time.Time
	mu         sync.Mutex
	pauseUntil time.Time
}

func NewWorker(queue ProofQueue, source ProofSource, generation string) (*Worker, error) {
	if queue == nil || source == nil || len(generation) < 8 || len(generation) > 96 {
		return nil, ethsource.ErrInvalid
	}
	for _, r := range generation {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return nil, ethsource.ErrInvalid
		}
	}
	return &Worker{queue: queue, source: source, generation: generation, now: time.Now}, nil
}

// Step never lets a single ambiguous proof become a credit, and does not
// hold the project's other transfers. Global rate limits pause only this
// delegated source, leaving the plain ETH and ERC-20 scanners independent.
func (w *Worker) Step(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	w.mu.Lock()
	paused := w.now().Before(w.pauseUntil)
	w.mu.Unlock()
	if paused {
		return false, nil
	}
	job, ok, err := w.queue.Claim(ctx, proofLease)
	if err != nil || !ok {
		return false, err
	}
	if job.LeaseEpoch <= 0 || job.Attempts <= 0 || job.Tx.TxHash == "" {
		return false, ethsource.ErrEvidence
	}
	proof, proofErr := w.source.ProveDelegatedTransfer(ctx, job.ObservedFinal, job.Tx, job.PinnedCode)
	if err := ctx.Err(); err != nil {
		// The lease will be eligible again; shutdown must not terminally
		// complete a partially read or cancelled operation.
		return false, err
	}
	decision := Completion{SourceGeneration: w.generation}
	switch {
	case proofErr == nil && proof != nil && exactNet(job.Tx, proof):
		decision.Outcome, decision.Proof = Positive, proof
	case errors.Is(proofErr, ethnative.ErrDelegatedReceiptReverted) && proof == nil:
		decision.Outcome = Reverted
	case errors.Is(proofErr, ethnative.ErrDelegatedFeeRecipient) && proof == nil:
		decision.Outcome = FeeRecipient
	case proofErr == nil && proof == nil:
		decision.Outcome = Outside
	default:
		decision.Outcome = Retry
		decision.Category = "evidence_unavailable"
		delay := time.Duration(1<<min(job.Attempts-1, 8)) * 5 * time.Second
		if errors.Is(proofErr, ethsource.ErrRateLimit) {
			decision.Category = "source_rate_limited"
			delay = max(delay, 15*time.Second, ethnative.RetryAfter(proofErr))
			w.mu.Lock()
			w.pauseUntil = maxTime(w.pauseUntil, w.now().Add(delay))
			w.mu.Unlock()
		}
		decision.RetryAt = w.now().UTC().Add(delay)
	}
	return w.queue.Complete(ctx, job, decision)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func exactNet(tx ethnative.Event, p *ethnative.DelegatedNetCredit) bool {
	parse := func(x string) (*big.Int, bool) {
		if len(x) == 0 || len(x) > 78 {
			return nil, false
		}
		n, ok := new(big.Int).SetString(x, 10)
		return n, ok && n.Sign() >= 0 && n.BitLen() <= 256 && n.String() == x
	}
	pre, a := parse(p.PreWei)
	post, b := parse(p.PostWei)
	want, c := parse(tx.Raw)
	return a && b && c && want.Sign() > 0 && new(big.Int).Sub(post, pre).Cmp(want) == 0 && p.GasUsed >= 21000 && p.GasUsed <= tx.GasLimit
}
