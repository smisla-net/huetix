package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ConfirmationCandidate is an immutable, server-resolved invoice, never data
// supplied by the buyer. Callers supply only open Waiting invoices and exclude
// incompatible overlapping historical windows before publishing candidates.
type ConfirmationCandidate struct {
	TradeID, Recipient, RawAmount string
	StartHeight                   uint64
	CreatedAt, ExpiresAt          time.Time
	LegacyWholeSecond             bool
}

const (
	confirmationInterval      = 8 * time.Second
	confirmationLifetime      = 10 * time.Second
	confirmationCooldown      = 40 * time.Second
	confirmationMaxCandidates = 128
	confirmationGroup         = 32
	confirmationWindow        = uint64(5)
	confirmationCalls         = 8
)

type confirmationCache struct {
	mu                           sync.Mutex
	inFlight                     bool
	generation, sourceGeneration uint64
	next, cooldown, checked      time.Time
	after                        string
	candidates                   map[ConfirmationCandidate]int
	matches                      map[ConfirmationCandidate]provisionalInclusion
}

type provisionalInclusion struct{ height, blockTime uint64 }

// Reconcile before any rate gate: an unexpired cache entry must match one
// current authoritative candidate even when it is not time to call the RPC.
func (c *confirmationCache) reconcile(keys map[ConfirmationCandidate]int) {
	if maps.Equal(c.candidates, keys) {
		return
	}
	c.generation++
	c.candidates = keys
	for previous, inclusion := range c.matches {
		if keys[previous] != 1 {
			delete(c.matches, previous)
			continue
		}
		e := Event{Recipient: previous.Recipient, RawAmount: previous.RawAmount, BlockHeight: inclusion.height, BlockTime: inclusion.blockTime}
		n := 0
		for eligible, copies := range keys {
			if sameInvoiceEvent(eligible, e) {
				n += copies
			}
		}
		if n != 1 {
			delete(c.matches, previous)
		}
	}
}

func keyForConfirmation(c ConfirmationCandidate) (ConfirmationCandidate, bool) {
	if c.TradeID == "" || len(c.TradeID) > 128 || !hexN(c.Recipient, 20) || c.Recipient != strings.ToLower(c.Recipient) || len(c.RawAmount) == 0 || len(c.RawAmount) > 78 || c.RawAmount[0] == '0' ||
		c.StartHeight == 0 || c.StartHeight > math.MaxInt64 || c.CreatedAt.IsZero() || !c.CreatedAt.Before(c.ExpiresAt) ||
		!c.LegacyWholeSecond && (c.CreatedAt.Nanosecond() != 0 || c.ExpiresAt.Nanosecond() != 0) {
		return c, false
	}
	for i := range c.RawAmount {
		if c.RawAmount[i] < '0' || c.RawAmount[i] > '9' {
			return c, false
		}
	}
	raw, ok := new(big.Int).SetString(c.RawAmount, 10)
	if !ok || raw.BitLen() > 256 {
		return c, false
	}
	// time.Time values from the order store and background query can carry
	// different location/monotonic metadata for the very same DB timestamp.
	c.CreatedAt = c.CreatedAt.UTC()
	c.ExpiresAt = c.ExpiresAt.UTC()
	return c, true
}

func confirmationSourceHealthy(st Status, now time.Time) bool {
	age := now.Sub(st.LastCheck)
	return st.Error == "" && st.GapReason == "" && age >= 0 && age <= 6*time.Second && st.Cursor > 0 && st.Cursor == st.Finalized
}

func (w *Worker) confirmationTransport(st Status) *HTTP {
	if !w.sourceChecked(st) {
		return nil
	}
	if w.selector != nil && st.ActiveSource == "reserve" {
		return w.reserve
	}
	return w.source
}

// ClearConfirmations invalidates the in-memory hint even when an earlier pass
// is still in flight. It does not cancel/restart the settlement source or
// bypass either the ordinary poll cadence or an imposed rate-limit cooldown.
func (w *Worker) ClearConfirmations() {
	if w == nil {
		return
	}
	w.confirmations.clear()
}

