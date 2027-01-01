package ethdelegated

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const (
	activeScopeCap         = 32
	discoveryScopesPerPass = 8
)

type DelegatedBlockSource interface {
	Heads(context.Context) (ethsource.Heads, error)
	DiscoverDelegated(context.Context, ethsource.Header, ethsource.Header, int64, []string) (ethnative.DelegatedDiscovery, error)
}

type DiscoveryWorker struct {
	db     *sql.DB
	source DelegatedBlockSource
	store  *PGDiscoveryStore
}

type discoveryScope struct {
	id, project, recipient, code string
	anchor                       ethsource.Header
}

type ScopedDiscoveryProgress struct {
	EnrollmentID, ProjectID, Recipient, PinnedCode string
	Head                                           ethsource.Heads
	End                                            ethsource.Header
}

func NewDiscoveryWorker(db *sql.DB, source DelegatedBlockSource, maxPending int) (*DiscoveryWorker, error) {
	store, e := NewPGDiscoveryStore(db, maxPending)
	if e != nil || source == nil {
		return nil, ethsource.ErrInvalid
	}
	return &DiscoveryWorker{db: db, source: source, store: store}, nil
}

// Step is one bounded discovery pass. Keep polling scopes with unclosed
// existing invoices even when Active (the new-issuance allowlist) is empty.
// Candidate staging is atomic in PostgreSQL, and no receipt or trace is part
// of this pass. A single held/full enrollment does not stop the other scopes.
func (w *DiscoveryWorker) Step(ctx context.Context, active []string) ([]ScopedDiscoveryProgress, error) {
	if len(active) > activeScopeCap {
		return nil, ethsource.ErrInvalid
	}
	allow := map[string]bool{}
	for _, id := range active {
		if !discoveryIdentifier(id) || allow[id] {
			return nil, ethsource.ErrInvalid
		}
		allow[id] = true
	}
	// A typed, explicitly empty PG array distinguishes paused issuance from
	// all scopes, and still selects existing obligations via the second arm.
	ids := pgtype.FlatArray[string](append([]string{}, active...))
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	rows, e := w.db.QueryContext(ctx, `
SELECT e.enrollment_id,e.project_id,e.recipient_hex,e.pinned_code,w.cursor_height,w.cursor_hash,w.cursor_time
 FROM huetix_m0.eth_delegated_watch w JOIN huetix_m0.eth_delegated_enrollment e USING(enrollment_id)
 WHERE NOT w.held AND (w.enrollment_id=ANY($1::text[]) OR EXISTS(
  SELECT 1 FROM huetix_m0.eth_delegated_order d JOIN huetix_m0.orders o USING(trade_id)
  WHERE d.enrollment_id=w.enrollment_id AND o.status IN ('waiting','expired')
   AND extract(epoch FROM o.expires_at)>w.cursor_time))
 ORDER BY w.attempted_at NULLS FIRST,w.enrollment_id LIMIT $2`, ids, discoveryScopesPerPass)
	if e != nil {
		return nil, e
	}
	var scopes []discoveryScope
	for rows.Next() {
		var s discoveryScope
		if e = rows.Scan(&s.id, &s.project, &s.recipient, &s.code, &s.anchor.Height, &s.anchor.Hash, &s.anchor.Time); e != nil {
			rows.Close()
			return nil, e
		}
		scopes = append(scopes, s)
	}
	e = rows.Err()
	rows.Close()
	if e != nil || len(scopes) == 0 {
		return nil, e
	}
	head, e := w.source.Heads(ctx)
	if e != nil {
		return nil, e
	}
	now := time.Now().Unix()
	if !discoveryHeader(head.Finalized) || !discoveryHeader(head.Latest) ||
		head.Latest.Height < head.Finalized.Height || head.Latest.Time < head.Finalized.Time ||
		head.Finalized.Time < now-1800 || head.Latest.Time > now+5 {
		return nil, ethsource.ErrEvidence
	}
	type group struct {
		anchor ethsource.Header
		scopes []discoveryScope
	}
	groups := map[ethsource.Header]int{}
	var ordered []group
	var failures error
	for _, s := range scopes {
		i, has := groups[s.anchor]
		if !has {
			i = len(ordered)
			groups[s.anchor] = i
			ordered = append(ordered, group{anchor: s.anchor})
		}
		ordered[i].scopes = append(ordered[i].scopes, s)
	}
	var out []ScopedDiscoveryProgress
	record := func(s discoveryScope, end ethsource.Header) {
		out = append(out, ScopedDiscoveryProgress{s.id, s.project, s.recipient, s.code, head, end})
	}
	readWindow := func(anchor ethsource.Header, to int64, recipients []string) (ethnative.DelegatedDiscovery, error) {
		r, e := w.source.DiscoverDelegated(ctx, head.Finalized, anchor, to, recipients)
		if e != nil {
			return ethnative.DelegatedDiscovery{}, e
		}
		if r.End.Height != to {
			return ethnative.DelegatedDiscovery{}, ethsource.ErrEvidence
		}
		// Validate the whole cohort first. Partitioning must not hide an
		// inconsistent duplicate or conflicting block identity across addresses.
		if e = validateDiscoveryRange(anchor, head.Finalized, r); e != nil {
			return ethnative.DelegatedDiscovery{}, e
		}
		return r, nil
	}
	for _, g := range ordered {
		scopes := make([]discoveryScope, 0, len(g.scopes))
		for _, s := range g.scopes {
			e := w.touchScope(ctx, s, false)
			if e != nil {
				failures = errors.Join(failures, e)
				continue
			}
			scopes = append(scopes, s)
		}
		if len(scopes) == 0 {
			continue
		}
		g.scopes = scopes
		if g.anchor == head.Finalized {
			for _, s := range g.scopes {
				// Refresh only this exactly numbered, same cursor, held-off scope.
				if e := w.touchScope(ctx, s, true); e != nil {
					failures = errors.Join(failures, e)
					continue
				}
				record(s, s.anchor)
			}
			continue
		}
		if g.anchor.Height >= head.Finalized.Height {
			failures = errors.Join(failures, ethsource.ErrEvidence)
			continue
		}
		seen := map[string]bool{}
		var recipients []string
		for _, s := range g.scopes {
			if !seen[s.recipient] {
				seen[s.recipient] = true
				recipients = append(recipients, s.recipient)
			}
		}
		sort.Strings(recipients)
		to := min(head.Finalized.Height, g.anchor.Height+4)
		observed, e := readWindow(g.anchor, to, recipients)
		if errors.Is(e, ethsource.ErrRangeLimit) && to > g.anchor.Height+1 {
			to = g.anchor.Height + 1
			observed, e = readWindow(g.anchor, to, recipients)
		}
		if e != nil {
			failures = errors.Join(failures, e)
			if errors.Is(e, ethsource.ErrRateLimit) {
				break
			}
			continue
		}
		byRecipient := map[string]ethnative.DelegatedDiscovery{}
		for _, r := range recipients {
			byRecipient[r] = ethnative.DelegatedDiscovery{End: observed.End}
		}
		bad := false
		for _, ev := range observed.Candidates {
			sub, ok := byRecipient[ev.To]
			if !ok {
				bad = true
				break
			}
			sub.Candidates = append(sub.Candidates, ev)
			byRecipient[ev.To] = sub
		}
		for _, ev := range observed.Unsupported {
			sub, ok := byRecipient[ev.To]
			if !ok {
				bad = true
				break
			}
			sub.Unsupported = append(sub.Unsupported, ev)
			byRecipient[ev.To] = sub
		}
		if bad {
			failures = errors.Join(failures, ethsource.ErrEvidence)
			continue
		}
		for _, s := range g.scopes {
			scopeRange := byRecipient[s.recipient]
			cm, e := w.store.CommitRange(ctx, s.id, s.anchor, head.Finalized, scopeRange)
			if errors.Is(e, ErrDiscoveryBacklog) && scopeRange.End.Height > s.anchor.Height+1 {
				// A range larger than the per-scope cap must be split even if
				// there is no previously queued work which could drain it.
				// This is one retry for only the blocked scope.
				small, x := readWindow(s.anchor, s.anchor.Height+1, []string{s.recipient})
				if x == nil {
					scopeRange = small
					cm, e = w.store.CommitRange(ctx, s.id, s.anchor, head.Finalized, small)
				} else {
					e = x
				}
			}
			if e != nil {
				failures = errors.Join(failures, e)
				continue
			}
			if cm.End != scopeRange.End {
				failures = errors.Join(failures, ethsource.ErrEvidence)
				continue
			}
			record(s, cm.End)
		}
	}
	return out, failures
}

// Bound these bookkeeping writes per scope; a contended invoice/watch lock
// cannot take the entire pass budget from other cohorts.
func (w *DiscoveryWorker) touchScope(ctx context.Context, s discoveryScope, checked bool) error {
	ctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	q := `UPDATE huetix_m0.eth_delegated_watch SET attempted_at=clock_timestamp()
 WHERE enrollment_id=$1 AND NOT held AND (cursor_height,cursor_hash,cursor_time)=($2,$3,$4)`
	if checked {
		q = `UPDATE huetix_m0.eth_delegated_watch SET checked_at=clock_timestamp()
 WHERE enrollment_id=$1 AND NOT held AND (cursor_height,cursor_hash,cursor_time)=($2,$3,$4)`
	}
	r, e := w.db.ExecContext(ctx, q, s.id, s.anchor.Height, s.anchor.Hash, s.anchor.Time)
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrDiscoveryStale
	}
	return nil
}
