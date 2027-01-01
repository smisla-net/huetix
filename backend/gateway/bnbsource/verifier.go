// Package bnbsource verifies a conservative subset of ordinary direct native
// BNB transfers on BSC. It does not issue invoices or advance a durable cursor.
package bnbsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
)

const (
	ChainID         uint64 = 56
	Method                 = "bsc.bnb"
	Decimals               = 18
	MaxWatched             = 128
	MaxTransactions        = 16384
	ordinaryGas     uint64 = 21000
	blockBudget            = 30 * time.Second
	boundBudget            = 12 * time.Second
)

var (
	ErrUnavailable     = errors.New("BNB source unavailable")
	ErrEvidence        = errors.New("BNB source evidence refused")
	ErrOutsideBoundary = errors.New("BNB block outside pinned finalized boundary")
	ErrLimit           = errors.New("BNB source limit reached")
)

// RPC reads a single authenticated JSON-RPC result from one trusted source.
// Implementations must honor ctx, preserve raw JSON, and never switch lanes.
type RPC interface {
	Call(ctx context.Context, method string, params []any) (json.RawMessage, error)
}

type Client struct {
	rpc            RPC
	grossRecipient string // the standalone profile is pinned to one recipient
	sharedGross    bool   // Workspace scans one durable roster
}

func NewVerifier(rpc RPC) *Client { return &Client{rpc: rpc} }

type Header struct {
	Height, Timestamp uint64
	Hash, ParentHash  string
}

type Anchor struct {
	Height uint64
	Hash   string
}

func (h Header) Anchor() Anchor { return Anchor{Height: h.Height, Hash: h.Hash} }

// Boundary is valid only on the client that verified it. Persist Header
// coordinates for audit; a restart must acquire a new live Boundary.
type Boundary struct {
	owner *Client
	head  Header
}

func (b Boundary) Head() Header { return b.head }

type Event struct {
	ChainID                    uint64
	Method, TxHash, BlockHash  string
	Height, Timestamp, TxIndex uint64
	Sender, Recipient          string
	RawAmount                  string // canonical base-10 wei; never a float
}

// EventID has its own native-transfer domain, never an ERC-20 log ordinal.
type EventID struct {
	ChainID        uint64
	Method, TxHash string
}

func (e Event) ID() EventID { return EventID{ChainID: e.ChainID, Method: e.Method, TxHash: e.TxHash} }

// CoveredBlock is returned only after complete verification; on any error
// nothing in the block is eligible for accounting or coverage.
type CoveredBlock struct {
	Header       Header
	Transactions uint64
	Events       []Event
}

