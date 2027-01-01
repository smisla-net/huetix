package ltcsource

import (
	"context"
	"encoding/json"
	"strconv"
)

// NewPublicLitecoinArchive binds the installed scanner to two fixed operators.
// ccnodes attests the active headers and RpcNode serves the full Core blocks.
// No other pair can replace either operator during a scan.
func NewPublicLitecoinArchive() *PublicLitecoin {
	s := NewPublicLitecoin()
	s.pair = ccNodesRPCNode
	return s
}

func (s *PublicLitecoin) ccTip(ctx context.Context, height uint64, expected string) error {
	raw, err := s.transport.get(ctx, ccNodes, "/blocks/tip", headerLimit)
	if err != nil {
		return err
	}
	obj, ok := readObject(raw, 16)
	n, heightOK := readUint32(obj["height"])
	hash := readString(obj["hash"])
	synced, syncOK := readBool(obj["synced"])
	if !ok || !heightOK || !syncOK || !validHash(hash) {
		return ErrInvalid
	}
	if !synced {
		return ErrUnavailable
	}
	if uint64(n) != height {
		return ErrPublicTipHeight
	}
	if hash != expected {
		return ErrPublicTipHash
	}
	return nil
}

// Use the height index for rechecks. A lookup by hash could still succeed
// after that block has left the active chain.
func (s *PublicLitecoin) ccBlock(ctx context.Context, height uint64) (json.RawMessage, string, error) {
	body, err := s.transport.get(ctx, ccNodes, "/block/height/"+strconv.FormatUint(height, 10), headerLimit)
	if err != nil {
		return nil, "", err
	}
	obj, ok := readObject(body, 32)
	n, heightOK := readUint32(obj["height"])
	hash := readString(obj["id"])
	if !ok || !heightOK || uint64(n) != height || !validHash(hash) {
		return nil, "", ErrInvalid
	}
	return body, hash, nil
}
