package ltcsource

import (
	"context"
	"encoding/json"
)

const publicRPCID = "huetix-ltc"

// NewPublicLitecoinRPCNode pairs Litecoin Space blocks with an independent
// mainnet chain view from the public RPCNode endpoint.
func NewPublicLitecoinRPCNode() *PublicLitecoin {
	s := NewPublicLitecoin()
	s.pair = spaceRPCNode
	return s
}

func (s *PublicLitecoin) anchorTip(ctx context.Context) (uint64, string, error) {
	if s.pair == spaceCypher {
		return s.cypherBlock(ctx, 0, true)
	}
	result, err := s.readRPCNode(ctx, chainInfo, []any{})
	if err != nil {
		return 0, "", err
	}
	position, err := parsePosition(result, chainProfile{NetworkLitecoin, "main", LitecoinGenesis})
	if err != nil {
		return 0, "", err
	}
	if position.InitialDownload || position.HeaderHeight != position.TipHeight {
		return 0, "", ErrUnavailable
	}
	return position.TipHeight, position.TipHash, nil
}

func (s *PublicLitecoin) anchorHash(ctx context.Context, height uint64) (string, error) {
	if s.pair == spaceCypher {
		_, hash, err := s.cypherBlock(ctx, height, false)
		return hash, err
	}
	result, err := s.readRPCNode(ctx, blockHash, []any{height})
	if err != nil {
		return "", err
	}
	hash := readString(result)
	if !validHash(hash) || height != 0 && hash == LitecoinGenesis {
		return "", ErrInvalid
	}
	return hash, nil
}

func (s *PublicLitecoin) readRPCNode(ctx context.Context, method command, params []any) (json.RawMessage, error) {
	request, err := json.Marshal(struct {
		Version string  `json:"jsonrpc"`
		ID      string  `json:"id"`
		Method  command `json:"method"`
		Params  []any   `json:"params"`
	}{"1.0", publicRPCID, method, params})
	if err != nil {
		return nil, ErrConfig
	}
	limit := int64(headerLimit)
	switch method {
	case chainInfo, blockHash:
	case fullBlock:
		limit = maxResponse
	default:
		return nil, ErrConfig
	}
	body, err := s.transport.postRPCNode(ctx, request, limit)
	if err != nil {
		return nil, err
	}
	env, ok := readObject(body, 3)
	result := env["result"]
	if !ok || len(env) != 3 || readString(env["id"]) != publicRPCID || string(env["error"]) != "null" ||
		len(result) == 0 || string(result) == "null" {
		return nil, ErrInvalid
	}
	return result, nil
}