// Bound pins the same source to BSC network 56, a finalized header, and its
// exact numbered read. It never substitutes latest/safe or confirmations.
func (c *Client) Bound(ctx context.Context) (Boundary, error) {
	if c == nil || c.rpc == nil || ctx == nil {
		return Boundary{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, boundBudget)
	defer cancel()
	raw, err := c.call(ctx, "eth_chainId")
	if err != nil {
		return Boundary{}, err
	}
	if id, ok := quantity64(text(raw)); !ok || id != ChainID {
		return Boundary{}, refused("chain")
	}
	final, err := c.header(ctx, "finalized")
	if err != nil {
		return Boundary{}, err
	}
	numbered, err := c.header(ctx, numberedTag(final.Height))
	if err != nil {
		return Boundary{}, err
	}
	if numbered != final {
		return Boundary{}, refused("finalized numbered header")
	}
	return Boundary{owner: c, head: final}, nil
}

func (c *Client) header(ctx context.Context, tag string) (Header, error) {
	raw, err := c.call(ctx, "eth_getBlockByNumber", tag, false)
	if err != nil {
		return Header{}, err
	}
	return parseHeader(raw)
}

// ReadBlock verifies exactly previous.Height+1. The watched set is immutable
// for this call. Its ownership, epochs, and the returned commit are the
// caller's responsibility; this method never writes or retries.
func (c *Client) ReadBlock(ctx context.Context, bound Boundary, previous Anchor, watched []string) (CoveredBlock, error) {
	return c.readBlock(ctx, bound, previous, watched, nil)
}

func (c *Client) readBlock(ctx context.Context, bound Boundary, previous Anchor, watched []string, raw json.RawMessage) (CoveredBlock, error) {
	if c == nil || c.rpc == nil || ctx == nil || bound.owner != c ||
		previous.Height >= bound.head.Height {
		return CoveredBlock{}, ErrOutsideBoundary
	}
	ctx, cancel := context.WithTimeout(ctx, blockBudget)
	defer cancel()
	prevHash := blockHash(previous.Hash)
	if prevHash == "" || len(watched) == 0 {
		return CoveredBlock{}, refused("saved anchor or watched set")
	}
	if len(watched) > MaxWatched {
		return CoveredBlock{}, ErrLimit
	}
	if c.grossRecipient != "" && (len(watched) != 1 || grossAddress(watched[0]) != c.grossRecipient) {
		return CoveredBlock{}, refused("gross watch scope")
	}
	recipients := make(map[string]bool, len(watched))
	for _, input := range watched {
		address := fixedHex(input, 20)
		if address == "" || reservedAddress(address) || recipients[address] || (c.sharedGross && !c.supportsGrossRecipient(address)) {
			return CoveredBlock{}, refused("watched address")
		}
		recipients[address] = true
	}

	if raw == nil {
		var err error
		raw, err = c.call(ctx, "eth_getBlockByNumber", numberedTag(previous.Height+1), true)
		if err != nil {
			return CoveredBlock{}, err
		}
	}
	envelope, ok := object(raw)
	if !ok {
		return CoveredBlock{}, refused("numbered full block")
	}
	header, err := headerFields(envelope)
	if err != nil {
		return CoveredBlock{}, err
	}
	if header.Height != previous.Height+1 || header.ParentHash != prevHash ||
		header.Timestamp > bound.head.Timestamp ||
		(header.Height == bound.head.Height && header != bound.head) {
		return CoveredBlock{}, refused("numbered block and saved anchor")
	}
	// Count the list independently, and reference that exact block hash
	// (not its height, which could resolve to a different provider history).
	countRaw, err := c.call(ctx, "eth_getBlockTransactionCountByHash", header.Hash)
	if err != nil {
		return CoveredBlock{}, err
	}
	count, ok := quantity64(text(countRaw))
	if !ok {
		return CoveredBlock{}, refused("transaction count")
	}
	if count > MaxTransactions {
		return CoveredBlock{}, ErrLimit
	}
	positions := make(map[string]uint64, int(count))
	type candidate struct {
		event Event
		kind  uint64
	}
	var candidates []candidate
	// Admit all ordered block identities before doing any per-candidate I/O.
	// Keep only the matched candidates instead of retaining every raw row.
	actual, err := visitArray(envelope["transactions"], MaxTransactions, func(i uint64, row json.RawMessage) error {
		e, emptyInput, err := parseTransaction(row, header, i)
		if _, duplicate := positions[e.TxHash]; err != nil || duplicate {
			return refused("ordered transaction identity")
		}
		positions[e.TxHash] = i
		if emptyInput && e.RawAmount != "0" && e.Sender != e.Recipient && recipients[e.Recipient] {
			var kind uint64
			if c.isGrossDirect() {
				var supported bool
				kind, supported, err = grossTxKind(row, e)
				if err != nil || !supported {
					return err
				}
			}
			candidates = append(candidates, candidate{event: e, kind: kind})
		}
		return nil
	})
	if err != nil {
		return CoveredBlock{}, err
	}
	if actual != count {
		return CoveredBlock{}, refused("complete transaction count")
	}

	readReceipt := c.ordinaryReceipt
	if rpc, ok := c.rpc.(*httpRPC); c.sharedGross && ok && rpc.workspace {
		archive := workspaceBlockReceipts{rpc: rpc, header: header, positions: positions}
		readReceipt = func(ctx context.Context, e Event, kind uint64) (bool, error) {
			raw, err := archive.read(ctx, e)
			if err != nil {
				return false, err
			}
			return c.validateOrdinaryReceipt(raw, e, kind)
		}
	}
	codeOK := make(map[string]bool, len(watched))
	var events []Event
	for _, row := range candidates {
		e := row.event
		ordinary, err := readReceipt(ctx, e, row.kind)
		if err != nil {
			return CoveredBlock{}, err
		}
		if !ordinary {
			continue
		}
		if c.isGrossDirect() {
			events = append(events, e)
			continue // gross value only; no claim about code at inclusion
		}
		emptyCode, checked := codeOK[e.Recipient]
		if !checked {
			emptyCode, err = c.ordinaryAddress(ctx, e.Recipient, header)
			if err != nil {
				return CoveredBlock{}, err
			}
			codeOK[e.Recipient] = emptyCode
		}
		if emptyCode {
			events = append(events, e)
		}
	}
	if ctx.Err() != nil {
		return CoveredBlock{}, ErrUnavailable
	}
	return CoveredBlock{Header: header, Transactions: count, Events: events}, nil
}

func (c *Client) ordinaryReceipt(ctx context.Context, e Event, kind uint64) (bool, error) {
	raw, err := c.call(ctx, "eth_getTransactionReceipt", e.TxHash)
	if err != nil {
		return false, err
	}
	return c.validateOrdinaryReceipt(raw, e, kind)
}

func (c *Client) validateOrdinaryReceipt(raw json.RawMessage, e Event, kind uint64) (bool, error) {
	m, ok := object(raw)
	if !ok {
		return false, refused("receipt object")
	}
	height, hOK := quantity64(text(m["blockNumber"]))
	index, iOK := quantity64(text(m["transactionIndex"]))
	if !hOK || !iOK || height != e.Height || index != e.TxIndex ||
		fixedHex(text(m["transactionHash"]), 32) != e.TxHash ||
		fixedHex(text(m["blockHash"]), 32) != e.BlockHash ||
		fixedHex(text(m["from"]), 20) != e.Sender ||
		fixedHex(text(m["to"]), 20) != e.Recipient {
		return false, refused("receipt identity")
	}
	if c.isGrossDirect() {
		got, ok := quantity64(text(m["type"]))
		if !ok || got != kind || !bytes.Equal(m["contractAddress"], []byte("null")) {
			return false, refused("gross receipt type or creation identity")
		}
	}
	if creation, present := m["contractAddress"]; present && !bytes.Equal(creation, []byte("null")) {
		return false, refused("receipt was not a direct transfer")
	}
	status, ok := quantity64(text(m["status"]))
	if !ok || status > 1 {
		return false, refused("receipt status")
	}
	gas, ok := quantity64(text(m["gasUsed"]))
	if !ok || gas < ordinaryGas || (c.isGrossDirect() && gas != ordinaryGas) {
		return false, refused("receipt gas")
	}
	if status == 0 || gas != ordinaryGas {
		return false, nil // explicitly outside the ordinary transfer subset
	}
	// A LOG cannot execute within pure intrinsic gas. Nonempty logs in
	// such a successful receipt are contradictory, not native proof.
	if _, err := visitArray(m["logs"], 0, nil); err != nil {
		return false, refused("ordinary receipt logs")
	}
	return true, nil
}

func (c *Client) ordinaryAddress(ctx context.Context, address string, h Header) (bool, error) {
	for _, hash := range []string{h.ParentHash, h.Hash} {
		raw, err := c.call(ctx, "eth_getCode", address, map[string]any{
			"blockHash": hash, "requireCanonical": true,
		})
		if err != nil {
			return false, err // do not replace by latest or height-based state
		}
		hexCode := text(raw)
		if !hexData(hexCode) {
			return false, refused("pinned recipient code")
		}
		if hexCode != "0x" {
			return false, nil // a contract or delegation marker is not payable
		}
	}
	return true, nil
}

func parseHeader(raw []byte) (Header, error) {
	m, ok := object(raw)
	if !ok {
		return Header{}, refused("header object")
	}
	return headerFields(m)
}

func headerFields(m map[string]json.RawMessage) (Header, error) {
	n, nOK := quantity64(text(m["number"]))
	t, tOK := quantity64(text(m["timestamp"]))
	hash, parent := blockHash(text(m["hash"])), blockHash(text(m["parentHash"]))
	if !nOK || !tOK || n == 0 || n > math.MaxInt64 || t == 0 || t > math.MaxInt64 ||
		hash == "" || parent == "" || hash == parent {
		return Header{}, refused("header fields")
	}
	return Header{Height: n, Timestamp: t, Hash: hash, ParentHash: parent}, nil
}

func parseTransaction(raw []byte, h Header, wantIndex uint64) (Event, bool, error) {
	m, ok := object(raw)
	if !ok {
		return Event{}, false, ErrEvidence
	}
	height, hOK := quantity64(text(m["blockNumber"]))
	index, iOK := quantity64(text(m["transactionIndex"]))
	hash := blockHash(text(m["hash"]))
	from := fixedHex(text(m["from"]), 20)
	recipient := fixedHex(text(m["to"]), 20)
	value := quantity(text(m["value"]), 64)
	input := text(m["input"])
	if !hOK || !iOK || height != h.Height || index != wantIndex || hash == "" || from == "" ||
		fixedHex(text(m["blockHash"]), 32) != h.Hash ||
		(recipient == "" && !bytes.Equal(m["to"], []byte("null"))) ||
		value == "" || !hexData(input) {
		return Event{}, false, ErrEvidence
	}
	if chain, present := m["chainId"]; present {
		got, ok := quantity64(text(chain))
		if !ok || got != ChainID {
			return Event{}, false, ErrEvidence
		}
	}
	amount, ok := new(big.Int).SetString(value, 16)
	if !ok {
		return Event{}, false, ErrEvidence
	}
	return Event{ChainID: ChainID, Method: Method, TxHash: hash, BlockHash: h.Hash, Height: h.Height,
		Timestamp: h.Timestamp, TxIndex: index, Sender: from, Recipient: recipient, RawAmount: amount.String()}, input == "0x", nil
}

// Reject zero, precompiles and the low BSC system-address range. These
// coordinates may not be represented as ordinary owner recipients.
func reservedAddress(address string) bool {
	return strings.HasPrefix(address, "0x"+strings.Repeat("0", 36))
}

func numberedTag(n uint64) string { return "0x" + strconv.FormatUint(n, 16) }

func quantity64(s string) (uint64, bool) {
	q := quantity(s, 16)
	if q == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(q, 16, 64)
	return n, err == nil
}

// QUANTITY is not DATA: allow 0x0 or non-leading-zero lowercase hex only.
func quantity(s string, digits int) string {
	if !strings.HasPrefix(s, "0x") || len(s) <= 2 || len(s) > digits+2 {
		return ""
	}
	raw := s[2:]
	if len(raw) > 1 && raw[0] == '0' {
		return ""
	}
	for i := range raw {
		b := raw[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return ""
		}
	}
	return raw
}

func blockHash(s string) string {
	if normalized := fixedHex(s, 32); normalized != "0x"+strings.Repeat("0", 64) {
		return normalized
	}
	return ""
}

func fixedHex(s string, size int) string {
	if len(s) != 2+size*2 || !hexData(s) {
		return ""
	}
	return strings.ToLower(s)
}

func hexData(s string) bool {
	if !strings.HasPrefix(s, "0x") || len(s)%2 != 0 {
		return false
	}
	for i := 2; i < len(s); i++ {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return false
		}
	}
	return true
}

func text(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func object(raw []byte) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage)
	for d.More() {
		tok, err := d.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, duplicate := out[name]; duplicate {
			return nil, false
		}
		var item json.RawMessage
		if d.Decode(&item) != nil {
			return nil, false
		}
		out[name] = item
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	_, err := d.Token()
	return out, err == io.EOF
}

func visitArray(raw []byte, maxItems uint64, visit func(uint64, json.RawMessage) error) (uint64, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('[') {
		return 0, refused("array")
	}
	var count uint64
	for d.More() {
		if count == maxItems {
			return 0, ErrLimit
		}
		var item json.RawMessage
		if d.Decode(&item) != nil {
			return 0, refused("array item")
		}
		if err := visit(count, item); err != nil {
			return 0, err
		}
		count++
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim(']') {
		return 0, refused("array close")
	}
	if _, err := d.Token(); err != io.EOF {
		return 0, refused("array trailing result")
	}
	return count, nil
}

func refused(reason string) error { return fmt.Errorf("%w: %s", ErrEvidence, reason) }
