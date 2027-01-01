package gateway

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
)

// This volatile view has no writer, no cursor and no reference to settlement.
// Only an exact live hint gets a bounded watch read; no buyer read invokes RPC
// or changes the background schedule or durable state.
type tronPreviewSource interface {
	PreviewMeasured(context.Context, string, string, int64, int64) ([]tron.Event, int, error)
}
type tronPreviewGroup struct{ method, recipient string }
type tronPreviewKey struct {
	group               tronPreviewGroup
	project, trade, raw string
	created, expires    int64
}
type tronPreviewCandidate struct {
	key   tronPreviewKey
	start int64
}
type tronBuyerPreview struct {
	db     *sql.DB
	source tronPreviewSource
	mu     sync.RWMutex
	valid  map[tronPreviewKey]time.Time
	// The single background loop owns last; rotates independently of open tabs.
	last       tronPreviewGroup
	pauseUntil time.Time
}

func (p *tronBuyerPreview) confirmingRead(ctx context.Context, o orderhttp.TRONInvoice, ready func(context.Context, string, string, time.Time) (bool, error)) (matched, verified bool) {
	if p == nil || ready == nil || ctx.Err() != nil ||
		(o.Status != "waiting" && o.Status != "expired") || o.Network != tron.Network ||
		(o.Method != tron.TRX && o.Method != tron.USDT) {
		return false, false
	}
	k := tronPreviewKey{tronPreviewGroup{o.Method, o.RecipientHex}, o.ProjectID, o.TradeID, o.Raw, o.CreatedAt.UnixMilli(), o.ExpiresAt.UnixMilli()}
	p.mu.RLock()
	lease := p.valid[k]
	p.mu.RUnlock()
	if !time.Now().Before(lease) {
		return false, false
	}
	read, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	ok, err := ready(read, o.Method, o.RecipientHex, time.Now())
	if err != nil || !ok || read.Err() != nil {
		return true, false
	}
	// A match existed for this request; a revoked or replaced lease carries
	// only the no-pay advisory, never verified transfer evidence.
	p.mu.RLock()
	defer p.mu.RUnlock()
	return true, p.valid[k] == lease && time.Now().Before(lease) && read.Err() == nil
}

const tronPreviewOrders = `
SELECT o.project_id,o.trade_id,o.method,o.tron_recipient_hex,trunc(o.payable_raw)::text,o.created_at,o.expires_at,o.tron_start_height,
 NOT EXISTS (SELECT 1 FROM huetix_m0.orders x
  WHERE x.tron_typed AND x.method=o.method AND x.tron_recipient_hex=o.tron_recipient_hex
    AND x.payable_raw=o.payable_raw AND x.trade_id<>o.trade_id
    AND x.created_at<o.expires_at AND x.expires_at>o.created_at)
FROM huetix_m0.orders o
WHERE o.tron_typed AND o.status IN ('waiting','expired')
 AND o.created_at<=statement_timestamp() AND o.expires_at>statement_timestamp()-interval '120 seconds'
 AND EXISTS(SELECT 1 FROM huetix_m0.tron_scan_watch w
  WHERE w.method=o.method AND w.recipient_hex=o.tron_recipient_hex
    AND w.frontier_ms>=w.head_ms-60000)
LIMIT 65`

