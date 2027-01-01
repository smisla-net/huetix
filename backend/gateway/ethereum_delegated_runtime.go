package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

const (
	delegatedPendingLimit = 128
	delegatedGateTTL      = 2 * time.Minute
	delegatedPilotRoutes  = 8
)

type delegatedRuntime struct {
	blocks         *ethnative.Client
	trace          *ethnative.Client
	discovery      *ethdelegated.DiscoveryWorker
	proofs         *ethdelegated.Worker
	control        *ethnative.DelegatedProofControl
	active         map[string]string // explicit project -> immutable enrollment
	mu             sync.RWMutex
	certifiedUntil time.Time
	fresh          map[string]delegatedReadyRoute
	now            func() time.Time
}

type delegatedReadyRoute struct {
	progress ethdelegated.ScopedDiscoveryProgress
	observed time.Time
}

// configureDelegatedRuntime provisions separate workers. The passed controls,
// proof source and routes come only from protected operator configuration;
// existing obligations can still drain when configured issuance is empty.
func configureDelegatedRuntime(db *sql.DB, blocks, trace *ethnative.Client, control *ethnative.DelegatedProofControl, active map[string]string) (*delegatedRuntime, error) {
	d := &delegatedRuntime{blocks: blocks, trace: trace, now: time.Now, active: map[string]string{}, fresh: map[string]delegatedReadyRoute{}}
	// One pilot cohort fits in a bounded pass; do not over-promise readiness.
	if len(active) > delegatedPilotRoutes || len(active) > 0 && (control == nil || blocks == nil || trace == nil) {
		return nil, errors.New("delegated ETH issuance has no qualified source configuration")
	}
	if control != nil {
		c := *control
		d.control = &c
	}
	seen := map[string]bool{}
	for p, e := range active {
		if p == "" || e == "" || seen[e] {
			return nil, errors.New("invalid delegated ETH enrollment mapping")
		}
		seen[e] = true
		d.active[p] = e
	}
	if blocks != nil {
		w, e := ethdelegated.NewDiscoveryWorker(db, blocks, delegatedPendingLimit)
		if e != nil {
			return nil, e
		}
		d.discovery = w
	}
	if trace != nil {
		w, e := ethdelegated.NewWorker(ethdelegated.PGProofQueue{DB: db}, trace, rand.Text())
		if e != nil {
			return nil, e
		}
		d.proofs = w
	}
	return d, nil
}

// ConfigureEthereumDelegated keeps the proof endpoint separately scoped so
// a trace outage/cooldown cannot consume ordinary Ethereum's endpoint budget.
// Calling this with no active routes still resumes stored delegated work.
func (w *Workers) ConfigureEthereumDelegated(traceFile string, control *ethnative.DelegatedProofControl, active map[string]string) error {
	if w.eth == nil || !w.eth.cfg.Native || !w.eth.cfg.DelegatedSchema {
		return errors.New("delegated Ethereum schema not selected")
	}
	blocks, _ := w.eth.nativeSource.(*ethnative.Client)
	var trace *ethnative.Client
	if traceFile != "" {
		p, e := readRPCConfigFile(traceFile)
		if e != nil {
			return errors.New("delegated Ethereum proof source unavailable")
		}
		if w.eth.cfg.SourceFile != "" {
			ordinary, e := readRPCConfigFile(w.eth.cfg.SourceFile)
			if e != nil || sameConfiguredRPC(ordinary, p) {
				return errors.New("delegated proof source must differ from ordinary Ethereum")
			}
		}
		trace, e = ethnative.New(p)
		if e != nil {
			return errors.New("delegated Ethereum proof source invalid")
		}
	}
	rt, e := configureDelegatedRuntime(w.eth.db, blocks, trace, control, active)
	if e != nil {
		if trace != nil {
			trace.Close()
		}
		return e
	}
	w.eth.delegated = rt
	return nil
}

func (d *delegatedRuntime) anyReady() bool {
	if d == nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	now := d.now()
	if !now.Before(d.certifiedUntil) {
		return false
	}
	for _, r := range d.fresh {
		if now.Sub(r.observed) <= 45*time.Second && now.Unix()-r.progress.Head.Latest.Time <= 60 && r.progress.Head.Latest.Time <= now.Unix()+5 {
			return true
		}
	}
	return false
}

func (d *delegatedRuntime) activeIDs() []string {
	var ids []string
	for _, id := range d.active {
		ids = append(ids, id)
	}
	return ids
}

func (d *delegatedRuntime) sourceGate(now time.Time) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return !d.certifiedUntil.IsZero() && now.Before(d.certifiedUntil)
}

func (d *delegatedRuntime) route(project, receiver string, ordinaryAllowed bool) (orderstore.EthereumNativeRoute, bool) {
	state := d.routeState(project, receiver, ordinaryAllowed)
	return state.route, state.allowed
}

