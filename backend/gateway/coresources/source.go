package coresources

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

type reading struct {
	role       string
	providerID [sha256.Size]byte
	tip        *uint64
	ok         bool
}
type closable interface {
	utxo.Source
	CloseIdleConnections()
}
type openSources struct {
	providerID       [sha256.Size]byte
	primary, reserve closable
}

func (opened *openSources) close() {
	if opened.primary != nil {
		opened.primary.CloseIdleConnections()
	}
	if opened.reserve != nil {
		opened.reserve.CloseIdleConnections()
	}
}

type Source struct {
	utxo.Source
	store         *Store
	name, network string
	gate          chan struct{}
	wake          chan struct{}
	probe         chan struct{}
	active        *openSources
	preferReserve bool
	observed      atomic.Pointer[reading]
}

func newSource(store *Store, name string, public utxo.Source) *Source {
	return &Source{Source: public, store: store, name: name, network: name + ":main", gate: make(chan struct{}, 1), wake: make(chan struct{}, 1), probe: make(chan struct{}, 1)}
}

func (s *Source) lock(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case s.gate <- struct{}{}:
		return true
	}
}
func (s *Source) unlock()                   { <-s.gate }
func (s *Source) ScanWake() <-chan struct{} { return s.wake }
func (s *Source) notifyScanner() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Source) client(e *Endpoint) (closable, error) {
	if e == nil {
		return nil, nil
	}
	cfg := btcsource.ClientConfig{Endpoint: e.URL, Username: e.Username, Password: e.Password}
	switch s.name {
	case "bitcoin":
		c, err := btcsource.NewPublicCore(cfg)
		if err != nil {
			return nil, networksettings.ErrInvalid
		}
		return c, nil
	case "litecoin":
		c, err := ltcsource.NewPublicCore(cfg)
		if err != nil {
			return nil, networksettings.ErrInvalid
		}
		return c, nil
	}
	return nil, networksettings.ErrInvalid
}

func (s *Source) current(ctx context.Context) (*openSources, error) {
	c, _, _, err := s.store.load(ctx, s.name)
	if err != nil {
		return nil, err
	}
	providerID := c.providerID()
	if s.active != nil && s.active.providerID == providerID {
		return s.active, nil
	}
	opened := &openSources{providerID: providerID}
	if opened.primary, err = s.client(c.Primary); err != nil {
		return nil, err
	}
	if opened.reserve, err = s.client(c.Reserve); err != nil {
		opened.close()
		return nil, err
	}
	if s.active != nil {
		s.active.close()
	}
	s.active = opened
	s.preferReserve = false
	return opened, nil
}

