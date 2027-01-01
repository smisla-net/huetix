// Package scanner reads finalized BSC token transfers from one trusted JSON-RPC.
// It neither decides which invoice was paid nor performs financial writes.
package scanner

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const ChainID uint64 = 56
const USDT = "0x55d398326f99059ff775485246999027b3197955"
const Transfer = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

var (
	ErrRange         = errors.New("rpc range or result limit")
	ErrUnavailable   = errors.New("BSC RPC unavailable")
	ErrInvalid       = errors.New("malformed or contradictory BSC response")
	ErrFinality      = errors.New("previously finalized inclusion changed")
	ErrCursor        = errors.New("invalid scanner cursor")
	ErrSourceHistory = fmt.Errorf("%w: saved BSC parent exceeds configured source history age", ErrUnavailable)
)

type Header struct {
	Height, Time uint64
	Hash         string
}
type Cursor struct {
	Recipient string
	Height    uint64
	Hash      string
}
type Event struct {
	ChainID                                      uint64
	TxHash                                       string
	Ordinal                                      uint64 // zero based across ALL receipt logs before any filtering
	Contract                                     string
	Topics                                       []string
	Data, From, Recipient, RawAmount, BlockHash  string
	BlockHeight, BlockTime, TxIndex, GlobalIndex uint64
}

// Store returns the oldest due cohort sharing one last fully scanned height/hash.
// Fresh addresses must be registered with their own finalized cursor BEFORE
// publishing invoice coordinates. Never substitute the head for a stored cursor.
// CommitRange must CAS all supplied cursors, compare replay payload/inclusion,
// write the inbox and advance the exact cohort together in one PG transaction.
// A conflicting finalized replay is an incident, not an update. A commit with
// unknown outcome is recovered by rereading the cursors, never by skipping.
type Store interface {
	Snapshot(context.Context) ([]Cursor, error)
	CommitRange(context.Context, []Cursor, Header, []Event) error
}

type Source interface {
	Finalized(context.Context) (Header, error) // verifies chainId and uses finalized only
	Header(context.Context, uint64) (Header, error)
	Logs(context.Context, uint64, uint64, []string) ([]Log, error)
	Receipt(context.Context, string) (Receipt, error)
}

type Log struct {
	Address   string   `json:"address"`
	Topics    []string `json:"topics"`
	Data      string   `json:"data"`
	Tx        string   `json:"transactionHash"`
	BlockHash string   `json:"blockHash"`
	Number    string   `json:"blockNumber"`
	TxIndex   string   `json:"transactionIndex"`
	Index     string   `json:"logIndex"`
	Removed   bool     `json:"removed"`
}
type Receipt struct {
	Tx        string `json:"transactionHash"`
	BlockHash string `json:"blockHash"`
	Number    string `json:"blockNumber"`
	TxIndex   string `json:"transactionIndex"`
	Status    string `json:"status"`
	Logs      []Log  `json:"logs"`
}
type Scanner struct {
	Source Source
	Store  Store
	// TokenScope defaults to the stock USDT-only lane. Enabling a new token
	// requires both a scoped source and a durable store for that exact lane.
	TokenScope TokenScope
	// Application configured windows, NOT a property of BSC. Step halves on
	// range errors and commits a complete shorter prefix rather than issuing
	// unbounded recursive requests against a stalled provider.
	MaxBlocks                uint64
	GroupSize                int
	learned                  atomic.Uint64 // provider limit learned from successful smaller numeric spans
	historyMaxAgeSeconds     uint64        // zero preserves legacy trusted-source behavior; set only by the stock USDT worker
	usdtRangeGrowth          *bscRangeGrowth
	workspaceUSDCRangeGrowth *bscRangeGrowth
	retryWorkspaceIndex      bool
	indexRetryEnd            uint64
	indexRetryCohort         []Cursor // when end is zero, this cohort refused the deferred width
}

const (
	bscUSDTGrowthMax   = uint64(512)
	bscGrowthInterval  = 30 * time.Second
	bscGrowthSampleAge = 24 * time.Second
	bscGrowthSamples   = 3
)