func (c *confirmationCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.checked = time.Time{}
	c.after = ""
	c.candidates = nil
	c.matches = nil
}

// IsConfirming is a cache-only snapshot, not money state. Expiry and newly
// known finality are checked again at read time; Paid remains a database fact.
func (w *Worker) IsConfirming(candidate ConfirmationCandidate) bool {
	if w == nil {
		return false
	}
	return w.confirmationLane().IsConfirming(candidate)
}

// A lane shares the bounded receipt/header verifier but never its source or
// observations with another token. The address-aware status must describe
// the same qualified finalized source as transport. It is always cache-only.
type ConfirmationLane struct {
	cache     *confirmationCache
	scope     TokenScope
	grace     time.Duration
	status    func([]string) Status
	transport func(Status) *HTTP
}

func (w *Worker) confirmationLane() ConfirmationLane {
	return ConfirmationLane{cache: &w.confirmations, scope: USDTOnly,
		status: func([]string) Status { return w.Status() }, transport: w.confirmationTransport}
}

const USDCPreviewGrace = 30 * time.Second

// EnableUSDCPreviewPriority opts this dedicated client into local advisory
// scheduling. This is not a provider quota or a cross-process reservation.
func (h *HTTP) EnableUSDCPreviewPriority() {
	if h != nil {
		h.usdcPriority.CompareAndSwap(nil, new(atomic.Int32))
	}
}

// USDCFinancialScope marks a whole observation, enrollment anchor or cold
// proof. It never waits for, rejects, or cancels a financial request. Only
// optional calls consult this counter; the OFF path installs no counter.
func (h *HTTP) USDCFinancialScope() func() {
	if a := h.usdcPriority.Load(); a != nil {
		a.Add(1)
		return func() { a.Add(-1) }
	}
	return func() {}
}

var errUSDCPreviewDeferred = errors.New("local USDC financial work has priority")

func NewUSDCConfirmationLane(source *HTTP, status func([]string) Status) *ConfirmationLane {
	if source == nil || status == nil {
		return nil
	}
	return &ConfirmationLane{cache: &confirmationCache{}, scope: USDCOnly, grace: USDCPreviewGrace,
		status: status, transport: func(Status) *HTTP { return source }}
}

func (l ConfirmationLane) Clear() { l.cache.clear() }

func (l ConfirmationLane) IsConfirming(candidate ConfirmationCandidate) bool {
	key, ok := keyForConfirmation(candidate)
	if !ok {
		return false
	}
	now := time.Now()
	if !now.Before(key.ExpiresAt.Add(l.grace)) {
		return false
	}
	cache := l.cache
	cache.mu.Lock()
	inclusion, observed := cache.matches[key]
	checked, sourceGeneration := cache.checked, cache.sourceGeneration
	cache.mu.Unlock()
	st := l.status([]string{key.Recipient})
	source := l.transport(st)
	return observed && !checked.IsZero() && now.Sub(checked) <= confirmationLifetime &&
		sourceGeneration == st.SourceGeneration && source != nil && source.previewCheckedAfterQuota(checked) &&
		confirmationSourceHealthy(st, now) && inclusion.height > st.Finalized
}

// ObserveConfirming is one bounded shared preconfirmation pass. Call it from
// one background loop, never from a buyer request. It doesn't write to PG,
// touch cursor/inbox, or determine Paid. Events not seen in a new snapshot
// disappear, and an unhealthy main scanner or source read fails closed.
func (w *Worker) ObserveConfirming(ctx context.Context, active []ConfirmationCandidate) error {
	if w == nil || w.source == nil {
		return ErrInvalid
	}
	if w.previewWake != nil && len(active) > 0 {
		select {
		case w.previewWake <- struct{}{}:
		default:
		}
	}
	return w.confirmationLane().Observe(ctx, active)
}

