package gateway

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/coresources"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

// A single gateway owns these generation pointers. Reads, settlement, auth
// and callback delivery are process-wide and survive each provider change.
// Only the selected chain's observers, local proofs and quotes are replaced.
type workspaceSources struct {
	allowOffers bool
	key         []byte
	db          *sql.DB
	bsc         *workspaceBSC
	store       *networksettings.Store
	core        *coresources.Store
	eth         EthereumRuntimeConfig
	tron        TRONRuntimeConfig
	verifyTRON  func(context.Context, string) error
	chains      map[string]*workspaceChain
	checks      map[string]*providerCheck

	trxRetry      atomic.Bool
	demoEstimates atomic.Bool
	demoRate      demoUSDTRateCache
}

type workspaceChain struct {
	name   string
	active atomic.Pointer[chainGeneration]
	pause  chan chainPause
}

type chainPause struct{ stopped, resume chan struct{} }
type chainGeneration struct {
	w               *Workers
	version         int64
	paused          atomic.Bool
	close           func()
	tronBalanceMu   sync.Mutex
	stopTRONBalance func()
}

func (w *Workers) ConfigureWorkspaceSources(ctx context.Context, key []byte, eth EthereumRuntimeConfig, tron TRONRuntimeConfig, allowOffers bool) error {
	if w == nil || w.workspace == nil || w.sources != nil || w.eth != nil || w.tron != nil || w.tonScanner != nil || !eth.Schema || !tron.Schema {
		return networksettings.ErrInvalid
	}
	store, err := networksettings.New(w.db, key)
	if err != nil || networksettings.Verify(ctx, w.db) != nil || owner.VerifyWorkspace(ctx, w.db) != nil {
		return networksettings.ErrUnavailable
	}
	core, err := coresources.New(w.db, key)
	if err != nil {
		return err
	}
	m := &workspaceSources{allowOffers: allowOffers, core: core, key: append([]byte(nil), key...), db: w.db, bsc: w.workspace, store: store, eth: eth, tron: tron, verifyTRON: verifyTRONCredential, chains: make(map[string]*workspaceChain), checks: make(map[string]*providerCheck)}
	m.checks[networksettings.BSC] = newProviderCheck()
	for _, name := range []string{networksettings.Ethereum, networksettings.TRON, networksettings.TON} {
		chain := &workspaceChain{name: name, pause: make(chan chainPause)}
		g, err := m.load(ctx, name, nil)
		if err != nil {
			return err
		}
		chain.active.Store(g)
		m.chains[name] = chain
		m.checks[name] = newProviderCheck()
	}
	// The permanent runtimes supply historical reads and settlement only.
	// Never use the observer's current credentials to decide old delivery.
	w.eth = &ethRuntime{db: w.db, cfg: eth, tokenSourceMode: owner.EthereumTokenSourceNotConfigured}
	w.tron = &tronRuntime{db: w.db, cfg: tron}
	w.sources = m
	return nil
}

func (m *workspaceSources) load(ctx context.Context, name string, current *chainGeneration) (*chainGeneration, error) {
	value, version, err := m.store.Load(ctx, name)
	if err != nil {
		return nil, err
	}
	if name == networksettings.TRON && current != nil && current.version == version {
		// Preparation may have stopped a generation without committing a
		// source change. Keep that client's local quota fence on resumption.
		return current, nil
	}
	w := &Workers{db: m.db}
	g := &chainGeneration{w: w, version: version, close: func() {}}
	switch name {
	case networksettings.Ethereum:
		if version == 0 {
			w.eth = &ethRuntime{db: m.db, cfg: m.eth, tokenSourceMode: owner.EthereumTokenSourceNotConfigured}
			break
		}
		err = w.configureEthereum(m.eth, value, true)
		g.close = func() {
			if s, ok := w.eth.source.(interface{ Close() }); ok {
				s.Close()
			}
			if s, ok := w.eth.nativeSource.(interface{ Close() }); ok {
				s.Close()
			}
		}
	case networksettings.TRON:
		if version == 0 {
			w.tron = &tronRuntime{db: m.db, cfg: m.tron}
			break
		}
		err = w.configureTRON(ctx, m.tron, value)
	case networksettings.TON:
		if version == 0 {
			break
		}
		var src *tonsource.Client
		src, err = tonsource.NewClient(tonsource.Config{APIKey: value})
		if err == nil {
			g.close = src.Close
			err = w.ConfigureTON(src, CurrentTONNativeQuote)
			if err == nil {
				err = w.ConfigureTONUSDT(CurrentTONUSDTQuote)
			}
		}
	default:
		return nil, networksettings.ErrInvalid
	}
	if err != nil {
		g.close()
		return nil, networksettings.ErrUnavailable
	}
	return g, nil
}