// Owned by one source lane. The worker serializes Step and its result.
type bscRangeGrowth struct {
	now                 func() time.Time
	lagLimit            uint64
	since, last         time.Time
	clean               uint8
	committed, proposed uint64 // staged until the entire worker pass succeeds
}

func newBSCUSDTRangeGrowth(lagLimit uint64) *bscRangeGrowth {
	return &bscRangeGrowth{now: time.Now, lagLimit: lagLimit}
}

// EnableWorkspaceUSDCRangeGrowth opts a generation's Workspace USDC scanner
// into paced recovery of its configured log width during historical catch-up.
func (s *Scanner) EnableWorkspaceUSDCRangeGrowth() {
	if s.TokenScope == USDCOnly {
		s.workspaceUSDCRangeGrowth = &bscRangeGrowth{now: time.Now, lagLimit: s.MaxBlocks}
	}
}

// FinishWorkspaceUSDCRangeGrowth accepts progress from a completed worker pass
// or resets probe eligibility on a failed or unsettled pass.
func (s *Scanner) FinishWorkspaceUSDCRangeGrowth(accepted bool) {
	s.finishRangeGrowth(s.workspaceUSDCRangeGrowth, accepted)
}

func (g *bscRangeGrowth) reset() {
	g.since, g.last = time.Time{}, time.Time{}
	g.clean, g.committed, g.proposed = 0, 0, 0
}

func (g *bscRangeGrowth) fresh(now time.Time) bool {
	return !g.last.IsZero() && !now.Before(g.last) && now.Sub(g.last) <= bscGrowthSampleAge
}

func (g *bscRangeGrowth) try(previous, limit, lag uint64) uint64 {
	now := g.now()
	if previous == 0 || previous >= limit || lag <= g.lagLimit ||
		g.clean < bscGrowthSamples || !g.fresh(now) || now.Sub(g.since) < bscGrowthInterval {
		return 0
	}
	// Consume the opportunity before making calls. A failed or range-limited
	// probe must earn a new interval; do not retry an expanded window.
	g.reset()
	return min(limit, 2*previous)
}

func (s *Scanner) finishUSDTGrowth(accepted bool) {
	if s != nil {
		s.finishRangeGrowth(s.usdtRangeGrowth, accepted)
	}
}

func (s *Scanner) finishRangeGrowth(g *bscRangeGrowth, accepted bool) {
	if g == nil {
		return
	}
	if !accepted || g.committed == 0 {
		g.reset()
		return
	}
	if g.proposed > 0 {
		s.learned.Store(g.proposed)
	}
	now := g.now()
	if !g.fresh(now) {
		g.since, g.clean = now, 0
	}
	g.last = now
	if g.clean < bscGrowthSamples {
		g.clean++
	}
	g.committed, g.proposed = 0, 0
}