type delegatedRouteState struct {
	route          orderstore.EthereumNativeRoute
	allowed        bool
	observedAt     time.Time
	certifiedUntil time.Time
}

func (s delegatedRouteState) certified() bool {
	return !s.certifiedUntil.IsZero() && s.observedAt.Before(s.certifiedUntil)
}

// Route and proof lease must come from the same locked clock sample.
// In particular, equality at certifiedUntil is not eligible.
func (d *delegatedRuntime) routeState(project, receiver string, ordinaryAllowed bool) delegatedRouteState {
	if d == nil || d.active[project] == "" {
		return delegatedRouteState{allowed: ordinaryAllowed}
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	s := delegatedRouteState{observedAt: d.now(), certifiedUntil: d.certifiedUntil}
	r, ok := d.fresh[project]
	if !ok || !s.certified() || s.observedAt.Sub(r.observed) > 45*time.Second ||
		r.progress.EnrollmentID != d.active[project] || r.progress.Recipient != receiver ||
		s.observedAt.Unix()-r.progress.Head.Latest.Time > 60 || r.progress.Head.Latest.Time > s.observedAt.Unix()+5 {
		// An opted-in project never falls through to an ordinary invoice
		// because its delegated evidence is unavailable.
		return s
	}
	h := r.progress.Head
	s.route = orderstore.EthereumNativeRoute{EnrollmentID: r.progress.EnrollmentID, LatestHeight: h.Latest.Height,
		FinalizedHeight: h.Finalized.Height, LatestTime: h.Latest.Time, FinalizedTime: h.Finalized.Time, PendingLimit: delegatedPendingLimit}
	s.allowed = true
	return s
}

func (d *delegatedRuntime) qualify(ctx context.Context) {
	if d.control == nil || d.blocks == nil || d.trace == nil {
		return
	}
	e := ethnative.QualifyDelegatedSource(ctx, d.blocks, d.trace, *d.control)
	d.mu.Lock()
	defer d.mu.Unlock()
	if e != nil {
		d.certifiedUntil = time.Time{}
		return
	}
	d.certifiedUntil = d.now().Add(delegatedGateTTL)
}

func (d *delegatedRuntime) discover(ctx context.Context) {
	if d.discovery == nil {
		return
	}
	var active []string
	if d.sourceGate(d.now()) {
		active = d.activeIDs()
	}
	progress, e := d.discovery.Step(ctx, active)
	if e != nil && ctx.Err() == nil {
		slog.Warn("delegated Ethereum discovery incomplete", "progressed_scopes", len(progress))
	}
	qualified := map[string]delegatedReadyRoute{}
	for _, p := range progress {
		if d.active[p.ProjectID] != p.EnrollmentID ||
			p.Head.Finalized.Height-p.End.Height > 2 || !d.sourceGate(d.now()) {
			continue
		}
		code, e := d.blocks.CurrentDelegation(ctx, p.Recipient, p.Head.Latest)
		if e != nil || code == "" || code != p.PinnedCode {
			continue
		}
		now := d.now()
		if now.Unix()-p.Head.Latest.Time > 60 {
			continue
		}
		qualified[p.ProjectID] = delegatedReadyRoute{progress: p, observed: now}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fresh = qualified
}

func (d *delegatedRuntime) runDiscovery(ctx context.Context) {
	for ctx.Err() == nil {
		d.discover(ctx)
		if !delegatedWait(ctx, 6*time.Second) {
			return
		}
	}
}
func (d *delegatedRuntime) runSourceGate(ctx context.Context) {
	if len(d.active) == 0 {
		return
	}
	for ctx.Err() == nil {
		d.qualify(ctx)
		if !delegatedWait(ctx, time.Minute) {
			return
		}
	}
}
func (d *delegatedRuntime) runProofs(ctx context.Context) {
	if d.proofs == nil {
		return
	}
	for ctx.Err() == nil {
		bounded, stop := context.WithTimeout(ctx, 35*time.Second)
		worked, e := d.proofs.Step(bounded)
		stop()
		if e != nil && ctx.Err() == nil {
			slog.Warn("delegated Ethereum proof queue unavailable")
		}
		if e == nil && worked {
			continue
		}
		if !delegatedWait(ctx, time.Second) {
			return
		}
	}
}
func runDelegatedSettlement(ctx context.Context, db *sql.DB) {
	for ctx.Err() == nil {
		c, stop := context.WithTimeout(ctx, 5*time.Second)
		worked, e := settlement.SettleEthereumDelegatedNext(c, db)
		stop()
		if e != nil && ctx.Err() == nil {
			slog.Warn("delegated Ethereum settlement unavailable")
		}
		if e == nil && worked {
			continue
		}
		if !delegatedWait(ctx, time.Second) {
			return
		}
	}
}

func delegatedWait(ctx context.Context, p time.Duration) bool {
	t := time.NewTimer(p)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
