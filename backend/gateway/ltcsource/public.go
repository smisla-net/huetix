package ltcsource

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

type publicPair uint8

const (
	spaceCypher publicPair = iota
	spaceRPCNode
	ccNodesRPCNode
)

// PublicLitecoin trusts two independent HTTPS services for the choice of
// active mainnet chain. It verifies header links and canonical transaction
// commitments locally. This is not a consensus or MWEB validator.
//
// One Rail calls Position at the start of every step, including same-tip
// steps. HashAt and ReadBlock consume only that bounded observation. An
// error invalidates it; no last-known-good fallback can renew checked_at.
type PublicLitecoin struct {
	transport publicTransport
	serial    chan struct{}
	pair      publicPair
	genesis   bool
	until     time.Time
	tip       uint64
	headers   map[uint64]publicHeader
}

var (
	ErrPublicTipHeight = fmt.Errorf("%w: public tip heights differ", ErrChainChanged)
	ErrPublicTipHash   = fmt.Errorf("%w: public tip hashes differ", ErrChainChanged)
)

type publicHeader struct{ hash, parent string }

func NewPublicLitecoin() *PublicLitecoin {
	return &PublicLitecoin{transport: newPublicTransport(), serial: make(chan struct{}, 1), pair: spaceCypher}
}

func (s *PublicLitecoin) CloseIdleConnections() {
	if s != nil && s.transport.client != nil {
		s.transport.client.CloseIdleConnections()
	}
}

func (s *PublicLitecoin) begin(parent context.Context) (context.Context, func(), error) {
	if s == nil || s.transport.client == nil || s.serial == nil || parent == nil {
		return nil, nil, ErrConfig
	}
	ctx, cancel := context.WithTimeout(parent, 75*time.Second)
	select {
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	case s.serial <- struct{}{}:
		return ctx, func() { <-s.serial; cancel() }, nil
	}
}

func (s *PublicLitecoin) reset() {
	s.headers = nil
	s.tip = 0
	s.until = time.Time{}
}

func (s *PublicLitecoin) valid(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(s.until) || s.headers == nil {
		return ErrUnavailable
	}
	return nil
}

func (s *PublicLitecoin) Position(parent context.Context) (pos btcsource.Position, err error) {
	ctx, done, e := s.begin(parent)
	if e != nil {
		return pos, e
	}
	defer done()
	s.reset()
	if !s.genesis {
		a, e := s.explorerHash(ctx, 0)
		if e != nil {
			return pos, e
		}
		b, e := s.anchorHash(ctx, 0)
		if e != nil {
			return pos, e
		}
		if a != LitecoinGenesis || b != LitecoinGenesis {
			return pos, ErrWrongChain
		}
		s.genesis = true
	}
	height, hash, e := s.anchorTip(ctx)
	if e != nil {
		return pos, e
	}
	if height <= mainnetMWEB || height > maxHeight || hash == LitecoinGenesis {
		return pos, ErrInvalid
	}
	until := time.Now().Add(85 * time.Second)
	page, e := s.page(ctx, height, hash, true)
	if e != nil {
		return pos, e
	}
	if ctx.Err() != nil {
		return pos, ctx.Err()
	}
	s.tip, s.headers, s.until = height, page, until
	return btcsource.Position{Network: NetworkLitecoin, TipHash: hash, TipHeight: height, HeaderHeight: height}, nil
}

func (s *PublicLitecoin) HashAt(parent context.Context, height uint64) (hash string, err error) {
	ctx, done, e := s.begin(parent)
	if e != nil {
		return "", e
	}
	defer done()
	defer func() {
		if err != nil {
			s.reset()
		}
	}()
	if err = s.valid(ctx); err != nil {
		return "", err
	}
	if height == 0 {
		return LitecoinGenesis, nil
	}
	h, e := s.header(ctx, height)
	if e != nil {
		return "", e
	}
	if e = s.recheck(ctx, height, h.hash); e != nil {
		return "", e
	}
	return h.hash, nil
}

func (s *PublicLitecoin) ReadBlock(parent context.Context, height uint64) (block btcsource.Block, err error) {
	ctx, done, e := s.begin(parent)
	if e != nil {
		return block, e
	}
	defer done()
	defer func() {
		if err != nil {
			s.reset()
		}
	}()
	if err = s.valid(ctx); err != nil {
		return block, err
	}
	h, e := s.header(ctx, height)
	if e != nil {
		return block, e
	}
	b, e := s.fetchPublicBlock(ctx, height, h)
	if e != nil {
		return block, e
	}
	if e = s.recheck(ctx, height, h.hash); e != nil {
		return block, e
	}
	return b, nil
}

func (s *PublicLitecoin) fetchPublicBlock(ctx context.Context, height uint64, h publicHeader) (btcsource.Block, error) {
	if s.pair == ccNodesRPCNode {
		raw, err := s.readRPCNode(ctx, fullBlock, []any{h.hash, 2})
		if err != nil {
			return btcsource.Block{}, err
		}
		return decodePublicCoreBlock(ctx, raw, height, h.hash, h.parent)
	}
	raw, err := s.transport.get(ctx, space, "/block/"+h.hash+"/raw", rawLimit)
	if err != nil {
		return btcsource.Block{}, err
	}
	return decodePublicBlock(ctx, raw, height, h.hash, h.parent)
}

