package btcsource

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"strings"
)

const (
	maxHeight       = math.MaxInt32
	satsPerBTC      = 100_000_000
	maxSats         = 21_000_000 * satsPerBTC
	maxScriptHex    = 2 << 20
	maxBlockEntries = 128_000
)

type Position struct {
	Network                 string
	TipHeight, HeaderHeight uint64
	TipHash                 string
	InitialDownload, Pruned bool
	PruneHeight             uint64 // valid only when Pruned is true
}

type Outpoint struct {
	Network, TxID string
	Vout          uint32
}

type Output struct {
	Outpoint     Outpoint
	TxPosition   uint32
	ScriptPubKey string // canonical hex of the actual script, never an address hint
	Satoshis     uint64
	Coinbase     bool // evidence only; not an eligible ordinary payment
}

type Block struct {
	Network          string
	Height, Time     uint64
	Hash, ParentHash string
	Outputs          []Output
}

func parsePosition(raw []byte, profile chainProfile) (Position, error) {
	var p struct {
		Chain       *string `json:"chain"`
		Blocks      *uint64 `json:"blocks"`
		Headers     *uint64 `json:"headers"`
		Best        *string `json:"bestblockhash"`
		IBD         *bool   `json:"initialblockdownload"`
		Pruned      *bool   `json:"pruned"`
		PruneHeight *uint64 `json:"pruneheight"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Chain == nil || p.Blocks == nil || p.Headers == nil ||
		p.Best == nil || p.IBD == nil || p.Pruned == nil {
		return Position{}, ErrInvalid
	}
	if *p.Chain != profile.chain {
		return Position{}, ErrWrongChain
	}
	if *p.Blocks > *p.Headers || *p.Headers > maxHeight || !validHash(*p.Best) ||
		(*p.Blocks == 0) != (*p.Best == profile.genesis) ||
		*p.Pruned != (p.PruneHeight != nil) ||
		p.PruneHeight != nil && *p.PruneHeight > *p.Blocks {
		return Position{}, ErrInvalid
	}
	out := Position{Network: profile.network, TipHeight: *p.Blocks, HeaderHeight: *p.Headers,
		TipHash: *p.Best, InitialDownload: *p.IBD, Pruned: *p.Pruned}
	if p.PruneHeight != nil {
		out.PruneHeight = *p.PruneHeight
	}
	return out, nil
}

type wireBlock struct {
	Hash          *string  `json:"hash"`
	Height        *uint64  `json:"height"`
	Previous      *string  `json:"previousblockhash"`
	Time          *uint64  `json:"time"`
	Confirmations *int64   `json:"confirmations"`
	NTx           *uint64  `json:"nTx"`
	Txs           []wireTx `json:"tx"`
}

type wireTx struct {
	TxID *string `json:"txid"`
	Vin  []struct {
		Coinbase *string `json:"coinbase"`
		TxID     *string `json:"txid"`
		Vout     *uint32 `json:"vout"`
	} `json:"vin"`
	Vout []struct {
		Value  json.RawMessage `json:"value"`
		N      *uint32         `json:"n"`
		Script struct {
			Hex *string `json:"hex"`
		} `json:"scriptPubKey"`
	} `json:"vout"`
}

func parseBlock(ctx context.Context, raw []byte, height uint64, hash string, profile chainProfile) (Block, error) {
	var b wireBlock
	if json.Unmarshal(raw, &b) != nil || b.Hash == nil || b.Height == nil || b.Time == nil ||
		b.Confirmations == nil || b.NTx == nil || *b.Hash != hash || *b.Height != height ||
		*b.Time == 0 || *b.Time > math.MaxUint32 || len(b.Txs) == 0 || len(b.Txs) > maxBlockEntries ||
		uint64(len(b.Txs)) != *b.NTx {
		return Block{}, ErrInvalid
	}
	if *b.Confirmations == -1 {
		return Block{}, ErrChainChanged
	}
	if *b.Confirmations < 1 || *b.Confirmations > maxHeight+1 {
		return Block{}, ErrInvalid
	}
	out := Block{Network: profile.network, Height: height, Hash: hash, Time: *b.Time}
	if height == 0 {
		if b.Previous != nil || hash != profile.genesis {
			return Block{}, ErrInvalid
		}
	} else {
		if hash == profile.genesis || b.Previous == nil || !validHash(*b.Previous) || *b.Previous == hash {
			return Block{}, ErrInvalid
		}
		out.ParentHash = *b.Previous
	}
	seenTx := make(map[string]struct{}, len(b.Txs))
	var allInputs int
	for i, tx := range b.Txs {
		if ctx.Err() != nil {
			return Block{}, ctx.Err()
		}
		if tx.TxID == nil || !validHash(*tx.TxID) || len(tx.Vin) == 0 || len(tx.Vout) == 0 ||
			len(tx.Vin) > maxBlockEntries-allInputs || len(tx.Vout) > maxBlockEntries-len(out.Outputs) {
			return Block{}, ErrInvalid
		}
		allInputs += len(tx.Vin)
		id := *tx.TxID
		if _, exists := seenTx[id]; exists {
			return Block{}, ErrInvalid
		}
		seenTx[id] = struct{}{}
		coinbase := i == 0
		for _, input := range tx.Vin {
			if coinbase {
				if len(tx.Vin) != 1 || input.Coinbase == nil || !scriptHex(*input.Coinbase, 200) ||
					len(*input.Coinbase) < 4 || input.TxID != nil || input.Vout != nil {
					return Block{}, ErrInvalid
				}
			} else if input.Coinbase != nil || input.TxID == nil || !validHash(*input.TxID) || input.Vout == nil {
				return Block{}, ErrInvalid
			}
		}
		var total uint64
		for j, v := range tx.Vout {
			want := uint32(j)
			if v.N == nil || *v.N != want || v.Script.Hex == nil || !scriptHex(*v.Script.Hex, maxScriptHex) {
				return Block{}, ErrInvalid
			}
			sats, ok := parseSats(v.Value)
			if !ok || sats > maxSats-total {
				return Block{}, ErrInvalid
			}
			total += sats
			out.Outputs = append(out.Outputs, Output{Outpoint: Outpoint{Network: profile.network, TxID: id, Vout: want},
				TxPosition: uint32(i), ScriptPubKey: *v.Script.Hex, Satoshis: sats, Coinbase: coinbase})
		}
	}
	if ctx.Err() != nil {
		return Block{}, ctx.Err()
	}
	return out, nil
}

func validHash(s string) bool {
	return len(s) == 64 && s != strings.Repeat("0", 64) && scriptHex(s, 64)
}

func scriptHex(s string, max int) bool {
	if len(s) > max || len(s)%2 != 0 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// parseSats accepts Core's exact numeric JSON spelling. No quoted number,
// negative sign, exponent, float conversion or fractional sat rounding.
func parseSats(b []byte) (uint64, bool) {
	if len(b) == 0 || len(b) > 17 {
		return 0, false
	}
	dot := bytes.IndexByte(b, '.')
	if dot < 0 {
		dot = len(b)
	}
	if dot == 0 || dot > 8 || dot > 1 && b[0] == '0' || dot < len(b) && (dot+1 == len(b) || len(b)-dot-1 > 8) {
		return 0, false
	}
	var whole, fraction uint64
	for _, c := range b[:dot] {
		if c < '0' || c > '9' {
			return 0, false
		}
		whole = 10*whole + uint64(c-'0')
	}
	if dot != len(b) {
		frac := b[dot+1:]
		for i := 0; i < 8; i++ {
			fraction *= 10
			if i < len(frac) {
				if c := frac[i]; c < '0' || c > '9' {
					return 0, false
				}
				fraction += uint64(frac[i] - '0')
			}
		}
	}
	sats := whole*satsPerBTC + fraction
	return sats, sats <= maxSats
}

// singleJSON rejects truncation/trailing input and duplicate fields, including
// case aliases recognized by encoding/json. Arbitrary Core auxiliary fields
// may exist inside result objects; they never change the observed script.
func singleJSON(ctx context.Context, b []byte) bool {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 40 || ctx.Err() != nil {
			return false
		}
		t, e := d.Token()
		if e != nil {
			return false
		}
		switch t {
		case json.Delim('{'):
			keys := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				s, ok := k.(string)
				if e != nil || !ok || !asciiKey(s) {
					return false
				}
				s = strings.ToLower(s)
				if keys[s] {
					return false
				}
				keys[s] = true
				if !value(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim('}')
		case json.Delim('['):
			for d.More() {
				if !value(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim(']')
		case json.Delim('}'), json.Delim(']'):
			return false
		default:
			return true
		}
	}
	if !value(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF && ctx.Err() == nil
}

func asciiKey(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
