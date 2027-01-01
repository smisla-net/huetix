package ethnative

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

type Disposition string

const (
	Verified    Disposition = "verified"
	Unsupported Disposition = "unsupported"
	Reverted    Disposition = "reverted"
)
const Profile = "ethereum-mainnet-native-plain-v1"

// Event describes one top-level transaction; only Verified can settle. The
// durable identity is chain 1 + TxHash + native domain, not an ERC-20 ordinal.
// Unsupported and Reverted observations have no payment effect.
type Event struct {
	TxHash, BlockHash, From, To, Raw string
	Height, Time, TxIndex            int64
	Type, GasLimit, GasUsed          int64
	Disposition                      Disposition
	Reason                           string
}
type Range struct {
	End    ethsource.Header
	Events []Event
}
type block struct {
	Number, Hash, ParentHash, Timestamp, GasUsed string
	Transactions                                 []transaction
}
type transaction struct {
	Hash, BlockHash, BlockNumber, TransactionIndex string
	To                                             json.RawMessage
	From, Value, Input, Type, Gas                  string
	ChainID, V, YParity                            json.RawMessage
	AccessList, AuthorizationList                  json.RawMessage
}
type receipt struct {
	TransactionHash, BlockHash, BlockNumber, TransactionIndex, From, To, Status, GasUsed string
	Logs                                                                                 []json.RawMessage
}

func hash(s string) (string, bool) {
	s, ok := hexFixed(s, 32)
	return s, ok && s != "0x"+strings.Repeat("0", 64)
}
func hexFixed(s string, n int) (string, bool) {
	if len(s) != 2+2*n || s[:2] != "0x" {
		return "", false
	}
	if _, e := hex.DecodeString(s[2:]); e != nil {
		return "", false
	}
	return strings.ToLower(s), true
}
func hexdigits(s string) bool {
	for i := range len(s) {
		b := s[i]
		if !('0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F') {
			return false
		}
	}
	return true
}
func quantity(s string) (int64, bool) {
	if !hexQty(s, 16) {
		return 0, false
	}
	v, e := strconv.ParseUint(s[2:], 16, 63)
	return int64(v), e == nil
}
func hexQty(s string, capDigits int) bool {
	return len(s) >= 3 && len(s) <= 2+capDigits && s[:2] == "0x" && (len(s) == 3 || s[2] != '0') && hexdigits(s[2:])
}
func int256(s string) (string, bool) {
	if !hexQty(s, 64) {
		return "", false
	}
	v, ok := new(big.Int).SetString(s[2:], 16)
	if !ok {
		return "", false
	}
	return v.String(), true
}
func numeric(s int64) string { return "0x" + strconv.FormatInt(s, 16) }
func ordinaryAddress(s string) (string, bool) {
	addr, ok := hexFixed(s, 20)
	if !ok || strings.HasPrefix(addr, "0x"+strings.Repeat("0", 36)) {
		return "", false
	}
	switch addr {
	case ethsource.USDT, ethsource.USDC, "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2",
		"0xfffffffffffffffffffffffffffffffffffffffe", "0x000f3df6d732807ef1319fb7b8bb8522d0beac02",
		"0x0000f90827f1c53a10cb7a02335b175320002935", "0x00000961ef480eb55e80d19ad83579a64c007002",
		"0x0000bbddc7ce488642fb579f8b00f3a590007251":
		return "", false
	}
	return addr, true
}

// Scan consumes (anchor.Height,to] against one pinned chain-1 finalized
// observation. The caller owns durable watch membership, idempotent candidate
// handling and advancing all represented scopes atomically. On any error the
// whole Range is zero; no partial block/receipt set constitutes coverage.
func (c *Client) Scan(ctx context.Context, final, anchor ethsource.Header, to int64, recipients []string) (Range, error) {
	return c.scanRange(ctx, final, anchor, to, recipients, false)
}

// DelegatedDiscovery is coverage for discovery, not for settlement. The caller
// must persist every Candidate atomically with the dedicated discovery cursor.
// Candidates have no receipt or trace proof and must not settle directly.
type DelegatedDiscovery struct {
	End         ethsource.Header
	Candidates  []Event
	Unsupported []Event
}

