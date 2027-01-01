package usdcstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

var ErrSettlementUnverified = errors.New("USDC settlement awaits scoped source reconciliation")

// PendingCanonicalConflict means an established comparison proved a
// contradiction, but its native transaction did not yet return known
// success. The observed evidence is private and cannot be synthesized from
// an RPC timeout, cancellation, or unknown COMMIT alone.
type PendingCanonicalConflict struct {
	proof *conflictProof
	cause error
}

func (e *PendingCanonicalConflict) Error() string { return "proved USDC conflict awaits durable hold" }
func (e *PendingCanonicalConflict) Unwrap() error { return e.cause }

type conflictProof struct {
	expected scanner.Cursor
	project  string
	event    scanner.Event
	origin   conflictOrigin
}

type conflictTicket struct {
	candidate string
	key       settlement.Key
}

func (p *conflictProof) ticket() conflictTicket {
	return conflictTicket{p.expected.Recipient, observationKey(p.event)}
}

func observationKey(e scanner.Event) settlement.Key {
	return settlement.Key{ChainID: e.ChainID, TxHash: e.TxHash, Ordinal: e.Ordinal}
}

type verifiedScope struct {
	recipient string
	anchor    scanner.Header
}

const (
	maxPendingConflictProofs = 256
	maxVerifiedSettlements   = 4096
)

// SettlementFence is process-local protection during the gap between
// established evidence and its durable hold. A new instance is closed to
// old pending keys until the mounted pinned source rechecks exact evidence.
// Discarding the fence therefore never opens an unexplained pending key.
type SettlementFence struct {
	mu       sync.RWMutex
	proofs   map[conflictTicket]*conflictProof
	blocked  map[string]int
	verified map[settlement.Key]verifiedScope
}

func NewSettlementFence() *SettlementFence {
	return &SettlementFence{proofs: make(map[conflictTicket]*conflictProof), blocked: make(map[string]int),
		verified: make(map[settlement.Key]verifiedScope)}
}

func (f *SettlementFence) remember(p *conflictProof) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := p.ticket()
	if _, ok := f.proofs[key]; ok {
		return
	}
	f.proofs[key] = p
	f.blocked[p.expected.Recipient]++
	if p.origin.recipient != p.expected.Recipient {
		f.blocked[p.origin.recipient]++
	}
}

func (f *SettlementFence) resolved(p *conflictProof) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := p.ticket()
	if _, ok := f.proofs[key]; !ok {
		return
	}
	delete(f.proofs, key)
	drop := func(addr string) {
		if f.blocked[addr] <= 1 {
			delete(f.blocked, addr)
		} else {
			f.blocked[addr]--
		}
	}
	drop(p.expected.Recipient)
	if p.origin.recipient != p.expected.Recipient {
		drop(p.origin.recipient)
	}
}

// Skip is a pause, never a cursor jump. The single observation loop does
// not admit another affected cohort while its saved positive proof is open.
func (f *SettlementFence) Skip() []string {
	if f == nil {
		return nil
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	a := make([]string, 0, len(f.blocked))
	for recipient := range f.blocked {
		a = append(a, recipient)
	}
	return a
}

func (f *SettlementFence) full() bool {
	if f == nil {
		return false
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.proofs) >= maxPendingConflictProofs
}

func (f *SettlementFence) Blocked(recipient string) bool {
	if f == nil {
		return false
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.blocked[recipient] != 0
}

func (f *SettlementFence) AcquireIssueScope(recipient string) (func(), bool) {
	if f == nil {
		return func() {}, true
	}
	f.mu.RLock()
	if f.blocked[recipient] != 0 {
		f.mu.RUnlock()
		return nil, false
	}
	return f.mu.RUnlock, true
}

func (f *SettlementFence) mark(key settlement.Key, recipient string, anchor scanner.Header) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocked[recipient] != 0 {
		return
	}
	if len(f.verified) >= maxVerifiedSettlements {
		// Capacity affects availability only. Forgotten keys must be
		// verified anew, never implicitly accepted.
		for k := range f.verified {
			delete(f.verified, k)
			break
		}
	}
	f.verified[key] = verifiedScope{recipient, anchor}
}

func (f *SettlementFence) allowLocked(key settlement.Key, recipient string, anchor scanner.Header) bool {
	p, ok := f.verified[key]
	return f.blocked[recipient] == 0 && ok && p.recipient == recipient && p.anchor == anchor
}

func (f *SettlementFence) Allowed(key settlement.Key, recipient string, anchor scanner.Header) bool {
	if f == nil {
		return true // standalone scoped store/consumer fixtures; mounted runtime always supplies a fence
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.allowLocked(key, recipient, anchor)
}

func (f *SettlementFence) acquire(key settlement.Key, recipient string, anchor scanner.Header) (func(), bool) {
	if f == nil {
		return func() {}, true
	}
	f.mu.RLock()
	if !f.allowLocked(key, recipient, anchor) {
		f.mu.RUnlock()
		return nil, false
	}
	return f.mu.RUnlock, true
}

func (f *SettlementFence) Forget(key settlement.Key) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.verified, key)
}