func (g *chainGeneration) start(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	w := g.w
	if w.eth != nil {
		if w.eth.source != nil {
			wg.Go(func() { w.eth.runScan(ctx) })
		}
		if w.eth.nativeSource != nil {
			wg.Go(func() { w.eth.runNativeScan(ctx) })
		}
	}
	if w.tron != nil && w.tron.scanner != nil {
		wg.Go(func() { w.tron.scanner.Run(ctx) })
		wg.Go(func() { w.tron.qualifyTRX(ctx) })
		wg.Go(func() { w.tron.initWatches(ctx) })
	}
	if w.tonScanner != nil {
		wg.Go(func() { w.tonScanner.Run(ctx) })
	}
	return func() {
		g.paused.Store(true)
		cancel()
		if w.tron != nil {
			g.tronBalanceMu.Lock()
			stop := g.stopTRONBalance
			g.tronBalanceMu.Unlock()
			if stop != nil {
				// Include an arriving durable 429 in the outgoing quota snapshot.
				stop()
			}
		}
		wg.Wait()
		g.close()
	}
}

func (m *workspaceSources) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { owner.RunMarketHistory(ctx, m.db, workspaceMarket) })
	for name, check := range m.checks {
		wg.Go(func() {
			check.watch(ctx, func(ctx context.Context) { _, _ = m.check(ctx, name) })
		})
	}
	wg.Go(func() { owner.RunDutyAlerts(ctx, m.db, m.key, m.alertState) })
	if m.demoEstimates.Load() {
		wg.Go(func() { m.demoRate.run(ctx, CurrentTONUSDTQuote) })
	}
	wg.Go(func() { owner.RunNotifications(ctx, m.db, m.key) })
	wg.Go(func() { owner.RunProjectCommands(ctx, m.db, m.key, m.allowOffers) })
	for _, c := range m.chains {
		wg.Go(func() { m.runChain(ctx, c) })
	}
	wg.Wait()
}