// DiscoverDelegated reads full finalized blocks with the same canonical range
// checks as the ordinary reader, but performs no receipt, trace or getCode
// requests. Reverted or unproved candidates are handled by a separate durable
// proof worker, not by blocking the ordinary ETH or token cursors.
func (c *Client) DiscoverDelegated(ctx context.Context, final, anchor ethsource.Header, to int64, recipients []string) (DelegatedDiscovery, error) {
	r, err := c.scanRange(ctx, final, anchor, to, recipients, true)
	if err != nil {
		return DelegatedDiscovery{}, err
	}
	d := DelegatedDiscovery{End: r.End}
	for _, ev := range r.Events {
		switch ev.Disposition {
		case "":
			d.Candidates = append(d.Candidates, ev)
		case Unsupported:
			d.Unsupported = append(d.Unsupported, ev)
		default:
			return DelegatedDiscovery{}, evidence("unexpected delegated discovery disposition")
		}
	}
	return d, nil
}

func (c *Client) scanRange(ctx context.Context, final, anchor ethsource.Header, to int64, recipients []string, delegated bool) (Range, error) {
	if anchor.Height < 0 || anchor.Height >= to || to-anchor.Height > MaxBatch || to > final.Height ||
		anchor.Time <= 0 || final.Time <= anchor.Time || len(recipients) == 0 || len(recipients) > MaxRecipients {
		return Range{}, ethsource.ErrInvalid
	}
	if h, ok := hash(anchor.Hash); !ok || h != anchor.Hash {
		return Range{}, ethsource.ErrInvalid
	}
	watch := map[string]bool{}
	for _, recipient := range recipients {
		a, ok := ordinaryAddress(recipient)
		if !ok || (delegated && (a != recipient || watch[a])) {
			return Range{}, ethsource.ErrInvalid
		}
		watch[a] = true
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e := c.checkPin(ctx, final); e != nil {
		return Range{}, e
	}
	h, e := c.Header(ctx, anchor.Height)
	if e != nil {
		return Range{}, e
	}
	if h != anchor {
		return Range{}, evidence("saved anchor disagrees")
	}
	end := anchor
	events := make([]Event, 0)
	txHashes := map[string]bool{}
	for end.Height < to {
		count := int(min(int64(c.batch), to-end.Height))
		calls := make([]call, count)
		for i := range calls {
			calls[i] = rpc(i+1, "eth_getBlockByNumber", numeric(end.Height+1+int64(i)), true)
		}
		bodyCap := min(maxBatchBody, count*maxBlockBody)
		raws, e := c.request(ctx, calls, bodyCap)
		if e != nil {
			return Range{}, e
		}
		for _, raw := range raws {
			if len(raw) > maxBlockBody {
				return Range{}, ethsource.ErrRangeLimit
			}
			var b block
			if json.Unmarshal(raw, &b) != nil || b.Transactions == nil {
				return Range{}, evidence("missing full block")
			}
			// A full-block reply can disprove its own empty-array claim.
			// The trusted provider still owns completeness below known limits;
			// this check does not pretend to detect arbitrary trailing omission.
			gas, haveGas := quantity(b.GasUsed)
			if !haveGas || (gas == 0) != (len(b.Transactions) == 0) {
				return Range{}, evidence("transaction array contradicts block gas")
			}
			if len(b.Transactions) >= maxBlockTx {
				return Range{}, ethsource.ErrRangeLimit
			}
			h, e := b.header(end, final)
			if e != nil {
				return Range{}, e
			}
			for i, t := range b.Transactions {
				id, e := t.identity(h, int64(i))
				if e != nil {
					return Range{}, e
				}
				if txHashes[id] {
					return Range{}, evidence("duplicate transaction")
				}
				txHashes[id] = true
				if t.To == nil {
					return Range{}, evidence("missing transaction recipient")
				}
				if bytes.Equal(t.To, []byte("null")) {
					continue
				} // signed contract creation
				var addr string
				if json.Unmarshal(t.To, &addr) != nil {
					return Range{}, evidence("malformed transaction recipient")
				}
				addr, ok := hexFixed(addr, 20)
				if !ok {
					return Range{}, evidence("malformed transaction recipient")
				}
				if !watch[addr] {
					continue
				}
				var ev Event
				var include bool
				if delegated {
					ev, include, e = t.delegatedCandidate(h, addr, int64(i))
				} else {
					ev, include, e = t.candidate(h, id, addr, int64(i))
				}
				if e != nil {
					return Range{}, e
				}
				if !include {
					continue
				}
				if !delegated && ev.Disposition == "" {
					if e = c.verifyReceipt(ctx, &ev); e != nil {
						return Range{}, e
					}
				}
				events = append(events, ev)
			}
			end = h
		}
	}
	// Cross-check the closed range's last hash with a normal numeric
	// header even on an empty/negative set; the final pin might be farther.
	if end != final {
		h, e := c.Header(ctx, end.Height)
		if e != nil {
			return Range{}, e
		}
		if h != end {
			return Range{}, evidence("range end disagrees")
		}
	}
	return Range{end, events}, nil
}
func (b block) header(prev, final ethsource.Header) (ethsource.Header, error) {
	h, hok := quantity(b.Number)
	hashVal, bok := hash(b.Hash)
	parent, pok := hash(b.ParentHash)
	t, tok := quantity(b.Timestamp)
	if !hok || !bok || !pok || !tok || h != prev.Height+1 || parent != prev.Hash || t <= prev.Time || t > final.Time || h < final.Height && t == final.Time {
		return ethsource.Header{}, evidence("full block continuity")
	}
	here := ethsource.Header{Height: h, Hash: hashVal, Time: t}
	if h == final.Height && here != final {
		return ethsource.Header{}, evidence("full block disagrees with finalized pin")
	}
	return here, nil
}
func (t transaction) identity(h ethsource.Header, idx int64) (string, error) {
	id, ok := hash(t.Hash)
	b, bok := hash(t.BlockHash)
	n, nok := quantity(t.BlockNumber)
	i, iok := quantity(t.TransactionIndex)
	if !ok || !bok || !nok || !iok || b != h.Hash || n != h.Height || i != idx {
		return "", evidence("transaction inclusion or order")
	}
	return id, nil
}
func optionalQuantity(raw json.RawMessage) (int64, bool, error) {
	if raw == nil {
		return 0, false, nil
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0, false, evidence("transaction chain or parity type")
	}
	n, ok := quantity(s)
	if !ok {
		return 0, false, evidence("transaction chain or parity quantity")
	}
	return n, true, nil
}
func emptyList(raw json.RawMessage, required bool) (bool, error) {
	if raw == nil && !required {
		return true, nil
	}
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return false, evidence("access or authorization list shape")
	}
	return len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0, nil
}
func (t transaction) candidate(h ethsource.Header, id, addr string, idx int64) (Event, bool, error) {
	return t.directCandidate(h, id, addr, idx, false)
}

