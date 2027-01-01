package gateway

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// One live generation for all three methods. A replacement never changes
// the URL under an in-flight scan. Stop and join the previous workers first.
// Owner sessions, other networks, SQL history and outbox delivery stay up.
type workspaceBSC struct {
	db       *sql.DB
	settings *bscsettings.Store
	active   atomic.Pointer[bscGeneration]
	pauses   chan bscPause
}
type bscGeneration struct {
	workers    *Workers
	bnbs       []bnbstore.GrossPilot
	generation int64
	paused     atomic.Bool
}

func (w *Workers) ConfigureWorkspaceBSC(ctx context.Context, seed RPCConfig, key []byte) error {
	if w == nil || w.scanner != nil || w.usdc != nil || w.bnb != nil || w.workspace != nil {
		return bscsettings.ErrInvalid
	}
	settings, err := bscsettings.New(w.db, key)
	if err != nil || bscsettings.Verify(ctx, w.db) != nil || settings.Seed(ctx, seed.primary) != nil {
		return bscsettings.ErrUnavailable
	}
	live := &workspaceBSC{db: w.db, settings: settings, pauses: make(chan bscPause)}
	gen, err := live.load(ctx)
	if err != nil {
		return err
	}
	live.active.Store(gen)
	w.workspace = live
	return nil
}

// Keep both token scans within common public RPC log limits. Some providers
// report excessive ranges as quota errors, which must still enter cooldown.
const workspaceBSCLogBlocks = 64

// Amortize the three checks of each finalized boundary over a sliding
// window. The RPC pace, window width and 15-second scan budget stay fixed.
const workspaceBNBPassBlocks = bnbsource.MaxWorkspacePass

func newWorkspaceBNBObserver(db *sql.DB, client *bnbsource.Client) (*BNBObservationWorker, error) {
	// Fetch at most four paced blocks concurrently. Only their contiguous
	// verified prefix can be committed, one block at a time.
	cfg := BNBObservationConfig{Enabled: true, MaxBlocks: workspaceBNBPassBlocks, Budget: bnbsource.WorkspaceScanBudget, ParallelCatchup: true}
	w, err := newBNBObservationWorker(db, client, cfg, workspaceBNBPassBlocks)
	if err != nil {
		return nil, err
	}
	w.workspacePilots = make(map[string]bnbstore.GrossPilot)
	w.workspaceProofs = make(map[string]bnbLiveGrossProof)
	return w, nil
}

func (m *workspaceBSC) load(ctx context.Context) (*bscGeneration, error) {
	x, err := m.settings.Load(ctx)
	if err != nil {
		return nil, err
	}
	w := &Workers{db: m.db, sourceConfig: SourceStatus{State: "unconfigured", ActiveSource: "none", FailoverState: "disabled"},
		usdc: &usdcRuntime{db: m.db, workspace: m.settings, fence: usdcstore.NewSettlementFence(), previewDebt: true},
		bnb:  &bnbRuntime{db: m.db}}
	g := &bscGeneration{workers: w, generation: x.Generation}
	if x.Endpoint == "" {
		return g, nil
	}
	w.scanner, err = scanner.NewWorkspaceWorker(m.db, x.Endpoint, scanner.Config{Poll: sourcePoll, ReadyMaxLag: sourceReadyLag, MaxBlocks: workspaceBSCLogBlocks})
	if err != nil {
		return nil, bscsettings.ErrUnavailable
	}
	source, err := scanner.NewWorkspaceHTTP(x.Endpoint, 8192)
	if err != nil || w.configureUSDCSource(source, true, currentUSDCQuote) != nil {
		return nil, bscsettings.ErrUnavailable
	}
	client, err := bnbsource.NewWorkspaceGrossDirectClient(x.Endpoint)
	if err != nil {
		return nil, bscsettings.ErrUnavailable
	}
	observer, err := newWorkspaceBNBObserver(m.db, client)
	if err != nil {
		return nil, bscsettings.ErrUnavailable
	}
	for _, n := range x.Native {
		// The source identity is independent of API credential rotations.
		p := bnbstore.GrossPilot{
			WorkspaceGeneration: x.Generation, Project: n.Project, Recipient: n.Address,
			CallbackVersion: n.Version, Destination: n.Destination, KeyDigest: n.KeyDigest, SourceDigest: x.SourceDigest,
		}
		if p.Validate() {
			observer.workspacePilots[p.Project] = p
			if n.Enabled {
				g.bnbs = append(g.bnbs, p)
			}
		}
	}
	w.bnb.observer = observer
	w.bnb.quote = currentBNBQuote
	return g, nil
}