func hexN(s string, n int) bool {
	if len(s) != 2+n*2 || !strings.HasPrefix(s, "0x") {
		return false
	}
	_, err := hex.DecodeString(s[2:])
	return err == nil
}
func quantity(s string) (uint64, error) {
	if len(s) < 3 || len(s) > 18 || s[:2] != "0x" || len(s) > 3 && s[2] == '0' {
		return 0, ErrInvalid
	}
	n, e := strconv.ParseUint(s[2:], 16, 64)
	if e != nil {
		return 0, ErrInvalid
	}
	return n, nil
}
func goodHeader(h Header) bool {
	return h.Height <= math.MaxInt64 && h.Time <= math.MaxInt64 && hexN(h.Hash, 32) && h.Hash == strings.ToLower(h.Hash)
}
func rawAddress(t string) (string, error) {
	if !hexN(t, 32) || t[2:26] != strings.Repeat("0", 24) {
		return "", ErrInvalid
	}
	return "0x" + strings.ToLower(t[26:]), nil
}
func (s *Scanner) Step(ctx context.Context) (ok bool, err error) {
	if s == nil || s.Source == nil || s.Store == nil || s.MaxBlocks == 0 || s.GroupSize <= 0 || s.GroupSize > 256 {
		return false, ErrCursor
	}
	var growth *bscRangeGrowth
	growthLimit := s.MaxBlocks
	switch s.TokenScope {
	case USDTOnly:
		growth = s.usdtRangeGrowth
		growthLimit = min(growthLimit, bscUSDTGrowthMax)
	case USDCOnly:
		growth = s.workspaceUSDCRangeGrowth
	}
	if growth != nil {
		growth.committed, growth.proposed = 0, 0
	}
	trace := catchUpTraceFrom(ctx)
	if trace != nil {
		trace.entry.ScannerEntered = true
		defer func() { trace.entry.LearnedSpan = s.learned.Load() }()
	}
	if err := checkTokenScope(s.TokenScope, s.Source, s.Store); err != nil {
		return false, err
	}
	cs, e := s.Store.Snapshot(ctx)
	if e != nil {
		return false, e
	}
	if s.indexRetryCohort != nil && !slices.Equal(s.indexRetryCohort, cs) {
		s.indexRetryEnd, s.indexRetryCohort = 0, nil
	}
	if len(cs) == 0 {
		return false, nil
	}
	retryingIndex := s.indexRetryEnd != 0
	attemptedTo := cs[0].Height
	if retryingIndex {
		attemptedTo = s.indexRetryEnd
	}
	defer func() {
		if err == nil || !(errors.Is(err, ErrRange) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrUnavailable)) {
			return
		}
		if g, ok := s.Store.(interface {
			Gap(context.Context, []Cursor, uint64, error) error
		}); ok {
			if x := g.Gap(ctx, cs, attemptedTo, err); x != nil {
				err = errors.Join(err, x)
			}
		}
	}()
	head, e := s.Source.Finalized(ctx)
	if e != nil {
		return false, e
	}
	if !goodHeader(head) {
		return false, ErrInvalid
	}
	first := cs[0]
	if !hexN(first.Hash, 32) || first.Hash != strings.ToLower(first.Hash) {
		return false, ErrCursor
	}
	if head.Height < first.Height {
		return false, fmt.Errorf("%w: finalized head behind cursor", ErrUnavailable)
	}
	seen := make(map[string]bool, len(cs))
	as := make([]string, 0, len(cs))
	for _, c := range cs {
		if c.Height != first.Height || c.Hash != first.Hash || !hexN(c.Recipient, 20) || c.Recipient != strings.ToLower(c.Recipient) || seen[c.Recipient] {
			return false, ErrCursor
		}
		seen[c.Recipient] = true
		as = append(as, c.Recipient)
	}
	if head.Height == first.Height {
		if head.Hash != first.Hash {
			return false, s.halt(ctx, cs, head)
		}
		if !retryingIndex {
			return false, nil
		}
	}
	if retryingIndex && head.Height < attemptedTo {
		return false, fmt.Errorf("%w: finalized head behind deferred log range", ErrUnavailable)
	}
	old, e := s.Source.Header(ctx, first.Height)
	if e != nil {
		return false, e
	}
	if !goodHeader(old) || old.Height != first.Height {
		return false, ErrInvalid
	}
	if old.Hash != first.Hash {
		return false, s.halt(ctx, cs, old)
	}
	lag := head.Height - first.Height
	span := min(s.MaxBlocks, lag)
	learned := s.learned.Load()
	if learned > 0 {
		span = min(span, learned)
	}
	var triedLarger uint64
	if growth != nil && !retryingIndex {
		triedLarger = growth.try(learned, min(growthLimit, lag), lag)
		if triedLarger != 0 {
			span = triedLarger
		}
	}
	aligned := false
	if retryingIndex {
		span = s.indexRetryEnd - first.Height
	} else if store, ok := s.Store.(interface {
		nextCursorHeight(context.Context, uint64, uint64) (uint64, error)
	}); ok && s.TokenScope == USDTOnly && span > 1 {
		next, err := store.nextCursorHeight(ctx, first.Height, first.Height+span)
		if err != nil {
			return false, err
		}
		if next > first.Height && next < first.Height+span {
			// Scan only the current cohort. If the numeric end header
			// matches the next cohort's saved hash, Snapshot can combine
			// them on a subsequent pass.
			span, aligned = next-first.Height, true
		}
	}
	// Use the timestamp reported for the parent whose hash matched the
	// durable cursor, relative to the pinned finalized head. The timestamp
	// is trusted provider metadata, not a locally verified header proof.
	// The parent's age is conservative for the next block. Never request
	// logs or receipts outside this explicitly configured source range.
	attemptedTo = first.Height + span
	if s.historyMaxAgeSeconds != 0 {
		if old.Time == 0 || old.Time > head.Time {
			return false, ErrInvalid
		}
		if head.Time-old.Time > s.historyMaxAgeSeconds {
			return false, ErrSourceHistory
		}
	}
	if retryingIndex {
		// Only another exhausted index-behind response renews this hint.
		s.indexRetryEnd, s.indexRetryCohort = 0, nil
	}
	narrowed, splitSeen := false, false
	group := min(len(as), s.GroupSize)
	reuseObservations := s.TokenScope == USDTOnly
	for {
		end := first.Height + span
		attemptedTo = end
		var logs []Log
		var observations []located
		split := false
		for i := 0; i < len(as); i += group {
			hi := min(i+group, len(as))
			part, err := s.logs(ctx, first.Height+1, end, as[i:hi])
			if errors.Is(err, ErrRange) {
				split = true
				break
			}
			if err != nil {
				if s.retryWorkspaceIndex && s.indexRetryCohort == nil && !splitSeen && errors.Is(err, errLogIndexRetriesExhausted) {
					s.indexRetryEnd, s.indexRetryCohort = end, slices.Clone(cs)
				}
				return false, err
			}
			if part == nil {
				return false, ErrInvalid
			}
			allowed := make(map[string]bool, hi-i)
			for _, a := range as[i:hi] {
				allowed[a] = true
			}
			fits := len(part) <= 8192-len(logs)-len(observations)
			for _, l := range part {
				ob, er := observedForScope(l, allowed, first.Height+1, end, s.TokenScope)
				if er != nil {
					return false, er
				}
				// Keep the exact group-scoped observation, not an entry from
				// a response that overflows the combined range cap.
				if reuseObservations && fits {
					observations = append(observations, ob)
				}
			}
			if !fits {
				split = true
				break
			}
			if !reuseObservations {
				logs = append(logs, part...)
			}
		}
		if split {
			if retryingIndex {
				// The deferred range must succeed whole. Let the next pass
				// use ordinary range adaptation, even if this cursor persists.
				s.indexRetryCohort = slices.Clone(cs)
				return false, ErrRange
			}
			splitSeen = true
			if triedLarger != 0 && span > learned {
				// Re-run the complete old-width range, not partial results
				// from the failed probe. Any new limit follows ordinary halving.
				span = learned
				continue
			}
			if span > 1 {
				span = (span + 1) / 2
				if trace != nil {
					trace.entry.RangeHalves++
				}
				narrowed = true
				continue
			}
			if group > 1 {
				group = (group + 1) / 2
				if trace != nil {
					trace.entry.GroupHalves++
				}
				continue
			}
			return false, ErrRange
		}
		fin, e := s.Source.Header(ctx, end)
		if e != nil {
			return false, e
		}
		if !goodHeader(fin) || fin.Height != end {
			return false, ErrInvalid
		}
		if end == head.Height && fin.Hash != head.Hash {
			return false, s.halt(ctx, cs, fin)
		}
		if s.historyMaxAgeSeconds != 0 &&
			(fin.Time < old.Time || fin.Time > head.Time || end == head.Height && fin.Time != head.Time) {
			return false, ErrInvalid
		}
		var events []Event
		if reuseObservations {
			// The groups partition seen. Receipt logs are still parsed and
			// compared independently by verifyObservations.
			events, e = s.verifyObservations(ctx, len(observations), func(i int) (located, error) {
				return observations[i], nil
			}, seen, first.Height+1, end, fin)
		} else {
			events, e = s.verify(ctx, logs, seen, first.Height+1, end, fin)
		}
		if e != nil {
			return false, e
		}
		// A scheduling boundary supplies no provider-wide width sample.
		if narrowed && !aligned {
			s.learned.Store(span)
		}
		var commitBegan time.Time
		if trace != nil {
			commitBegan = time.Now()
		}
		e = s.Store.CommitRange(ctx, cs, fin, events)
		if trace != nil {
			trace.entry.CommitRangeElapsed = time.Since(commitBegan)
			if e == nil {
				trace.entry.CommittedSpan = end - first.Height
			}
		}
		if growth != nil && e == nil && !retryingIndex && !aligned && !splitSeen && lag > growth.lagLimit && learned > 0 {
			switch {
			case triedLarger != 0 && span == triedLarger:
				growth.committed, growth.proposed = span, span
			case triedLarger == 0 && span == learned:
				growth.committed = span
			}
		}
		return e == nil, e
	}
}