// directCandidate enforces the common chain-bound transaction shape. The
// delegated lane may accept an execution budget larger than 21,000 only after
// the same binding, input, access and authorization checks have all passed.
func (t transaction) directCandidate(h ethsource.Header, id, addr string, idx int64, delegated bool) (Event, bool, error) {
	raw, ok := int256(t.Value)
	if !ok {
		return Event{}, false, evidence("transaction value")
	}
	if raw == "0" {
		return Event{}, false, nil
	}
	from, ok := hexFixed(t.From, 20)
	if !ok {
		return Event{}, false, evidence("transaction sender")
	}
	ev := Event{TxHash: id, BlockHash: h.Hash, Height: h.Height, Time: h.Time, TxIndex: idx, From: from, To: addr, Raw: raw}
	bad := func(reason string) (Event, bool, error) {
		ev.Disposition = Unsupported
		ev.Reason = reason
		return ev, true, nil
	}
	if from == addr {
		return bad("self_transfer")
	}
	if _, ok := ordinaryAddress(from); !ok {
		return bad("reserved_sender")
	}
	if len(t.Input) < 2 || t.Input[:2] != "0x" || len(t.Input)%2 != 0 || !hexdigits(t.Input[2:]) {
		return Event{}, false, evidence("transaction input")
	}
	if t.Input != "0x" {
		return bad("nonempty_input")
	}
	kind, ok := quantity(t.Type)
	// An absent/unknown type has no compatible binding evidence. A supplied
	// malformed quantity is inconsistent wire evidence, not known unsupported.
	if t.Type == "" {
		return bad("missing_type")
	}
	if !ok || kind > 0x7f {
		return Event{}, false, evidence("transaction type")
	}
	ev.Type = kind
	if kind > 2 {
		return bad("unsupported_type")
	}
	gas, ok := quantity(t.Gas)
	if !ok {
		return Event{}, false, evidence("transaction gas limit")
	}
	ev.GasLimit = gas
	if !delegated && gas != 21000 {
		return bad("nonordinary_gas_limit")
	}
	if delegated && (gas < 21000 || gas > maxDelegatedDirectGas) {
		return bad("delegated_gas_limit")
	}
	access, e := emptyList(t.AccessList, kind != 0)
	if e != nil {
		return Event{}, false, e
	}
	if !access {
		return bad("nonempty_access_list")
	}
	authorization, e := emptyList(t.AuthorizationList, false)
	if e != nil {
		return Event{}, false, e
	}
	if !authorization {
		return bad("nonempty_authorization_list")
	}
	chain, hasChain, e := optionalQuantity(t.ChainID)
	if e != nil {
		return Event{}, false, e
	}
	if hasChain && chain != 1 {
		return Event{}, false, evidence("wrong signed chain")
	}
	v, hasV, e := optionalQuantity(t.V)
	if e != nil {
		return Event{}, false, e
	}
	parity, hasParity, e := optionalQuantity(t.YParity)
	if e != nil {
		return Event{}, false, e
	}
	if hasParity && parity > 1 {
		return Event{}, false, evidence("invalid signature parity")
	}
	if kind == 0 {
		if hasV {
			if v == 27 || v == 28 {
				return bad("unprotected_legacy")
			}
			if v != 37 && v != 38 {
				return Event{}, false, evidence("legacy signature chain")
			}
			if hasParity && parity != v-37 {
				return Event{}, false, evidence("legacy signature parity")
			}
		} else if delegated || !hasChain {
			return bad("missing_chain_binding")
		}
	} else {
		if !hasChain {
			return bad("missing_chain_binding")
		}
		if !hasV && !hasParity {
			return bad("missing_signature_parity")
		}
		if hasV && (v > 1 || hasParity && v != parity) {
			return Event{}, false, evidence("typed signature parity")
		}
	}
	return ev, true, nil
}
func (c *Client) verifyReceipt(ctx context.Context, ev *Event) error {
	raws, e := c.request(ctx, []call{rpc(1, "eth_getTransactionReceipt", ev.TxHash)}, maxReceiptBody)
	if e != nil {
		return e
	}
	var r receipt
	if json.Unmarshal(raws[0], &r) != nil || r.Logs == nil {
		return evidence("receipt missing logs array")
	}
	tx, ok := hash(r.TransactionHash)
	b, bok := hash(r.BlockHash)
	n, nok := quantity(r.BlockNumber)
	i, iok := quantity(r.TransactionIndex)
	from, fok := hexFixed(r.From, 20)
	to, tok := hexFixed(r.To, 20)
	gas, gok := quantity(r.GasUsed)
	if !ok || !bok || !nok || !iok || !fok || !tok || !gok || gas <= 0 || gas > ev.GasLimit || tx != ev.TxHash || b != ev.BlockHash || n != ev.Height || i != ev.TxIndex || from != ev.From || to != ev.To {
		return evidence("receipt transaction or inclusion mismatch")
	}
	ev.GasUsed = gas
	switch r.Status {
	case "0x0":
		if len(r.Logs) != 0 {
			return evidence("failed receipt contains logs")
		}
		ev.Disposition = Reverted
		ev.Reason = "failed_receipt"
	case "0x1":
		if gas != 21000 || len(r.Logs) != 0 {
			ev.Disposition = Unsupported
			ev.Reason = "nonordinary_receipt"
			return nil
		}
		ev.Disposition = Verified
	default:
		return evidence("missing or invalid execution status")
	}
	return nil
}
