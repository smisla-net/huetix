package ethsource

import (
	"context"
	"encoding/json"
	"math/big"
	"sort"
	"strings"
	"time"
)

type wireLog struct {
	Address, Data, TransactionHash, BlockHash, BlockNumber, TransactionIndex, LogIndex string
	Topics                                                                             []string
	Removed                                                                            json.RawMessage
}
type wireReceipt struct {
	TransactionHash, BlockHash, BlockNumber, TransactionIndex, Status string
	Logs                                                              []wireLog
}
type identity struct {
	tx, block             string
	height, txidx, logidx int64
}

func (l wireLog) identity() (identity, error) {
	tx, t := fixed(l.TransactionHash, 32)
	b, bok := fixed(l.BlockHash, 32)
	h, hk := quantity(l.BlockNumber)
	i, ik := quantity(l.TransactionIndex)
	j, jk := quantity(l.LogIndex)
	if !t || !nonzero(tx) || !bok || !nonzero(b) || !hk || !ik || !jk || len(l.Removed) > 0 && string(l.Removed) != "false" {
		return identity{}, ErrEvidence
	}
	return identity{tx, b, h, i, j}, nil
}

type transfer struct {
	identity
	contract, from, to, raw string
}

func topicAddr(s string) (string, bool) {
	s, ok := fixed(s, 32)
	if !ok || s[2:26] != strings.Repeat("0", 24) {
		return "", false
	}
	return "0x" + s[26:], true
}
func (l wireLog) transfer() (transfer, error) {
	id, e := l.identity()
	if e != nil {
		return transfer{}, e
	}
	contract, ok := fixed(l.Address, 20)
	if !ok || !token(contract) || len(l.Topics) != 3 || !strings.EqualFold(l.Topics[0], Transfer) {
		return transfer{}, ErrEvidence
	}
	from, f := topicAddr(l.Topics[1])
	to, t := topicAddr(l.Topics[2])
	data, d := fixed(l.Data, 32)
	if !f || !t || !d {
		return transfer{}, ErrEvidence
	}
	raw, _ := new(big.Int).SetString(data[2:], 16)
	return transfer{id, contract, from, to, raw.String()}, nil
}
func (t transfer) eligible() bool {
	return t.raw != "0" && nonzero(t.from) && nonzero(t.to) && t.from != t.to
}

type filter struct {
	pairs                 map[Scope]bool
	contracts, recipients map[string]bool
}

func makeFilter(scopes []Scope) (filter, error) {
	f := filter{map[Scope]bool{}, map[string]bool{}, map[string]bool{}}
	if len(scopes) == 0 || len(scopes) > MaxScopes {
		return filter{}, ErrInvalid
	}
	for _, s := range scopes {
		a, ok := fixed(s.Recipient, 20)
		contract, ok2 := fixed(s.Contract, 20)
		if !ok || !nonzero(a) || !ok2 || !token(contract) {
			return filter{}, ErrInvalid
		}
		f.pairs[Scope{contract, a}] = true
		f.contracts[contract] = true
		f.recipients[a] = true
	}
	return f, nil
}
func keys(m map[string]bool, pad bool) []string {
	v := make([]string, 0, len(m))
	for k := range m {
		if pad {
			k = "0x" + strings.Repeat("0", 24) + k[2:]
		}
		v = append(v, k)
	}
	sort.Strings(v)
	return v
}

// Scan covers exactly the numeric inclusive range for a frozen set of scopes.
// A partial/malformed/capped response yields no events. The caller must
// reconcile its own stored starting anchor and advance all represented scopes
// atomically with durable events, never on error. It can retry ErrRangeLimit
// with a smaller range (or partition scopes at span=1).
func (c *Client) Scan(ctx context.Context, final Header, from, to int64, scopes []Scope) ([]Event, error) {
	if from < 0 || to < from || to > final.Height || to-from >= MaxSpan {
		return nil, ErrInvalid
	}
	f, e := makeFilter(scopes)
	if e != nil {
		return nil, e
	}
	// A numeric block alone is not a proof of finality. This also rules out
	// passing a latest/safe block as the pinned finalized boundary by mistake.
	// A recent Heads() proof on this immutable client is shared by all
	// cohorts of this poll; a stand-alone scan must build its own proof.
	if last := c.proven.Load(); last == nil || last.finalized != final || time.Since(last.observed) >= 12*time.Second {
		if e = c.chain(ctx); e != nil {
			return nil, e
		}
		fresh, e := c.readHeader(ctx, "finalized")
		if e != nil {
			return nil, e
		}
		if fresh.Height < final.Height || fresh.Height == final.Height && fresh != final || fresh.Height > final.Height && fresh.Time <= final.Time {
			return nil, ErrEvidence
		}
		pin, e := c.Header(ctx, final.Height)
		if e != nil {
			return nil, e
		}
		if pin != final {
			return nil, ErrEvidence
		}
	}
	return c.readTransfers(ctx, final, from, to, f, 0)
}

