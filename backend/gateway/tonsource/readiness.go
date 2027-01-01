package tonsource

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
)

// SupportsOwnerAfterState governs new native issuance, not settlement.
func (t Transaction) SupportsOwnerAfterState() bool {
	if !t.finalized || !t.Account.valid {
		return false
	}
	switch t.EndStatus {
	case "active":
		return standardWallets()[t.AfterCodeHash]
	case "uninit":
		return t.AfterCodeHash == [32]byte{}
	default:
		return false
	}
}

// A successful TON Center v2 response has ok:true and no provider
// error. An explicit null error remains compatible with existing wrappers.
type v2Status struct {
	OK    *bool           `json:"ok"`
	Error json.RawMessage `json:"error"`
}

func (s v2Status) requireSuccess() error {
	switch {
	case s.OK == nil:
		return ErrWire
	case !*s.OK:
		return ErrUnavailable
	case len(s.Error) != 0 && !null(s.Error):
		return ErrWire
	default:
		return nil
	}
}

type v2BlockWire struct {
	Type      *string `json:"@type"`
	Workchain *int32
	Shard     *string
	Seqno     *uint32
	RootHash  *string `json:"root_hash"`
	FileHash  *string `json:"file_hash"`
}
type v2LastWire struct {
	Type     *string `json:"@type"`
	LT, Hash *string
}
type v2AccountWire struct {
	Type              *string `json:"@type"`
	State, Code, Data *string
	FrozenHash        *string `json:"frozen_hash"`
	Suspended         *bool
	Balance           json.RawMessage
	Last              *v2LastWire  `json:"last_transaction_id"`
	Block             *v2BlockWire `json:"block_id"`
}

func strIs(p *string, value string) bool { return p != nil && *p == value }

func checkV2Block(block *v2BlockWire, b Boundary) error {
	if block == nil || !strIs(block.Type, "ton.blockIdExt") || block.Workchain == nil || block.Shard == nil ||
		block.Seqno == nil || block.RootHash == nil || block.FileHash == nil {
		return ErrWire
	}
	root, e := ParseHash(*block.RootHash)
	if e != nil {
		return e
	}
	file, e := ParseHash(*block.FileHash)
	if e != nil || file == [32]byte{} {
		return ErrWire
	}
	// v2 uses signed int64 decimal; v3 uses hex.
	if *block.Workchain != -1 || *block.Shard != "-9223372036854775808" ||
		*block.Seqno != b.MCSeqno || root != b.RootHash || b.RootHash == [32]byte{} ||
		b.FileHash != [32]byte{} && file != b.FileHash {
		return ErrUnfinalized
	}
	return nil
}
func parseV2Last(last *v2LastWire) (Cursor, error) {
	if last == nil || !strIs(last.Type, "internal.transactionId") {
		return Cursor{}, ErrWire
	}
	return cursorWire(last.LT, last.Hash)
}
func (c *Client) readAccountV2(ctx context.Context, a Address, b Boundary) (*v2AccountWire, Cursor, error) {
	if !c.authorized(a, b) {
		return nil, Cursor{}, ErrConfig
	}
	if b.RootHash == [32]byte{} {
		return nil, Cursor{}, ErrWire
	}
	q := url.Values{"address": {a.Raw()}, "seqno": {strconv.FormatUint(uint64(b.MCSeqno), 10)}}
	var r struct {
		v2Status
		Result *v2AccountWire
	}
	if e := c.getPath(ctx, "/api/v2/getAddressInformation", q, &r); e != nil {
		return nil, Cursor{}, e
	}
	if e := r.requireSuccess(); e != nil {
		return nil, Cursor{}, e
	}
	if r.Result == nil || !strIs(r.Result.Type, "raw.fullAccountState") || r.Result.State == nil {
		return nil, Cursor{}, ErrWire
	}
	if e := checkV2Block(r.Result.Block, b); e != nil {
		return nil, Cursor{}, e
	}
	last, e := parseV2Last(r.Result.Last)
	if e != nil {
		return nil, Cursor{}, e
	}
	return r.Result, last, nil
}

// VerifyUninitialized complements a healthy empty v3 native history by
// requiring explicit zero-history undeployed account state at the very same
// v3 masterchain id. The trusted provider handles its account-state proof.
func (c *Client) VerifyUninitialized(ctx context.Context, a Address, b Boundary) (bool, error) {
	v, prev, e := c.readAccountV2(ctx, a, b)
	if e != nil {
		return false, e
	}
	switch *v.State {
	case "active", "frozen":
		return false, nil
	case "uninitialized":
	default:
		return false, ErrWire
	}
	if v.Code == nil || v.Data == nil || v.FrozenHash == nil || len(v.Balance) == 0 {
		return false, ErrWire
	}
	// Missing accounts have negative internal Balance, normalized to numeric
	// zero by the official v2 frontend; usual balance is a decimal string.
	zero := string(v.Balance) == "0" || string(v.Balance) == `"0"`
	return zero && prev.Empty() && strIs(v.Code, "") && strIs(v.Data, "") && strIs(v.FrozenHash, "") &&
		(v.Suspended == nil || !*v.Suspended), nil
}