type bscPause struct {
	stopped, resume chan struct{}
}

// The single gateway must stop committing scan positions before comparing
// them with the replacement. Always release the coordinator, even on timeout.
func (m *workspaceBSC) pause(parent context.Context) (func(), error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	req := bscPause{make(chan struct{}), make(chan struct{})}
	select {
	case <-ctx.Done():
		return nil, bscsettings.ErrUnavailable
	case m.pauses <- req:
	}
	release := func() { close(req.resume) }
	select {
	case <-ctx.Done():
		release()
		return nil, bscsettings.ErrUnavailable
	case <-req.stopped:
		return release, nil
	}
}

func (m *workspaceBSC) run(ctx context.Context) {
	suspended := false
	stop := m.active.Load().start(ctx)
	defer func() { stop() }()
	// Notifications keep edits immediate. Polling recovers an unknown commit
	// acknowledgement or a lost wakeup, including after a DB reconnect.
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case req := <-m.pauses:
			m.active.Load().paused.Store(true)
			stop()
			suspended = true
			close(req.stopped)
			select {
			case <-req.resume:
			case <-ctx.Done():
				return
			}
		case <-m.settings.Changed():
		case <-poll.C:
		}
		read, cancel := context.WithTimeout(ctx, 4*time.Second)
		generation, err := m.settings.Generation(read)
		if err == nil && (suspended || generation != m.active.Load().generation) {
			var next *bscGeneration
			next, err = m.load(read)
			if err == nil {
				if !suspended {
					m.active.Load().paused.Store(true)
					stop()
				}
				suspended = false
				if ctx.Err() != nil {
					cancel()
					return
				}
				m.active.Store(next)
				stop = next.start(ctx)
			}
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("BSC settings reload pending")
		}
	}
}

func (g *bscGeneration) start(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	w := g.workers
	if w.scanner != nil {
		wg.Go(func() { w.scanner.Run(ctx) })
		wg.Go(func() { w.runBuyerConfirmations(ctx) })
		wg.Go(func() { w.usdc.observe(ctx) })
		wg.Go(func() { g.enroll(ctx) })
		if w.bnb.observer != nil {
			wg.Go(func() { defer w.bnb.observer.source.CloseIdleConnections(); g.observeBNB(ctx) })
			if len(g.bnbs) > 0 {
				wg.Go(func() { g.enrollBNB(ctx) })
			}
		}
	}
	wg.Go(func() { w.usdc.settle(ctx) })
	wg.Go(func() { w.bnb.settle(ctx) })
	return func() { cancel(); wg.Wait() }
}

// Only a saved project opt-in may create the first USDC watch. Keep the
// provider call outside SQL, then recheck the address, callback and source.
// Never reset a cursor, even after a pause or a changed provider.
func (g *bscGeneration) enroll(ctx context.Context) {
	for ctx.Err() == nil {
		pass, done := context.WithTimeout(ctx, 16*time.Second)
		g.enrollPending(pass)
		done()
		if !usdcSleep(ctx, 3*time.Second) {
			return
		}
	}
}

const pendingUSDC = ` FROM huetix_coss.bsc_methods m
 JOIN huetix_m0.projects p ON (p.id,p.current_address,p.callback_version)=(m.project_id,m.usdc_address,m.usdc_version)
 JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.callback_version)
 WHERE c.bsc_usdc_profile='epusdt-bsc-usdc-v1'
 AND NOT EXISTS(SELECT FROM huetix_m0.usdc_scan_cursors s WHERE s.recipient=m.usdc_address)`