func (p *tronBuyerPreview) candidates(ctx context.Context) ([]tronPreviewCandidate, error) {
	rows, e := p.db.QueryContext(ctx, tronPreviewOrders)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var list []tronPreviewCandidate
	count := 0
	for rows.Next() {
		count++
		if count > 64 {
			return nil, errConfirmationCapacity
		}
		var x tronPreviewCandidate
		var created, expires time.Time
		var unique bool
		k := &x.key
		if e = rows.Scan(&k.project, &k.trade, &k.group.method, &k.group.recipient, &k.raw, &created, &expires, &x.start, &unique); e != nil {
			return nil, e
		}
		if unique {
			k.created = created.UnixMilli()
			k.expires = expires.UnixMilli()
			list = append(list, x)
		}
	}
	return list, rows.Err()
}
func lessTronGroup(a, b tronPreviewGroup) bool {
	return a.method < b.method || a.method == b.method && a.recipient < b.recipient
}
func (p *tronBuyerPreview) step(ctx context.Context) int {
	q, cancel := context.WithTimeout(ctx, time.Second)
	list, e := p.candidates(q)
	cancel()
	if e != nil {
		list = nil
	} // losing the local uniqueness/read signal invalidates the entire view.
	groups := map[tronPreviewGroup][]tronPreviewCandidate{}
	active := map[tronPreviewKey]bool{}
	for _, x := range list {
		g := x.key.group
		groups[g] = append(groups[g], x)
		active[x.key] = true
	}
	p.mu.Lock()
	for k, expires := range p.valid {
		if !active[k] || !time.Now().Before(expires) {
			delete(p.valid, k)
		}
	}
	p.mu.Unlock()
	if len(groups) == 0 || time.Now().Before(p.pauseUntil) {
		return 0
	}
	var gs []tronPreviewGroup
	for g := range groups {
		gs = append(gs, g)
	}
	sort.Slice(gs, func(i, j int) bool { return lessTronGroup(gs[i], gs[j]) })
	i := sort.Search(len(gs), func(i int) bool { return lessTronGroup(p.last, gs[i]) })
	if i == len(gs) {
		i = 0
	}
	g := gs[i]
	p.last = g
	now := time.Now()
	check, cancel := context.WithTimeout(ctx, time.Second)
	ready, err := tronscan.Ready(check, p.db, g.method, g.recipient, now)
	cancel()
	if err != nil || !ready {
		p.mu.Lock()
		for k := range p.valid {
			if k.group == g {
				delete(p.valid, k)
			}
		}
		p.mu.Unlock()
		return 0
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	events, starts, err := p.source.PreviewMeasured(bounded, g.method, g.recipient, now.Add(-120*time.Second).UnixMilli(), now.UnixMilli())
	cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.valid == nil {
		p.valid = map[tronPreviewKey]time.Time{}
	}
	for k := range p.valid {
		if k.group == g {
			delete(p.valid, k)
		}
	}
	if err != nil {
		var provider *tron.HTTPError
		if errors.As(err, &provider) && (provider.Status == 403 || provider.Status == 429) {
			p.valid = nil
			delay := max(5*time.Minute, provider.RetryDelay())
			p.pauseUntil = time.Now().Add(delay)
		}
		return starts
	}
	for _, ev := range events {
		if ev.Network != tron.Network || ev.Method != g.method || ev.To != g.recipient || ev.From == ev.To || ev.AmountRaw == "" ||
			ev.Method == tron.USDT && ev.Kind != "trc20_log" || ev.Method == tron.TRX && (ev.Kind != "native_transfer" || ev.Index != 0) {
			continue
		}
		for _, candidate := range groups[g] {
			k := candidate.key
			if ev.AmountRaw == k.raw && ev.BlockNumber > candidate.start && k.created <= ev.TimeMS && ev.TimeMS < k.expires {
				// Short lease from the START of this snapshot. A stuck provider cannot extend it.
				p.valid[k] = now.Add(18 * time.Second)
			}
		}
	}
	return starts
}

// Charge the actual wire cost on completion. Idle time can carry forward
// at most four spare calls (not unlimited credit after an outage). The
// preview pacer's independent hard ceiling and financial priority still apply.
type tronPreviewSchedule struct{ next time.Time }

func (s *tronPreviewSchedule) after(finished time.Time, starts int) time.Duration {
	const unit = 9 * time.Second
	floor := finished.Add(-4 * unit)
	if s.next.Before(floor) {
		s.next = floor
	}
	s.next = s.next.Add(time.Duration(starts) * unit)
	return max(6*time.Second, s.next.Sub(finished))
}

func (p *tronBuyerPreview) run(ctx context.Context) {
	defer func() { p.mu.Lock(); p.valid = nil; p.mu.Unlock() }()
	var budget tronPreviewSchedule
	for ctx.Err() == nil {
		starts := p.step(ctx)
		timer := time.NewTimer(budget.after(time.Now(), starts))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
