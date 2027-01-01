package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// Reachability of the configured mainnet service is diagnostic only. It
// never grants invoice readiness, which requires the actual watch and quote.
type providerCheck struct {
	gate chan struct{}
	wake chan struct{}
	last atomic.Pointer[providerResult]

	// Short-lived candidate cooldowns are serialized by gate. A backup key's
	// quota response cannot change the active scanner's durable health.
	tronCandidateHolds map[[sha256.Size]byte]time.Time
}
type providerResult struct {
	revision int64
	state    string
	at       time.Time
}

func newProviderCheck() *providerCheck {
	return &providerCheck{gate: make(chan struct{}, 1), wake: make(chan struct{}, 1)}
}

// A slow source must not delay other chains or the owner session. Start once
// per installed worker, never per open tab. A save also wakes the loop.
func (p *providerCheck) watch(ctx context.Context, refresh func(context.Context)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-p.wake:
		}
		if ctx.Err() != nil {
			return
		}
		refresh(ctx)
		timer.Reset(40 * time.Second)
	}
}

func (p *providerCheck) changed() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *providerCheck) acquire(ctx context.Context) bool {
	select {
	case p.gate <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *providerCheck) release() { <-p.gate }

func (p *providerCheck) state(rev int64, configured bool) networksettings.State {
	status := "missing"
	if configured {
		status = "pending"
		if r := p.last.Load(); r != nil && r.revision == rev && time.Since(r.at) < time.Minute {
			status = r.state
		}
	}
	return networksettings.State{Revision: rev, Configured: configured, Status: status}
}

func (m *workspaceSources) read(ctx context.Context) (map[string]networksettings.State, error) {
	versions, err := m.store.Revisions(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[string]networksettings.State, 4)
	for name, rev := range versions {
		if name == networksettings.TRON && m.chains[name] != nil {
			status, err := m.tronProviderState(ctx, rev, false)
			if err != nil {
				status = "unavailable"
			}
			result[name] = networksettings.State{Revision: rev, Configured: rev > 0, Status: status}
			continue
		}
		result[name] = m.checks[name].state(rev, rev > 0)
	}
	rev, configured, err := m.bsc.settings.Global(ctx)
	if err != nil {
		return nil, err
	}
	result[networksettings.BSC] = m.checks[networksettings.BSC].state(rev, configured)
	return result, nil
}

func (m *workspaceSources) alertState(parent context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	states, err := m.read(ctx)
	if err != nil {
		return "", err
	}
	if s, ok := states[name]; ok && s.Status != "pending" {
		return s.Status, nil
	}
	return m.check(ctx, name)
}

func (m *workspaceSources) check(parent context.Context, name string) (string, error) {
	if name != networksettings.TRON {
		return m.checkUsing(parent, name, m.probe)
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	p := m.checks[name]
	if !p.acquire(ctx) {
		return "", networksettings.ErrUnavailable
	}
	defer p.release()
	var revision int64
	const query = `SELECT revision FROM huetix_coss.network_sources WHERE network='tron'`
	if err := m.db.QueryRowContext(ctx, query).Scan(&revision); err != nil {
		return "", networksettings.ErrUnavailable
	}
	status, err := m.tronProviderState(ctx, revision, true)
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil || parent.Err() != nil {
			return "", networksettings.ErrUnavailable
		}
		status = "unavailable"
	}
	checkCtx, stop := context.WithTimeout(parent, 2*time.Second)
	defer stop()
	var current int64
	if err := m.db.QueryRowContext(checkCtx, query).Scan(&current); err != nil {
		return "", networksettings.ErrUnavailable
	}
	if current != revision {
		return "", networksettings.ErrConflict
	}
	return status, nil
}

func (m *workspaceSources) tronProviderState(ctx context.Context, revision int64, refresh bool) (string, error) {
	if revision == 0 {
		return "missing", nil
	}
	g := m.active(networksettings.TRON)
	if g.version != revision || g.paused.Load() || g.w.tron.scanner == nil {
		return "pending", nil
	}
	if !g.w.tron.quotaRetryAt().IsZero() {
		return "unavailable", nil
	}
	state, err := g.w.tron.scanner.ProviderState(ctx, refresh)
	if g.paused.Load() || m.active(networksettings.TRON) != g {
		return "pending", nil
	}
	if !g.w.tron.quotaRetryAt().IsZero() {
		return "unavailable", nil
	}
	return state, err
}

func (m *workspaceSources) checkUsing(parent context.Context, name string, probe func(context.Context, string, string, bool) error) (string, error) {
	p := m.checks[name]
	if p == nil {
		return "", networksettings.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	if !p.acquire(ctx) {
		return "", networksettings.ErrUnavailable
	}
	defer p.release()
	var value string
	var rev int64
	var err error
	if name == networksettings.BSC {
		value, rev, err = m.bsc.settings.Connection(ctx)
	} else {
		value, rev, err = m.store.Load(ctx, name)
	}
	if err != nil {
		return "", err
	}
	if value == "" {
		return "missing", nil
	}
	if r := p.last.Load(); r != nil && r.revision == rev && time.Since(r.at) < 5*time.Second {
		return r.state, nil
	}
	status := "unavailable"
	if probe(ctx, name, value, false) == nil {
		status = "ready"
	}
	if parent.Err() != nil {
		return "", networksettings.ErrUnavailable
	}
	// The upstream timeout is itself an observation. Give the revision
	// read its own bounded window, including when the worker runs forever.
	checkCtx, stop := context.WithTimeout(parent, 2*time.Second)
	defer stop()
	var current int64
	if name == networksettings.BSC {
		current, _, err = m.bsc.settings.Global(checkCtx)
	} else {
		err = m.db.QueryRowContext(checkCtx, `SELECT revision FROM huetix_coss.network_sources WHERE network=$1`, name).Scan(&current)
	}
	if err != nil || checkCtx.Err() != nil {
		return "", networksettings.ErrUnavailable
	}
	if current != rev {
		return "", networksettings.ErrConflict
	}
	p.last.Store(&providerResult{revision: rev, state: status, at: time.Now()})
	return status, nil
}

// Diagnostic only. Never pause a worker, mutate the primary health cache,
// or grant issuance based on a backup probe.
func (m *workspaceSources) checkReserve(parent context.Context, name, value string) error {
	p := m.checks[name]
	if p == nil || !networksettings.Valid(name, value) {
		return networksettings.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	if !p.acquire(ctx) {
		return networksettings.ErrUnavailable
	}
	defer p.release()
	if name == networksettings.TRON {
		current, revision, err := m.store.Load(ctx, name)
		if err != nil {
			return err
		}
		if value == current {
			return m.requireCurrentTRONProvider(ctx, revision)
		}
	}
	if m.probe(ctx, name, value, false) != nil {
		return networksettings.ErrUnavailable
	}
	return nil
}

func (m *workspaceSources) requireCurrentTRONProvider(ctx context.Context, revision int64) error {
	state, err := m.tronProviderState(ctx, revision, false)
	if err != nil || state != "ready" {
		return networksettings.ErrUnavailable
	}
	return nil
}

func (m *workspaceSources) prepare(ctx context.Context, name, value string, revision int64) (owner.PreparedNetworkSource, error) {
	if !networksettings.Valid(name, value) {
		return owner.PreparedNetworkSource{}, networksettings.ErrInvalid
	}
	// Keep a TRON source check from starting on the outgoing generation
	// after the worker has been stopped for credential validation.
	release := func() {}
	if name == networksettings.TRON {
		p := m.checks[name]
		bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
		acquired := p.acquire(bounded)
		cancel()
		if !acquired {
			return owner.PreparedNetworkSource{}, networksettings.ErrUnavailable
		}
		release = p.release
	}
	states, err := m.read(ctx)
	if err != nil {
		release()
		return owner.PreparedNetworkSource{}, err
	}
	if states[name].Revision != revision {
		release()
		return owner.PreparedNetworkSource{}, networksettings.ErrConflict
	}
	var current string
	if name == networksettings.TRON {
		var rev int64
		current, rev, err = m.store.Load(ctx, name)
		if err != nil {
			release()
			return owner.PreparedNetworkSource{}, err
		}
		if rev != revision {
			release()
			return owner.PreparedNetworkSource{}, networksettings.ErrConflict
		}
		if value == current {
			// Use current evidence before pausing the generation. A new
			// client with the same key would evade the active pacer's hold.
			if err := m.requireCurrentTRONProvider(ctx, revision); err != nil {
				release()
				return owner.PreparedNetworkSource{}, err
			}
		} else if err := m.requireTRONCandidate(ctx, value); err != nil {
			release()
			return owner.PreparedNetworkSource{}, err
		}
	}
	var resume func()
	if name == networksettings.BSC {
		resume, err = m.bsc.pause(ctx)
	} else {
		resume, err = m.chains[name].suspend(ctx)
	}
	if err != nil {
		release()
		return owner.PreparedNetworkSource{}, err
	}
	// The old workers have joined. Check any saved positions before a new
	// URL can reach a live scanner. First setup remains possible when offline.
	bounded, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if name == networksettings.BSC {
		err = m.bsc.settings.VerifyReplacement(bounded, value)
	} else if states[name].Configured && (name != networksettings.TRON || value != current) {
		err = m.probe(bounded, name, value, true)
	}
	if err != nil {
		resume()
		release()
		return owner.PreparedNetworkSource{}, networksettings.ErrUnavailable
	}
	var outgoingQuota time.Time
	if name == networksettings.TRON && current != "" {
		if g := m.active(name); g.version == revision {
			outgoingQuota = g.w.tron.quotaRetryAt()
		}
		if value == current && !outgoingQuota.IsZero() {
			resume()
			release()
			return owner.PreparedNetworkSource{}, networksettings.ErrUnavailable
		}
	}
	return owner.PreparedNetworkSource{
		Resume: func() {
			resume()
			release()
			m.checks[name].changed()
		},
		Save: func(ctx context.Context, tx *sql.Tx) error {
			if err := m.save(ctx, tx, name, value, revision); err != nil {
				return err
			}
			if name == networksettings.TRON && value != current {
				return m.activateTRONCredential(ctx, tx, current, value, outgoingQuota)
			}
			return nil
		},
	}, nil
}

func (m *workspaceSources) save(ctx context.Context, tx *sql.Tx, name, value string, revision int64) error {
	if name != networksettings.BSC {
		return m.store.Save(ctx, tx, name, value, revision)
	}
	err := m.bsc.settings.SaveGlobal(ctx, tx, revision, value)
	if errors.Is(err, bscsettings.ErrConflict) {
		return networksettings.ErrConflict
	}
	if errors.Is(err, bscsettings.ErrInvalid) {
		return networksettings.ErrInvalid
	}
	return err
}

func (m *workspaceSources) probe(ctx context.Context, name, value string, rotation bool) error {
	// TON and TRON use fixed mainnet endpoints. On a key change always
	// validate credentials before replacing a source with active watches.
	if rotation && name == networksettings.TON {
		var watches bool
		if m.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.ton_watch)`).Scan(&watches) != nil {
			return networksettings.ErrUnavailable
		}
		if !watches {
			return nil
		}
	}
	switch name {
	case networksettings.TRON:
		if err := m.requireTRONCandidate(ctx, value); err != nil {
			return err
		}
		return m.checks[name].checkTRONCandidate(ctx, value, func(ctx context.Context, value string) error {
			err := m.verifyTRON(ctx, value)
			var limited *tron.HTTPError
			if errors.As(err, &limited) && limited.RetryDelay() > 0 {
				return errors.Join(err, m.rememberTRONCandidateHold(ctx, value, limited.RetryDelay()))
			}
			return err
		})
	case networksettings.TON:
		c, err := tonsource.NewClient(tonsource.Config{APIKey: value})
		if err == nil {
			defer c.Close()
			_, err = c.Boundary(ctx)
		}
		return err
	case networksettings.BSC:
		c, err := scanner.NewWorkspaceHTTP(value, 1000)
		if err != nil {
			return err
		}
		defer c.Close()
		h, err := c.Finalized(ctx)
		if err != nil || !freshProviderTime(int64(h.Time), time.Minute) {
			return networksettings.ErrUnavailable
		}
		return nil
	case networksettings.Ethereum:
		return m.checkEthereum(ctx, value, rotation)
	}
	return networksettings.ErrInvalid
}

// Only reserve and rotation call this under the provider check gate with
// an explicit credential different from the active revision.
func (p *providerCheck) checkTRONCandidate(ctx context.Context, value string, verify func(context.Context, string) error) error {
	const maxTRONCandidateHolds = 32
	now := time.Now()
	for key, until := range p.tronCandidateHolds {
		if !now.Before(until) {
			delete(p.tronCandidateHolds, key)
		}
	}
	key := sha256.Sum256([]byte(value))
	if _, blocked := p.tronCandidateHolds[key]; blocked || len(p.tronCandidateHolds) >= maxTRONCandidateHolds {
		return networksettings.ErrUnavailable
	}
	err := verify(ctx, value)
	var upstream *tron.HTTPError
	if errors.As(err, &upstream) && upstream.RetryDelay() > 0 {
		if p.tronCandidateHolds == nil {
			p.tronCandidateHolds = make(map[[sha256.Size]byte]time.Time)
		}
		p.tronCandidateHolds[key] = time.Now().Add(min(upstream.RetryDelay(), 24*time.Hour))
	}
	return err
}

func verifyTRONCredential(ctx context.Context, value string) error {
	c, err := tron.NewWorkspaceClient(value)
	if err == nil {
		_, err = c.Head(ctx)
	}
	return err
}

func freshProviderTime(stamp int64, maxAge time.Duration) bool {
	age := time.Since(time.Unix(stamp, 0))
	return age >= -10*time.Second && age <= maxAge
}

func (m *workspaceSources) checkEthereum(ctx context.Context, value string, rotation bool) error {
	var anchors []ethsource.Header
	var oldestNative *ethsource.Header
	if rotation {
		rows, err := m.db.QueryContext(ctx, `SELECT cursor_height,cursor_hash,bool_or(method=$1) FROM huetix_m0.eth_scan_watch GROUP BY cursor_height,cursor_hash ORDER BY cursor_height DESC`, ethrail.Native)
		if err != nil {
			return networksettings.ErrUnavailable
		}
		defer rows.Close()
		for rows.Next() {
			var h ethsource.Header
			var native bool
			if rows.Scan(&h.Height, &h.Hash, &native) != nil {
				return networksettings.ErrUnavailable
			}
			if native {
				oldestNative = &h
			}
			anchors = append(anchors, h)
		}
		if rows.Err() != nil {
			return networksettings.ErrUnavailable
		}
		if len(anchors) == 0 {
			return nil
		}
	}
	c, err := ethsource.NewWorkspace(value)
	if err != nil {
		return err
	}
	defer c.Close()
	h, err := c.Heads(ctx)
	if err != nil || !freshProviderTime(h.Latest.Time, time.Minute) || !freshProviderTime(h.Finalized.Time, 30*time.Minute) {
		return networksettings.ErrUnavailable
	}
	if len(anchors) > 0 && h.Finalized.Height < anchors[0].Height {
		return networksettings.ErrUnavailable
	}
	if c.VerifyToken(ctx, ethsource.USDT) != nil || c.VerifyToken(ctx, ethsource.USDC) != nil {
		return networksettings.ErrUnavailable
	}
	// Probe a single finalized block with the production token filter. Use
	// public contract addresses instead of disclosing a project's recipients.
	sampleHeight := h.Finalized.Height
	if len(anchors) > 0 {
		sampleHeight = anchors[len(anchors)-1].Height
	}
	if _, err := c.Scan(ctx, h.Finalized, sampleHeight, sampleHeight, []ethsource.Scope{{Contract: ethsource.USDT, Recipient: ethsource.USDC}, {Contract: ethsource.USDC, Recipient: ethsource.USDT}}); err != nil {
		return networksettings.ErrUnavailable
	}
	if !rotation || oldestNative != nil {
		sample := h.Finalized
		if oldestNative != nil {
			sample = *oldestNative
		}
		reader, e := ethnative.NewWorkspace(value)
		if e != nil {
			return networksettings.ErrUnavailable
		}
		defer reader.Close()
		if reader.CheckRead(ctx, sample) != nil {
			return networksettings.ErrUnavailable
		}
	}
	bounded, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	width := min(len(anchors), 4)
	for offset := range width {
		wg.Go(func() {
			for i := offset; i < len(anchors) && bounded.Err() == nil; i += width {
				a := anchors[i]
				b, err := c.Header(bounded, a.Height)
				if err != nil || b.Hash != a.Hash {
					cancel()
					return
				}
			}
		})
	}
	wg.Wait()
	if bounded.Err() != nil {
		return networksettings.ErrUnavailable
	}
	return nil
}