func (l ConfirmationLane) Observe(ctx context.Context, active []ConfirmationCandidate) error {
	if len(active) == 0 {
		l.Clear()
		return nil
	}
	if len(active) > confirmationMaxCandidates {
		l.Clear()
		return ErrInvalid
	}
	now := time.Now()
	keys := make(map[ConfirmationCandidate]int, len(active))
	recipients := map[string]bool{}
	var addresses []string
	for _, raw := range active {
		k, ok := keyForConfirmation(raw)
		if !ok || !now.Before(k.ExpiresAt.Add(l.grace)) {
			continue
		}
		keys[k]++
		if !recipients[k.Recipient] {
			recipients[k.Recipient] = true
			addresses = append(addresses, k.Recipient)
		}
	}
	if len(addresses) == 0 {
		l.Clear()
		return nil
	}
	sort.Strings(addresses)
	st := l.status(addresses)
	source := l.transport(st)
	if source == nil || !confirmationSourceHealthy(st, now) {
		l.Clear()
		return nil
	}
	c := l.cache
	c.mu.Lock()
	c.reconcile(keys)
	quotaAtStart := source.previewQuotaUntil.Load()
	if c.inFlight || now.Before(c.next) || now.Before(c.cooldown) ||
		(quotaAtStart != nil && now.Before(*quotaAtStart)) {
		c.mu.Unlock()
		return nil
	}
	c.inFlight = true
	c.next = now.Add(confirmationInterval)
	generation := c.generation
	// Rotate a single bounded OR group across all tracked active recipients.
	if len(addresses) > confirmationGroup {
		start := sort.Search(len(addresses), func(i int) bool { return addresses[i] > c.after })
		if start == len(addresses) {
			start = 0
		}
		end := min(start+confirmationGroup, len(addresses))
		addresses = addresses[start:end]
		c.after = addresses[len(addresses)-1]
	} else {
		c.after = ""
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	probe := &confirmationRPC{h: source, scope: l.scope, budget: confirmationCalls, headers: make(map[uint64]provisionalHeader)}
	matches, err := requireProvisional(ctx, probe, addresses, keys, st.Finalized, now)
	after := l.status(addresses)
	checkTime := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inFlight = false
	if errors.Is(err, errUSDCPreviewDeferred) || errors.Is(err, errPreviewProviderQuotaDeferred) {
		// A local deferral, not another provider rejection. Keep the
		// ordinary advisory cadence; do not layer a source-error cooldown.
		if generation == c.generation {
			c.matches = nil
			c.checked = time.Time{}
		}
		return nil
	}
	if err != nil {
		c.cooldown = checkTime.Add(max(confirmationCooldown, probe.retryAfter))
	}
	if generation != c.generation {
		return err
	}
	// Even a response admitted before a short quota window may finish
	// after it. Never publish a proof spanning a newly observed cooldown.
	if err != nil || quotaAtStart != source.previewQuotaUntil.Load() || !confirmationSourceHealthy(after, checkTime) ||
		after.SourceGeneration != st.SourceGeneration || l.transport(after) != source {
		c.matches = nil
		c.checked = time.Time{}
		return err
	}
	// Retain only checked observations for the selected group. Never let an
	// earlier group's entries survive a new pass without verification.
	c.matches = matches
	c.checked = checkTime
	c.sourceGeneration = after.SourceGeneration
	return nil
}

// confirmationRPC uses exactly one HTTP attempt per method; only the ordinary
// durable worker keeps its existing retry strategy. The common JSON-RPC codec
// and response guards still apply to this read-only view.
type confirmationRPC struct {
	scope      TokenScope
	h          *HTTP
	budget     int
	retryAfter time.Duration
	headers    map[uint64]provisionalHeader
}

type provisionalHeader struct {
	Header
	parentHash string
}

func (p *confirmationRPC) call(ctx context.Context, method string, params []any, out any) error {
	if p.budget == 0 {
		return ErrRange
	}
	p.budget--
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return ErrInvalid
	}
	// The atomic activity read is the admission point, not the wire start.
	// An attempt admitted just before finance arrives may enter transport
	// afterwards; no financial caller waits or cancels it. Recheck each call.
	if p.scope == USDCOnly {
		if a := p.h.usdcPriority.Load(); a != nil && a.Load() > 0 {
			return errUSDCPreviewDeferred
		}
	}
	if err = p.h.onceWithRateNotice(ctx, method, data, out, previewLane, false, func(value string, _ bool) {
		p.retryAfter = retryWait(value, time.Now())
	}); errors.Is(err, errRetry) {
		return ErrUnavailable
	}
	return err
}