func (s *PublicLitecoin) recheck(ctx context.Context, height uint64, want string) error {
	got, e := s.explorerHash(ctx, height)
	if e != nil {
		return e
	}
	if got != want {
		return ErrChainChanged
	}
	return s.valid(ctx)
}

func (s *PublicLitecoin) explorerHash(ctx context.Context, height uint64) (string, error) {
	if s.pair == ccNodesRPCNode {
		_, hash, err := s.ccBlock(ctx, height)
		return hash, err
	}
	b, e := s.transport.get(ctx, space, "/block-height/"+strconv.FormatUint(height, 10), 66)
	if e != nil {
		return "", e
	}
	hash := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if !validHash(hash) {
		return "", ErrInvalid
	}
	return hash, nil
}

// Never treat the summary's optional previous_hash as authenticated.
// Parent hashes come exclusively from recomputing the 80-byte headers.
func (s *PublicLitecoin) cypherBlock(ctx context.Context, at uint64, tip bool) (uint64, string, error) {
	path := ""
	if !tip {
		path = "/blocks/" + strconv.FormatUint(at, 10) + "?limit=1"
	}
	b, e := s.transport.get(ctx, cypher, path, headerLimit)
	if e != nil {
		return 0, "", e
	}
	obj, ok := readObject(b, 64)
	height, hOK := readUint32(obj["height"])
	hash := readString(obj["hash"])
	if !ok || !hOK || !validHash(hash) || (!tip && uint64(height) != at) {
		return 0, "", ErrInvalid
	}
	if tip && readString(obj["name"]) != "LTC.main" {
		return 0, "", ErrWrongChain
	}
	return uint64(height), hash, nil
}

// Older gaps use a second independently attested window instead of
// assuming the unobserved gap is a proven chain. The SQL rail advances
// one linked block per step and withholds book/issue until the fresh tip.
func (s *PublicLitecoin) header(ctx context.Context, height uint64) (publicHeader, error) {
	if height <= mainnetMWEB || height > s.tip {
		return publicHeader{}, ErrInvalid
	}
	if h, ok := s.headers[height]; ok {
		return h, nil
	}
	if len(s.headers) > 10 {
		return publicHeader{}, ErrInvalid
	}
	high := min(height+8, s.tip-1)
	if s.pair == ccNodesRPCNode {
		// This explorer returns one header at the requested height. Require a
		// matching RPC hash for every historical header outside the tip.
		high = height
	}
	hash, e := s.anchorHash(ctx, high)
	if e != nil {
		return publicHeader{}, e
	}
	page, e := s.page(ctx, high, hash, false)
	if e != nil {
		return publicHeader{}, e
	}
	for n, h := range page {
		if existing, ok := s.headers[n]; ok && existing != h {
			return publicHeader{}, ErrChainChanged
		}
		s.headers[n] = h
	}
	for n, h := range page {
		if next, ok := s.headers[n+1]; ok && next.parent != h.hash {
			return publicHeader{}, ErrChainChanged
		}
	}
	h, ok := s.headers[height]
	if !ok {
		return publicHeader{}, ErrInvalid
	}
	return h, s.valid(ctx)
}

func (s *PublicLitecoin) page(ctx context.Context, top uint64, expected string, tip bool) (map[uint64]publicHeader, error) {
	if s.pair == ccNodesRPCNode {
		if tip {
			if err := s.ccTip(ctx, top, expected); err != nil {
				return nil, err
			}
		}
		raw, _, err := s.ccBlock(ctx, top)
		if err != nil {
			return nil, err
		}
		return verifiedHeaders([]json.RawMessage{raw}, top, expected, tip)
	}
	path := "/blocks"
	if !tip {
		path += "/" + strconv.FormatUint(top, 10)
	}
	body, e := s.transport.get(ctx, space, path, headerLimit)
	if e != nil {
		return nil, e
	}
	rows, ok := readArray(body, 10)
	if !ok || len(rows) == 0 {
		return nil, ErrInvalid
	}
	return verifiedHeaders(rows, top, expected, tip)
}

func verifiedHeaders(rows []json.RawMessage, top uint64, expected string, tip bool) (map[uint64]publicHeader, error) {
	page := make(map[uint64]publicHeader, len(rows))
	for i, row := range rows {
		n := top - uint64(i)
		fields, ok := readObject(row, 32)
		height, heightOK := readUint32(fields["height"])
		bits, bitsOK := readUint32(fields["bits"])
		hash, prev := readString(fields["id"]), readString(fields["previousblockhash"])
		if !ok || !heightOK || !bitsOK || !validHash(hash) || !validHash(prev) || prev == hash {
			return nil, ErrInvalid
		}
		if uint64(height) != n || hash != expected {
			if i == 0 && tip {
				if uint64(height) != n {
					return nil, ErrPublicTipHeight
				}
				return nil, ErrPublicTipHash
			}
			return nil, ErrChainChanged
		}
		core := map[string]json.RawMessage{
			"time": fields["timestamp"], "version": fields["version"], "nonce": fields["nonce"],
			"merkleroot": fields["merkle_root"], "bits": json.RawMessage(fmt.Sprintf("\"%08x\"", bits)),
		}
		header, ok := parseHeader(core, prev)
		if !ok || header.BlockHash().String() != hash {
			return nil, ErrInvalid
		}
		page[n] = publicHeader{hash, prev}
		expected = prev
	}
	return page, nil
}