func (g *bscGeneration) enrollPending(ctx context.Context) {
	db := g.workers.db
	var exists bool
	if db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+pendingUSDC+")").Scan(&exists) != nil || !exists {
		return
	}
	head, err := g.workers.usdc.anchor(ctx)
	if err != nil {
		return
	}
	_, _ = db.ExecContext(ctx, `INSERT INTO huetix_m0.usdc_scan_cursors
 (recipient,project_id,start_height,height,block_hash,block_time)
 SELECT m.usdc_address,m.project_id,$1::bigint+1,$1,$2,$3`+pendingUSDC+`
 AND EXISTS(SELECT FROM huetix_coss.bsc WHERE singleton AND generation=$4)
 ORDER BY p.id LIMIT 64 FOR SHARE OF p,m ON CONFLICT(recipient) DO NOTHING`, head.Height, head.Hash, head.Time, g.generation)
}

func (g *bscGeneration) observeBNB(ctx context.Context) {
	r := g.workers.bnb
	for ctx.Err() == nil {
		read, done := context.WithTimeout(ctx, 5*time.Second)
		err := r.observer.Prepare(read)
		done()
		if err == nil {
			var reports bnbObservationLog
			r.runBNBScans(ctx, &reports)
			return
		}
		if !usdcSleep(ctx, time.Second) {
			return
		}
	}
}

// Verify pending recipients using the generation's one shared RPC source.
// Admission serializes watch membership against the current durable frontier.
func (g *bscGeneration) enrollBNB(ctx context.Context) {
	src := g.workers.bnb.observer.source
	store := bnbstore.Store{DB: g.workers.db}
	for first := 0; ctx.Err() == nil; {
		pass, done := context.WithTimeout(ctx, 10*time.Second)
		var bound bnbsource.Boundary
		for n := 0; n < len(g.bnbs) && pass.Err() == nil; n++ {
			p := g.bnbs[first]
			first = (first + 1) % len(g.bnbs)
			admitted, err := store.GrossPilotState(pass, p)
			if err != nil || admitted {
				continue
			}
			if bound.Head().Height == 0 {
				bound, err = src.Bound(pass)
				if err != nil || !freshBNBHead(bound.Head()) {
					break
				}
			}
			evidence, err := src.CheckGrossDirectRecipient(pass, bound, p.Recipient)
			if err == nil {
				_ = store.AdmitGrossPilot(pass, p, src, evidence)
			}
		}
		done()
		if !usdcSleep(ctx, 3*time.Second) {
			return
		}
	}
}

// Every new order locks its own project first. Share-lock the installation
// generation through commit so an old proof cannot fund a new allocation.
// Idempotent replay, observation and settlement do not call this guard.
func checkBSCIssuance(ctx context.Context, tx *sql.Tx, method string) error {
	enabled, err := networksettings.MayIssue(ctx, tx, networksettings.BSC, method)
	if err != nil {
		return orderstore.ErrUnavailable
	}
	if !enabled {
		return orderstore.ErrPaymentNotReady
	}
	return nil
}

func (g *bscGeneration) check(method string) orderstore.IssueCheck {
	return func(ctx context.Context, tx *sql.Tx, project string) error {
		var allowed bool
		err := tx.QueryRowContext(ctx, `SELECT b.generation=$1 AND b.encrypted_rpc IS NOT NULL AND CASE $3::text
   WHEN 'usdt.bep20' THEN coalesce(m.usdt,true)
   WHEN 'usdc.bep20' THEN coalesce((m.usdc_address,m.usdc_version)=(p.current_address,p.callback_version),false)
   ELSE false END
   FROM huetix_coss.bsc b CROSS JOIN huetix_m0.projects p
   LEFT JOIN huetix_coss.bsc_methods m ON m.project_id=p.id WHERE b.singleton AND p.id=$2 FOR SHARE OF b`, g.generation, project, method).Scan(&allowed)
		if err != nil {
			return orderstore.ErrUnavailable
		}
		if !allowed || g.paused.Load() {
			return orderstore.ErrPaymentNotReady
		}
		return checkBSCIssuance(ctx, tx, method)
	}
}