// Every owner write holds a pause ticket until the SQL commit outcome is
// known. Reload from the durable row even after a rollback or lost response.
func (m *workspaceSources) runChain(ctx context.Context, c *workspaceChain) {
	stop := c.active.Load().start(ctx)
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case req := <-c.pause:
			stop()
			stop = nil
			close(req.stopped)
			select {
			case <-req.resume:
			case <-ctx.Done():
				return
			}
		}
		for ctx.Err() == nil {
			read, cancel := context.WithTimeout(ctx, 4*time.Second)
			next, err := m.load(read, c.name, c.active.Load())
			cancel()
			if err == nil {
				c.active.Store(next)
				stop = next.start(ctx)
				next.paused.Store(false)
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}
func (c *workspaceChain) suspend(parent context.Context) (func(), error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	req := chainPause{make(chan struct{}), make(chan struct{})}
	select {
	case c.pause <- req:
	case <-ctx.Done():
		return nil, networksettings.ErrUnavailable
	}
	resume := func() { close(req.resume) }
	select {
	case <-req.stopped:
		return resume, nil
	case <-ctx.Done():
		resume()
		return nil, networksettings.ErrUnavailable
	}
}

func (m *workspaceSources) active(name string) *chainGeneration { return m.chains[name].active.Load() }
func (g *chainGeneration) current(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	if g.paused.Load() || g.version == 0 {
		return false, nil
	}
	ok, err := networksettings.Current(ctx, tx, name, g.version)
	return ok && !g.paused.Load(), err
}
func (m *workspaceSources) tonReady(address string) bool {
	g := m.active(networksettings.TON)
	return !g.paused.Load() && g.w.tonScanner != nil && g.w.tonScanner.Ready(address)
}
func (m *workspaceSources) checkTON(ctx context.Context, tx *sql.Tx, method, address string) (bool, error) {
	g := m.active(networksettings.TON)
	ok, err := g.current(ctx, tx, networksettings.TON)
	if !ok || err != nil {
		return false, err
	}
	enabled, err := networksettings.MayIssue(ctx, tx, networksettings.TON, method)
	return enabled && g.w.tonScanner != nil && g.w.tonScanner.Ready(address), err
}

func (m *workspaceSources) issuanceObservation(network string) owner.IssuanceObservation {
	var o owner.IssuanceObservation
	if network != networksettings.BSC {
		return o
	}
	worker := m.bsc.active.Load().workers.scanner
	if worker == nil {
		return o
	}
	st := worker.Status()
	if !st.LastCheck.IsZero() {
		stamp := st.LastCheck.UTC()
		o.CheckedAt = &stamp
	}
	if st.Cursor > 0 && st.Cursor <= 9007199254740991 {
		o.Cursor = &st.Cursor
	}
	if st.Finalized > 0 && st.Finalized <= 9007199254740991 {
		o.Tip = &st.Finalized
	}
	return o
}

func (m *workspaceSources) tronBalance(ctx context.Context, recipient string) (string, string, error) {
	g := m.active(networksettings.TRON)
	g.tronBalanceMu.Lock()
	if g.paused.Load() || g.version == 0 || g.stopTRONBalance != nil {
		g.tronBalanceMu.Unlock()
		return "", "", networksettings.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	finished := make(chan struct{})
	g.stopTRONBalance = func() {
		cancel()
		<-finished
	}
	g.tronBalanceMu.Unlock()
	defer func() {
		cancel()
		g.tronBalanceMu.Lock()
		g.stopTRONBalance = nil
		close(finished)
		g.tronBalanceMu.Unlock()
	}()
	trx, usdt, err := g.w.tron.walletBalance(ctx, recipient)
	if ctx.Err() != nil || g.paused.Load() {
		return "", "", networksettings.ErrUnavailable
	}
	return trx, usdt, err
}

func (m *workspaceSources) bindOwner(cfg *owner.Config) {
	cfg.Sources = &owner.NetworkSources{Key: m.key, Read: m.read, Check: m.check, CheckReserve: m.checkReserve, Prepare: m.prepare,
		TONConfigured: func() bool { g := m.active(networksettings.TON); return g.version > 0 && !g.paused.Load() }}
	cfg.Sources.TRONBalance = m.tronBalance
	cfg.Sources.Core = m.core
	cfg.Sources.IssuanceObservation = m.issuanceObservation
	cfg.Sources.Market = workspaceMarket
	cfg.Sources.InvoiceMarket = workspaceInvoiceMarket
	cfg.Sources.Connection = func(ctx context.Context, n string) (string, error) { v, _, err := m.store.Load(ctx, n); return v, err }
	// Set handlers only persist the receiving address and callback binding.
	// Readiness always uses the current observer and its own epoch.
	cfg.Ethereum.Get = func(ctx context.Context, id string) (owner.EthereumProjectState, error) {
		return m.active(networksettings.Ethereum).w.eth.ownerConfig().Get(ctx, id)
	}
	cfg.TRON.Get = func(ctx context.Context, id string) (owner.TRONProjectState, error) {
		return m.active(networksettings.TRON).w.tron.ownerConfig().Get(ctx, id)
	}
}

func (m *workspaceSources) bindIssuers(origin string, tron, eth *orderhttp.TRONDispatch) {
	// Freeze the observer once for a create. Check its revision only for new
	// allocations, under the same SQL transaction as the order. Replays keep
	// their original result even when a provider is missing or paused.
	eth.CreateAuthorized = func(ctx context.Context, project, method string, intent orderstore.Intent, auth func(context.Context, *sql.Tx, string) error) (orderhttp.TRONInvoice, bool, error) {
		g := m.active(networksettings.Ethereum)
		store := g.w.eth.store(origin)
		store.CheckIssue = func(ctx context.Context, tx *sql.Tx, method string) (bool, error) {
			return networksettings.MayIssue(ctx, tx, networksettings.Ethereum, method)
		}
		ready := store.Ready
		store.Ready = func(ctx context.Context, tx *sql.Tx, method, recipient string, at time.Time) (bool, error) {
			ok, err := g.current(ctx, tx, networksettings.Ethereum)
			if !ok || err != nil {
				return false, err
			}
			return ready(ctx, tx, method, recipient, at)
		}
		v, created, err := store.CreateAuthorized(ctx, project, method, intent, auth)
		return orderhttp.TRONInvoice(v), created, err
	}
	tron.CreateAuthorized = func(ctx context.Context, project, method string, intent orderstore.Intent, auth func(context.Context, *sql.Tx, string) error) (orderhttp.TRONInvoice, bool, error) {
		g := m.active(networksettings.TRON)
		store := m.tronStore(g, origin)
		ready := store.Ready
		store.Ready = func(ctx context.Context, tx *sql.Tx, method, recipient string, at time.Time) (bool, error) {
			ok, err := g.current(ctx, tx, networksettings.TRON)
			if !ok || err != nil {
				return false, err
			}
			enabled, err := networksettings.MayIssue(ctx, tx, networksettings.TRON, method)
			if !enabled || err != nil {
				return false, err
			}
			return ready(ctx, tx, method, recipient, at)
		}
		v, created, err := store.CreateAuthorized(ctx, project, method, intent, auth)
		return orderhttp.TRONInvoice(v), created, err
	}
}

// A provider change publishes a new runtime while admitted HTTP requests
// may still be in flight. Share the retry slot and fence the old runtime.
func (m *workspaceSources) tronStore(g *chainGeneration, origin string) *orderstore.TRONStore {
	return g.w.tron.storeWithRetry(origin, trxQuoteRetry{
		busy:    &m.trxRetry,
		current: func() bool { return !g.paused.Load() && m.active(networksettings.TRON) == g },
	})
}

// WorkspaceCoreSource binds the scanner and owner editor to the same network settings.
func (w *Workers) WorkspaceCoreSource(network string) utxo.Source {
	if w == nil || w.sources == nil || w.sources.core == nil {
		return nil
	}
	source := w.sources.core.Source(network)
	if source == nil {
		return nil
	}
	return source
}