func (s *Source) Acquire(ctx context.Context) (utxo.Source, func(error), error) {
	if !s.lock(ctx) {
		return nil, nil, ctx.Err()
	}
	sources, err := s.current(ctx)
	if err != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, _ = s.store.db.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET checked_at=NULL WHERE network=$1`, s.network)
		s.observed.Store(nil)
		s.unlock()
		return nil, nil, err
	}
	snapshot := &reading{providerID: sources.providerID, role: "public"}
	var source utxo.Source = s.Source
	if sources.primary != nil {
		role, client := "primary", sources.primary
		if s.preferReserve && sources.reserve != nil {
			role, client = "reserve", sources.reserve
		}
		snapshot.role = role
		source = verifiedSource{network: s.network, provider: client, witness: s.Source}
	}
	pinned := recordPosition{Source: source, reading: snapshot}
	return pinned, func(err error) {
		defer s.unlock()
		snapshot.ok = err == nil
		s.observed.Store(snapshot)
		// Keep a provider pinned for the complete attempt, including the durable
		// fingerprint checks. If verification fails, reassess with the other
		// provider on the next scheduled attempt, using the same saved cursor.
		if errors.Is(err, utxo.ErrChain) && sources.reserve != nil {
			s.preferReserve = snapshot.role == "primary"
			if s.preferReserve {
				s.notifyScanner()
			}
		}
	}, nil
}

type recordPosition struct {
	utxo.Source
	reading *reading
}

func (s recordPosition) ScanPublicPair() bool { return s.reading.role == "public" }

func (s recordPosition) Position(ctx context.Context) (btcsource.Position, error) {
	p, err := s.Source.Position(ctx)
	if err == nil {
		s.reading.tip = &p.TipHeight
	}
	return p, err
}

type verifiedSource struct {
	network           string
	provider, witness utxo.Source
}

func (s verifiedSource) Position(ctx context.Context) (btcsource.Position, error) {
	p, err := s.provider.Position(ctx)
	if err != nil {
		return btcsource.Position{}, err
	}
	if p.Network != s.network || p.InitialDownload || p.TipHeight < 1 || p.TipHeight != p.HeaderHeight {
		return btcsource.Position{}, btcsource.ErrInvalid
	}
	witness, err := s.witness.Position(ctx)
	if err != nil {
		return btcsource.Position{}, err
	}
	if witness.Network != s.network || witness.TipHeight > p.TipHeight || p.TipHeight-witness.TipHeight > 2 {
		return btcsource.Position{}, btcsource.ErrChainChanged
	}
	hash := witness.TipHash
	if witness.TipHeight != p.TipHeight {
		hash, err = s.witness.HashAt(ctx, p.TipHeight)
		if err != nil {
			return btcsource.Position{}, err
		}
	}
	if p.TipHash != hash {
		return btcsource.Position{}, btcsource.ErrChainChanged
	}
	return p, nil
}
func (s verifiedSource) HashAt(ctx context.Context, height uint64) (string, error) {
	hash, err := s.provider.HashAt(ctx, height)
	if err != nil {
		return "", err
	}
	other, err := s.witness.HashAt(ctx, height)
	if err != nil {
		return "", err
	}
	if hash != other {
		return "", btcsource.ErrChainChanged
	}
	return hash, nil
}
func (s verifiedSource) ReadBlock(ctx context.Context, height uint64) (btcsource.Block, error) {
	block, err := s.provider.ReadBlock(ctx, height)
	if err != nil {
		return btcsource.Block{}, err
	}
	hash, err := s.witness.HashAt(ctx, height)
	if err != nil {
		return btcsource.Block{}, err
	}
	if block.Hash != hash || block.Network != s.network || block.Height != height {
		return btcsource.Block{}, btcsource.ErrChainChanged
	}
	return block, nil
}

func (s *Source) IssuanceEnabled(ctx context.Context, tx *sql.Tx) (bool, error) {
	return s.issuanceEnabled(ctx, tx)
}

func (s *Source) OfferIssuanceEnabled(ctx context.Context) (bool, error) {
	return s.issuanceEnabled(ctx, s.store.db)
}

func (s *Source) issuanceEnabled(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT (settings->>'issuance_enabled')::boolean
   FROM huetix_coss.preferences WHERE scope=$1 AND section=$2`, scope, s.name).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return allowed, err
}

type Check struct {
	Revision *int64    `json:"revision"`
	Target   string    `json:"target"`
	Endpoint *Endpoint `json:"endpoint"`
}

func (s *Store) Check(ctx context.Context, network string, req Check) (uint64, error) {
	source := s.Source(network)
	if source == nil || req.Revision == nil || *req.Revision < 0 ||
		req.Target != "primary" && req.Target != "reserve" || req.Endpoint != nil && !validEndpoint(req.Endpoint) {
		return 0, networksettings.ErrInvalid
	}
	select {
	case source.probe <- struct{}{}:
		defer func() { <-source.probe }()
	default:
		return 0, networksettings.ErrUnavailable
	}
	// Position replaces the public reader's header window. Keep a manual
	// probe out of the scanner's Position → block → recheck sequence.
	ctx, cancel := context.WithTimeout(ctx, 24*time.Second)
	defer cancel()
	if !source.lock(ctx) {
		return 0, networksettings.ErrUnavailable
	}
	defer source.unlock()
	config, _, rev, err := s.load(ctx, network)
	if err != nil {
		return 0, err
	}
	if rev != *req.Revision {
		return 0, networksettings.ErrConflict
	}
	target := req.Endpoint
	if target == nil {
		target = config.Primary
		if req.Target == "reserve" {
			target = config.Reserve
		}
	}
	probe := source.Source
	if target != nil {
		client, err := source.client(target)
		if err != nil {
			return 0, err
		}
		defer client.CloseIdleConnections()
		probe = verifiedSource{network: source.network, provider: client, witness: source.Source}
	} else if req.Target == "reserve" {
		return 0, networksettings.ErrInvalid
	}
	pos, err := probe.Position(ctx)
	if err != nil {
		return 0, networksettings.ErrUnavailable
	}
	block, err := probe.ReadBlock(ctx, pos.TipHeight)
	if err != nil || block.Network != source.network || block.Height != pos.TipHeight || block.Hash != pos.TipHash {
		return 0, networksettings.ErrUnavailable
	}
	if _, _, rev, err := s.load(ctx, network); err != nil || rev != *req.Revision {
		return 0, networksettings.ErrConflict
	}
	return pos.TipHeight, nil
}