type key struct {
	tx string
	ix uint64
}
type located struct {
	event Event
	key   key
}

func observed(l Log, watched map[string]bool, lo, hi uint64) (located, error) {
	return observedForScope(l, watched, lo, hi, USDTOnly)
}
func observedForScope(l Log, watched map[string]bool, lo, hi uint64, scope TokenScope) (located, error) {
	bad := located{}
	token := strings.ToLower(l.Address)
	if l.Removed || !scope.allows(token) || len(l.Topics) != 3 || !strings.EqualFold(l.Topics[0], Transfer) || !hexN(l.Data, 32) || !hexN(l.Tx, 32) || !hexN(l.BlockHash, 32) {
		return bad, ErrInvalid
	}
	from, e := rawAddress(l.Topics[1])
	if e != nil {
		return bad, e
	}
	to, e := rawAddress(l.Topics[2])
	if e != nil || !watched[to] {
		return bad, ErrInvalid
	}
	n, e := quantity(l.Number)
	if e != nil || n < lo || n > hi {
		return bad, ErrInvalid
	}
	ti, e := quantity(l.TxIndex)
	if e != nil || ti > math.MaxInt64 {
		return bad, ErrInvalid
	}
	ix, e := quantity(l.Index)
	if e != nil || ix > math.MaxInt64 {
		return bad, ErrInvalid
	}
	value, _ := new(big.Int).SetString(l.Data[2:], 16)
	tx := strings.ToLower(l.Tx)
	return located{Event{ChainID: ChainID, TxHash: tx, Contract: token, Topics: []string{Transfer, strings.ToLower(l.Topics[1]), strings.ToLower(l.Topics[2])}, Data: strings.ToLower(l.Data), From: from, Recipient: to, RawAmount: value.String(), BlockHash: strings.ToLower(l.BlockHash), BlockHeight: n, TxIndex: ti, GlobalIndex: ix}, key{tx, ix}}, nil
}
func same(a, b Event) bool {
	return a.TxHash == b.TxHash && a.Contract == b.Contract && a.BlockHeight == b.BlockHeight && a.BlockHash == b.BlockHash && a.TxIndex == b.TxIndex && a.GlobalIndex == b.GlobalIndex && a.From == b.From && a.Recipient == b.Recipient && a.Data == b.Data
}
func (s *Scanner) verify(ctx context.Context, logs []Log, watched map[string]bool, lo, hi uint64, last Header) ([]Event, error) {
	return s.verifyObservations(ctx, len(logs), func(i int) (located, error) {
		return observedForScope(logs[i], watched, lo, hi, s.TokenScope)
	}, watched, lo, hi, last)
}