// Support both HTTP Retry-After forms without allowing overflow or an
// unreasonably long memory of one failing observation.
func retryWait(value string, now time.Time) time.Duration {
	const maxWait = 24 * time.Hour
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(seconds, uint64(maxWait/time.Second))) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil {
		return min(maxWait, max(0, until.Sub(now)))
	}
	return 0
}

func (p *confirmationRPC) Finalized(context.Context) (Header, error) { return Header{}, ErrInvalid }
func (p *confirmationRPC) Header(ctx context.Context, n uint64) (Header, error) {
	h, err := p.ancestryHeader(ctx, n)
	return h.Header, err
}

func (p *confirmationRPC) ancestryHeader(ctx context.Context, n uint64) (provisionalHeader, error) {
	if h, ok := p.headers[n]; ok {
		return h, nil
	}
	h, err := p.readHeader(ctx, hexQ(n))
	if err != nil {
		return provisionalHeader{}, err
	}
	if h.Height != n {
		return provisionalHeader{}, ErrInvalid
	}
	p.headers[n] = h
	return h, nil
}

func (p *confirmationRPC) readHeader(ctx context.Context, tag string) (provisionalHeader, error) {
	var fields struct {
		rpcHeaderFields
		ParentHash string
	}
	if err := p.call(ctx, "eth_getBlockByNumber", []any{tag, false}, &fields); err != nil {
		return provisionalHeader{}, err
	}
	h, err := fields.header()
	return provisionalHeader{Header: h, parentHash: strings.ToLower(fields.ParentHash)}, err
}

func (p *confirmationRPC) Logs(ctx context.Context, from, to uint64, a []string) ([]Log, error) {
	switch p.scope {
	case USDTOnly:
		return readLogs(ctx, from, to, a, p.h.maxLogs, p.call)
	case USDCOnly:
		return readLogsForContract(ctx, from, to, a, USDC, p.h.maxLogs, p.call)
	default:
		return nil, ErrInvalid
	}
}
func (p *confirmationRPC) Receipt(ctx context.Context, hash string) (Receipt, error) {
	return readReceipt(ctx, hash, p.call)
}

func sameInvoiceEvent(c ConfirmationCandidate, e Event) bool {
	if c.Recipient != e.Recipient || c.RawAmount != e.RawAmount || e.BlockHeight < c.StartHeight || e.BlockTime == 0 {
		return false
	}
	sec := time.Unix(int64(e.BlockTime), 0)
	if sec.Before(c.CreatedAt) || !sec.Before(c.ExpiresAt) {
		return false
	}
	return !c.LegacyWholeSecond || !sec.Add(time.Second).After(c.ExpiresAt)
}