func (m *workspaceBSC) selectUSDT() (orderstore.BSCReadiness, orderstore.IssueCheck) {
	g := m.active.Load()
	return g.workers.recipientReady, g.check("usdt.bep20")
}
func (m *workspaceBSC) status(ctx context.Context) SourceStatus {
	return m.active.Load().workers.sourceStatus(ctx)
}
func (m *workspaceBSC) confirming(o orderstore.Order) bool {
	return m.active.Load().workers.buyerConfirming(o)
}
func (m *workspaceBSC) ready(ctx context.Context, address string) (bool, error) {
	return m.active.Load().workers.recipientReady(ctx, address)
}
func (m *workspaceBSC) usdtObservation(ctx context.Context, p string) owner.BSCUSDTObservation {
	return m.active.Load().workers.bscUSDTObservation(ctx, p)
}
func (m *workspaceBSC) usdcReady(ctx context.Context, address string) (bool, error) {
	return m.active.Load().workers.usdc.ready(ctx, address)
}
func (m *workspaceBSC) bnbReady(ctx context.Context, project string) bool {
	c, ok, err := m.capability(ctx, project)
	return err == nil && ok && c.Ready
}
func (m *workspaceBSC) capability(ctx context.Context, project string) (orderhttp.BNBCapability, bool, error) {
	g := m.active.Load()
	started := time.Now()
	c, ok, err := g.workers.bnb.capability(ctx, project)
	if err == nil && ok && c.Enabled && !c.Ready && !g.paused.Load() &&
		g.workers.bnb.observer.waitForStatusRefresh(ctx, project, c.Recipient, started) {
		c, ok, err = g.workers.bnb.capability(ctx, project)
	}
	if !ok || err != nil {
		return c, ok, err
	}
	enabled, err := bscsettings.BNBEnabled(ctx, m.db, project, g.generation, false)
	if err != nil {
		return orderhttp.BNBCapability{}, true, err
	}
	c.Enabled = c.Enabled && enabled
	c.Issuance = c.Issuance && enabled
	c.Ready = c.Ready && enabled && !g.paused.Load() && m.active.Load() == g
	return c, true, nil
}
func (m *workspaceBSC) dispatch(origin string) (*orderhttp.USDCDispatch, *orderhttp.BNBDispatch) {
	stable := &orderhttp.USDCDispatch{Reader: usdcstore.RuntimeReader{DB: m.db}, SelectIssuer: func() usdcstore.Issuer {
		g := m.active.Load()
		issuer := g.workers.usdc.dispatch(origin).Issuer
		issuer.CheckIssue = g.check("usdc.bep20")
		return issuer
	}}
	native := &orderhttp.BNBDispatch{Reader: orderhttp.BNBSQLReader{DB: m.db}, Scope: m.capability, SelectIssuer: func(project string) bnbstore.Issuer {
		g := m.active.Load()
		r := g.workers.bnb
		var p *bnbstore.GrossPilot
		if r.observer != nil {
			p = r.observer.pilotFor(project)
		}
		issuer := r.issuer(origin, p)
		issuer.CheckIssue = func(ctx context.Context, tx *sql.Tx, project string) error {
			enabled, err := bscsettings.BNBEnabled(ctx, tx, project, g.generation, true)
			if err != nil {
				return orderstore.ErrUnavailable
			}
			if !enabled || g.paused.Load() {
				return orderstore.ErrPaymentNotReady
			}
			return checkBSCIssuance(ctx, tx, "bsc.bnb")
		}
		return issuer
	}}
	return stable, native
}