// readTransfers validates logs and binds them to canonical block headers and
// complete successful receipts. The caller, not this helper, proves finality;
// only Scan returns settlement events to the financial worker.
func (c *Client) readTransfers(ctx context.Context, boundary Header, from, to int64, f filter, txBudget int) ([]Event, error) {
	var e error
	query := map[string]any{"address": keys(f.contracts, false), "fromBlock": tag(from), "toBlock": tag(to), "topics": []any{Transfer, nil, keys(f.recipients, true)}}
	var logs []wireLog
	if e = c.call(ctx, "eth_getLogs", []any{query}, &logs); e != nil {
		return nil, e
	}
	if logs == nil {
		return nil, ErrEvidence
	}
	if len(logs) >= c.cap {
		return nil, ErrRangeLimit
	}
	// Block-global log identity and tx position must be coherent even if the
	// provider returns out-of-order records or repeats an identical record.
	indexed := map[[2]int64]transfer{}
	group := map[string][]transfer{}
	txAt := map[[2]int64]string{}
	for _, l := range logs {
		v, e := l.transfer()
		if e != nil {
			return nil, e
		}
		if v.height < from || v.height > to || !f.contracts[v.contract] || !f.recipients[v.to] {
			return nil, ErrEvidence
		}
		key := [2]int64{v.height, v.logidx}
		if prev, seen := indexed[key]; seen {
			if prev != v {
				return nil, ErrEvidence
			}
			continue
		}
		indexed[key] = v
		pos := [2]int64{v.height, v.txidx}
		if s, seen := txAt[pos]; seen && s != v.tx {
			return nil, ErrEvidence
		}
		txAt[pos] = v.tx
		if v.eligible() && f.pairs[Scope{v.contract, v.to}] {
			group[v.tx] = append(group[v.tx], v)
		}
	}
	if txBudget > 0 && len(group) > txBudget {
		return nil, ErrRangeLimit
	}
	hdr := map[int64]Header{boundary.Height: boundary}
	events := make([]Event, 0, len(indexed))
	for hash, expected := range group {
		first := expected[0]
		h, ok := hdr[first.height]
		if !ok {
			h, e = c.Header(ctx, first.height)
			if e != nil {
				return nil, e
			}
			if h.Time >= boundary.Time {
				return nil, ErrEvidence
			}
			hdr[h.Height] = h
		}
		if h.Hash != first.block {
			return nil, ErrEvidence
		}
		var r wireReceipt
		if e = c.call(ctx, "eth_getTransactionReceipt", []any{hash}, &r); e != nil {
			return nil, e
		}
		got, e := r.verify(expected, h, f, indexed)
		if e != nil {
			return nil, e
		}
		events = append(events, got...)
	}
	sort.Slice(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if a.Height != b.Height {
			return a.Height < b.Height
		}
		return a.LogIndex < b.LogIndex
	})
	return events, nil
}

func (r wireReceipt) verify(expected []transfer, h Header, f filter, indexed map[[2]int64]transfer) ([]Event, error) {
	first := expected[0]
	tx, ok := fixed(r.TransactionHash, 32)
	block, bok := fixed(r.BlockHash, 32)
	height, hk := quantity(r.BlockNumber)
	idx, ik := quantity(r.TransactionIndex)
	if !ok || tx != first.tx || !bok || block != h.Hash || !hk || height != h.Height || !ik || idx != first.txidx || r.Status != "0x1" || r.Logs == nil {
		return nil, ErrEvidence
	}
	out := make([]Event, 0, len(expected))
	var prev int64
	for ordinal, l := range r.Logs {
		id, e := l.identity()
		if e != nil || id.tx != tx || id.block != block || id.height != height || id.txidx != idx || ordinal > 0 && id.logidx-1 != prev {
			return nil, ErrEvidence
		}
		prev = id.logidx
		// Only signatures emitted by scoped token contracts are relevant. An
		// unrelated receipt log still takes up one absolute ordinal.
		contract, ok := fixed(l.Address, 20)
		if !ok || l.Topics == nil {
			return nil, ErrEvidence
		}
		if !f.contracts[contract] || len(l.Topics) == 0 || !strings.EqualFold(l.Topics[0], Transfer) {
			continue
		}
		v, e := l.transfer()
		if e != nil {
			return nil, e
		}
		if !f.pairs[Scope{contract, v.to}] || !v.eligible() {
			continue
		}
		// A receipt can expose an otherwise undetectable omission from getLogs.
		// Never advance after losing another eligible sibling in this same receipt.
		if other, ok := indexed[[2]int64{height, id.logidx}]; !ok || other != v {
			return nil, ErrEvidence
		}
		out = append(out, Event{TxHash: tx, BlockHash: block, Contract: contract, From: v.from, To: v.to, Raw: v.raw, Height: height, Time: h.Time, TxIndex: idx, LogIndex: id.logidx, Ordinal: ordinal})
	}
	if len(out) != len(expected) {
		return nil, ErrEvidence
	}
	return out, nil
}