// ReconcileOne retries one known positive proof, independent of the current
// provider. If its exact candidate anchor changed, fail closed rather than
// treating stale CAS as disproof. A successful/acknowledged existing hold
// clears only the memory gate: the native cursor and staged row still hold.
func (s Store) ReconcileOne(ctx context.Context) (bool, error) {
	f := s.Fence
	if f == nil {
		return false, nil
	}
	f.mu.RLock()
	var p *conflictProof
	for _, p = range f.proofs {
		break
	}
	f.mu.RUnlock()
	if p == nil {
		return false, nil
	}
	return true, s.reconcile(ctx, p)
}

func (s Store) reconcile(ctx context.Context, p *conflictProof) error {
	if err := s.persistConflict(ctx, p.expected, p.project, p.event, p.origin); !errors.Is(err, scanner.ErrFinality) {
		return &PendingCanonicalConflict{proof: p, cause: err}
	}
	s.Fence.resolved(p)
	return scanner.ErrFinality
}

// PendingEvidence is the stored immutable body and exact current watch
// anchor. It is not authority until the mounted source verifies both.
type PendingEvidence struct {
	Event  scanner.Event
	Anchor scanner.Header
}

func (s Store) ReadPendingEvidence(ctx context.Context, key settlement.Key) (PendingEvidence, error) {
	if _, err := key.ID(); err != nil {
		return PendingEvidence{}, scanner.ErrInvalid
	}
	var p PendingEvidence
	var topics []byte
	e := &p.Event
	e.ChainID, e.TxHash, e.Ordinal = key.ChainID, key.TxHash, key.Ordinal
	err := s.DB.QueryRowContext(ctx, `SELECT u.contract,u.topics,u.data,u.sender,u.recipient,trunc(u.raw_amount)::text,
	  u.block_hash,u.block_height,u.block_time,u.tx_index,u.global_index,w.height,w.block_hash,w.block_time
	  FROM huetix_m0.usdc_inbox u JOIN huetix_m0.usdc_scan_cursors w USING(project_id,recipient)
	  WHERE (u.chain_id,u.tx_hash,u.ordinal,u.contract)=($1,$2,$3,$4)
	  AND w.checked AND NOT w.incident AND NOT u.incident`, key.ChainID, key.TxHash, key.Ordinal, Contract).Scan(&e.Contract,
		&topics, &e.Data, &e.From, &e.Recipient, &e.RawAmount, &e.BlockHash, &e.BlockHeight, &e.BlockTime, &e.TxIndex, &e.GlobalIndex,
		&p.Anchor.Height, &p.Anchor.Hash, &p.Anchor.Time)
	if errors.Is(err, sql.ErrNoRows) {
		return PendingEvidence{}, ErrSettlementUnverified
	}
	if err != nil {
		return PendingEvidence{}, err
	}
	if !header(p.Anchor) || json.Unmarshal(topics, &e.Topics) != nil || e.BlockHeight == 0 || !nonzero(e.Recipient, 20) {
		return PendingEvidence{}, scanner.ErrInvalid
	}
	_, err = eventKey(*e, scanner.Cursor{Recipient: e.Recipient, Height: e.BlockHeight - 1}, p.Anchor)
	return p, err
}

// AdmitVerified is called only after the trusted, pinned startup source has
// independently checked the stored header, exact receipt ordinal and current
// finalized boundary. Consumer compares the anchor again in its transaction.
func (f *SettlementFence) AdmitVerified(p PendingEvidence) {
	f.mark(observationKey(p.Event), p.Event.Recipient, p.Anchor)
}