func (s *Scanner) verifyObservations(ctx context.Context, count int, observation func(int) (located, error), watched map[string]bool, lo, hi uint64, last Header) ([]Event, error) {
	wanted := map[key]Event{}
	txs := map[string]Event{}
	for i := 0; i < count; i++ {
		ob, e := observation(i)
		if e != nil {
			return nil, e
		}
		ev := ob.event
		if prev, ok := wanted[ob.key]; ok && !same(prev, ev) {
			return nil, ErrInvalid
		}
		if prev, ok := txs[ev.TxHash]; ok && (prev.BlockHash != ev.BlockHash || prev.BlockHeight != ev.BlockHeight || prev.TxIndex != ev.TxIndex) {
			return nil, ErrInvalid
		}
		wanted[ob.key] = ev
		txs[ev.TxHash] = ev
	}
	headers := map[uint64]Header{hi: last}
	out := make([]Event, 0, len(wanted))
	txSlots := map[[2]uint64]string{}
	globalSlots := map[[2]uint64]string{}
	// Visit candidates in block order so a pruned transaction index costs
	// at most one block lookup per height and only one block stays in memory.
	ordered := make([]string, 0, len(txs))
	for tx := range txs {
		ordered = append(ordered, tx)
	}
	sort.Slice(ordered, func(i, j int) bool {
		return txs[ordered[i]].BlockHeight < txs[ordered[j]].BlockHeight
	})
	var block receiptBlock
	for _, tx := range ordered {
		ex := txs[tx]
		slot := [2]uint64{ex.BlockHeight, ex.TxIndex}
		if prev, ok := txSlots[slot]; ok && prev != tx {
			return nil, ErrInvalid
		}
		txSlots[slot] = tx
		r, e := block.read(ctx, s.Source, ex)
		if e != nil {
			return nil, e
		}
		if !strings.EqualFold(r.Tx, tx) || !strings.EqualFold(r.BlockHash, ex.BlockHash) || r.Status != "0x1" || r.Logs == nil || len(r.Logs) > 4096 {
			return nil, ErrInvalid
		}
		n, e := quantity(r.Number)
		if e != nil || n != ex.BlockHeight {
			return nil, ErrInvalid
		}
		ti, e := quantity(r.TxIndex)
		if e != nil || ti != ex.TxIndex {
			return nil, ErrInvalid
		}
		h, ok := headers[n]
		if !ok {
			h, e = s.Source.Header(ctx, n)
			if e != nil {
				return nil, e
			}
			headers[n] = h
		}
		if !goodHeader(h) || h.Height != n || h.Hash != ex.BlockHash {
			return nil, ErrInvalid
		}
		var prev uint64
		for i, l := range r.Logs {
			ix, er := quantity(l.Index)
			if er != nil || i > 0 && (prev == math.MaxUint64 || ix != prev+1) || l.Removed || !hexN(l.Address, 20) || !strings.EqualFold(l.Tx, tx) || !strings.EqualFold(l.BlockHash, ex.BlockHash) || l.Number != r.Number || l.TxIndex != r.TxIndex {
				return nil, ErrInvalid
			}
			prev = ix
			if !s.TokenScope.allows(strings.ToLower(l.Address)) || len(l.Topics) == 0 || !strings.EqualFold(l.Topics[0], Transfer) {
				continue
			}
			if len(l.Topics) != 3 {
				return nil, ErrInvalid
			}
			to, er := rawAddress(l.Topics[2])
			if er != nil {
				return nil, er
			}
			if !watched[to] {
				continue
			}
			ob, er := observedForScope(l, watched, lo, hi, s.TokenScope)
			if er != nil {
				return nil, er
			}
			ev, ok := wanted[ob.key]
			if !ok || !same(ev, ob.event) {
				return nil, ErrInvalid
			}
			slot := [2]uint64{n, ix}
			if prev, ok := globalSlots[slot]; ok && prev != tx {
				return nil, ErrInvalid
			}
			globalSlots[slot] = tx
			delete(wanted, ob.key)
			ev.Ordinal = uint64(i)
			ev.BlockTime = h.Time
			out = append(out, ev)
		}
	}
	if len(wanted) != 0 {
		return nil, ErrInvalid
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.BlockHeight != b.BlockHeight {
			return a.BlockHeight < b.BlockHeight
		}
		if a.TxIndex != b.TxIndex {
			return a.TxIndex < b.TxIndex
		}
		return a.Ordinal < b.Ordinal
	})
	return out, nil
}

// Halt persists an incident when the provider contradicts a previously
// finalized hash. The original data and cursor are never overwritten.
func (s *Scanner) halt(ctx context.Context, cs []Cursor, h Header) error {
	if p, ok := s.Store.(interface {
		Halt(context.Context, []Cursor, Header) error
	}); ok {
		if err := p.Halt(ctx, cs, h); err != nil {
			return err
		}
	}
	return ErrFinality
}