func requireProvisional(ctx context.Context, p *confirmationRPC, addresses []string, keys map[ConfirmationCandidate]int, finalized uint64, now time.Time) (map[ConfirmationCandidate]provisionalInclusion, error) {
	tip, err := p.readHeader(ctx, "latest")
	if err != nil {
		return nil, err
	}
	age := now.Sub(time.Unix(int64(tip.Time), 0))
	if age > 20*time.Second || age < -5*time.Second || tip.Height < finalized {
		return nil, ErrUnavailable
	}
	if tip.Height == finalized {
		return nil, nil
	}
	lo := finalized + 1
	if tip.Height >= confirmationWindow {
		lo = max(lo, tip.Height-confirmationWindow+1)
	}
	logs, err := p.Logs(ctx, lo, tip.Height, addresses)
	if err != nil {
		return nil, err
	}
	watch := map[string]bool{}
	for _, a := range addresses {
		watch[a] = true
	}
	type recipientAmount struct{ recipient, amount string }
	possible := map[recipientAmount][]ConfirmationCandidate{}
	for k := range keys {
		if watch[k.Recipient] {
			idx := recipientAmount{k.Recipient, k.RawAmount}
			possible[idx] = append(possible[idx], k)
		}
	}
	relevant := map[string]bool{}
	oldest := tip.Height
	for _, l := range logs {
		loc, err := observedForScope(l, watch, lo, tip.Height, p.scope)
		if err != nil {
			return nil, err
		}
		ev := loc.event
		for _, k := range possible[recipientAmount{ev.Recipient, ev.RawAmount}] {
			if ev.BlockHeight >= k.StartHeight {
				relevant[ev.TxHash] = true
				oldest = min(oldest, ev.BlockHeight)
				break
			}
		}
		// Leave unusually busy/unverifiable ranges to the normal durable scanner.
		if len(relevant) > 2 {
			return nil, nil
		}
	}
	// Reserve one chain-ID call, one receipt per transaction, every
	// ancestor down to the oldest inclusion, and a final numeric tip read.
	reserveCalls := 2
	if p.scope == USDCOnly {
		reserveCalls++
	} // fresh finalized tag after receipt verification
	if len(relevant) == 0 || reserveCalls+len(relevant)+int(tip.Height-oldest) > p.budget {
		return nil, nil
	}
	// independently confirm BSC before accepting provisional evidence;
	// quiet two-request passes need no extra chain-ID request.
	var chain string
	if err := p.call(ctx, "eth_chainId", []any{}, &chain); err != nil {
		return nil, err
	}
	if id, err := quantity(chain); err != nil || id != ChainID {
		return nil, ErrInvalid
	}
	selected := make([]Log, 0, len(logs))
	for _, l := range logs {
		if relevant[strings.ToLower(l.Tx)] {
			selected = append(selected, l)
		}
	}
	verified, err := (&Scanner{Source: p, TokenScope: p.scope}).verify(ctx, selected, watch, lo, tip.Height, tip.Header)
	if err != nil {
		return nil, err
	}
	// Each receipt header must belong to this tip's ancestry. Reuse the
	// receipt headers already checked by verify when walking the whole path.
	for child := tip; child.Height > oldest; {
		parent, err := p.ancestryHeader(ctx, child.Height-1)
		if err != nil {
			return nil, err
		}
		if parent.Hash != child.parentHash || parent.Time > child.Time {
			return nil, ErrInvalid
		}
		child = parent
	}
	// Re-read the numeric tip after checking the receipts and ancestry.
	sameTip, err := p.readHeader(ctx, hexQ(tip.Height))
	if err != nil {
		return nil, err
	}
	if sameTip != tip {
		return nil, ErrInvalid
	}
	matches := map[ConfirmationCandidate]provisionalInclusion{}
	ambiguous := map[ConfirmationCandidate]bool{}
	for _, v := range verified {
		if v.BlockTime > tip.Time {
			return nil, ErrInvalid
		}
		var hit ConfirmationCandidate
		n := 0
		for _, k := range possible[recipientAmount{v.Recipient, v.RawAmount}] {
			if sameInvoiceEvent(k, v) {
				hit = k
				n += keys[k]
			}
		}
		if n == 1 && !ambiguous[hit] {
			if _, repeat := matches[hit]; repeat {
				delete(matches, hit)
				ambiguous[hit] = true
			} else {
				matches[hit] = provisionalInclusion{height: v.BlockHeight, blockTime: v.BlockTime}
			}
		} else if n > 1 {
			for _, k := range possible[recipientAmount{v.Recipient, v.RawAmount}] {
				if sameInvoiceEvent(k, v) {
					delete(matches, k)
					ambiguous[k] = true
				}
			}
		}
	}
	if p.scope == USDCOnly && len(matches) > 0 {
		// The last durable scanner pass can lag fast BSC finality, even
		// while healthy. A finalized receipt is not waiting for the network.
		current, err := p.readHeader(ctx, "finalized")
		if err != nil {
			return nil, err
		}
		if current.Height < finalized || current.Time > uint64(now.Add(5*time.Second).Unix()) {
			return nil, ErrUnavailable
		}
		for key, seen := range matches {
			if seen.height <= current.Height {
				delete(matches, key)
			}
		}
	}
	return matches, nil
}
