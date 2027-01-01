package tonsource

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
)

func missing(j json.RawMessage) bool { return len(j) == 0 }
func null(j json.RawMessage) bool    { return bytes.Equal(bytes.TrimSpace(j), []byte("null")) }

// Check duplicate fields (including Go field-name aliases by case), invalid
// trailing JSON and pathological nesting, before typed parsing.
func checkedJSON(p []byte) bool {
	d := json.NewDecoder(bytes.NewReader(p))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 48 {
			return false
		}
		tok, e := d.Token()
		if e != nil {
			return false
		}
		switch tok {
		case json.Delim('{'):
			keys := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return false
				}
				name, ok := k.(string)
				if !ok {
					return false
				}
				name = strings.ToLower(name)
				if keys[name] {
					return false
				}
				keys[name] = true
				if !value(depth + 1) {
					return false
				}
			}
			close, e := d.Token()
			return e == nil && close == json.Delim('}')
		case json.Delim('['):
			for d.More() {
				if !value(depth + 1) {
					return false
				}
			}
			close, e := d.Token()
			return e == nil && close == json.Delim(']')
		default:
			return true
		}
	}
	if !value(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
func uintString(s string, max int) (uint64, error) {
	if !decimalDigits(s, max) {
		return 0, ErrWire
	}
	u, e := strconv.ParseUint(s, 10, 64)
	if e != nil {
		return 0, ErrWire
	}
	return u, nil
}
func decimalDigits(s string, max int) bool {
	if s == "" || len(s) > max || len(s) > 1 && s[0] == '0' {
		return false
	}
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
func rawUnits(s string) (*big.Int, error) {
	if !decimalDigits(s, 37) {
		return nil, ErrWire
	}
	a, ok := new(big.Int).SetString(s, 10)
	if !ok || a.BitLen() > 120 {
		return nil, ErrWire
	}
	return a, nil
}
func cursorWire(lt, hash *string) (Cursor, error) {
	if lt == nil || hash == nil {
		return Cursor{}, ErrWire
	}
	u, e := uintString(*lt, 19)
	if e != nil || u > math.MaxInt64 {
		return Cursor{}, ErrWire
	}
	digest, e := ParseHash(*hash)
	if e != nil {
		return Cursor{}, e
	}
	c := Cursor{LT: u, Hash: digest}
	if !c.valid() {
		return Cursor{}, ErrWire
	}
	return c, nil
}

type blockWire struct {
	Workchain *int32  `json:"workchain"`
	Shard     *string `json:"shard"`
	Seqno     *uint32 `json:"seqno"`
}

func (w blockWire) block() (BlockRef, uint64, error) {
	if w.Workchain == nil || w.Shard == nil || w.Seqno == nil || *w.Seqno == 0 || len(*w.Shard) == 0 || len(*w.Shard) > 16 {
		return BlockRef{}, 0, ErrWire
	}
	for _, c := range *w.Shard {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return BlockRef{}, 0, ErrWire
		}
	}
	s, e := strconv.ParseUint(*w.Shard, 16, 64)
	if e != nil || s == 0 {
		return BlockRef{}, 0, ErrWire
	}
	return BlockRef{Workchain: *w.Workchain, Shard: fmt.Sprintf("%016X", s), Seqno: *w.Seqno}, s, nil
}

type txWire struct {
	Account, Hash, LT *string
	PrevLT            *string `json:"prev_trans_lt"`
	PrevHash          *string `json:"prev_trans_hash"`
	Now               *uint32
	MCSeqno           *uint32   `json:"mc_block_seqno"`
	Block             blockWire `json:"block_ref"`
	Emulated          *bool
	Finality          json.RawMessage
	OrigStatus        *string `json:"orig_status"`
	EndStatus         *string `json:"end_status"`
	Description       *Description
	Inbound           json.RawMessage    `json:"in_msg"`
	Outbound          *[]json.RawMessage `json:"out_msgs"`
	Before            *struct {
		CodeHash *string `json:"code_hash"`
	} `json:"account_state_before"`
	After *struct {
		CodeHash *string `json:"code_hash"`
	} `json:"account_state_after"`
}

func decodeTransaction(raw json.RawMessage, account Address, bound Boundary) (Transaction, error) {
	var t txWire
	if json.Unmarshal(raw, &t) != nil || t.Account == nil || t.Now == nil || *t.Now == 0 || t.MCSeqno == nil || *t.MCSeqno == 0 ||
		t.Emulated == nil || t.Description == nil || t.Description.Type == "" || t.OrigStatus == nil || *t.OrigStatus == "" || t.EndStatus == nil || *t.EndStatus == "" ||
		missing(t.Inbound) || t.Outbound == nil {
		return Transaction{}, ErrWire
	}
	if *t.Emulated || *t.MCSeqno > bound.MCSeqno {
		return Transaction{}, ErrUnfinalized
	}
	if missing(t.Finality) {
		if bound.Profile != ProfileIndexedMC {
			return Transaction{}, ErrUnfinalized
		}
	} else {
		var finality string
		if null(t.Finality) || json.Unmarshal(t.Finality, &finality) != nil {
			return Transaction{}, ErrWire
		}
		if finality != "finalized" {
			return Transaction{}, ErrUnfinalized
		}
	}
	a, e := ParseAddress(*t.Account)
	if e != nil || a != account {
		return Transaction{}, ErrWire
	}
	id, e := cursorWire(t.LT, t.Hash)
	if e != nil || id.Empty() {
		return Transaction{}, ErrWire
	}
	prev, e := cursorWire(t.PrevLT, t.PrevHash)
	if e != nil || prev.LT >= id.LT {
		return Transaction{}, ErrWire
	}
	block, shard, e := t.Block.block()
	if e != nil || block.Workchain != 0 {
		return Transaction{}, ErrWire
	}
	low := shard & -shard
	mask := ^(low | (low - 1))
	if binary.BigEndian.Uint64(a.account[:8])&mask != shard&mask {
		return Transaction{}, ErrWire
	}
	// A transaction claimed included in this masterchain boundary cannot come
	// from the future relative to its serialized timestamp.
	if int64(*t.Now) > bound.Time.Unix() {
		return Transaction{}, ErrWire
	}
	out := Transaction{Account: a, Cursor: id, Prev: prev, UnixTime: *t.Now, MCSeqno: *t.MCSeqno, Block: block, Profile: bound.Profile, OrigStatus: *t.OrigStatus, EndStatus: *t.EndStatus,
		Description: *t.Description, Outgoing: len(*t.Outbound), Raw: bytes.Clone(raw), finalized: true}
	for _, m := range *t.Outbound {
		if len(m) == 0 || null(m) || m[0] != '{' {
			return Transaction{}, ErrWire
		}
	}
	if !null(t.Inbound) {
		msg, e := decodeMessage(t.Inbound)
		if e != nil {
			return Transaction{}, e
		}
		out.Inbound = &msg
	}
	if t.Before != nil && t.Before.CodeHash != nil {
		out.BeforeCodeHash, e = ParseHash(*t.Before.CodeHash)
		if e != nil {
			return Transaction{}, e
		}
	}
	if t.After != nil && t.After.CodeHash != nil {
		out.AfterCodeHash, e = ParseHash(*t.After.CodeHash)
		if e != nil {
			return Transaction{}, e
		}
	}
	return out, nil
}

type msgWire struct {
	Hash, Value         *string
	Source, Destination json.RawMessage
	Bounce, Bounced     *bool
	Content             *struct {
		Body, Hash *string
		Decoded    json.RawMessage
	} `json:"message_content"`
}

func decodeMessage(raw json.RawMessage) (Message, error) {
	var w msgWire
	if json.Unmarshal(raw, &w) != nil || w.Hash == nil {
		return Message{}, ErrWire
	}
	h, e := ParseHash(*w.Hash)
	if e != nil || h == [32]byte{} {
		return Message{}, ErrWire
	}
	if missing(w.Source) || missing(w.Destination) || null(w.Destination) {
		return Message{}, ErrWire
	}
	var destination string
	if json.Unmarshal(w.Destination, &destination) != nil {
		return Message{}, ErrWire
	}
	dest, e := ParseAddress(destination)
	if e != nil {
		return Message{}, ErrWire
	}
	out := Message{Hash: h, Destination: dest, Bounce: w.Bounce, Bounced: w.Bounced}
	if !null(w.Source) {
		var source string
		if json.Unmarshal(w.Source, &source) != nil {
			return Message{}, ErrWire
		}
		a, err := parseAddress(source)
		if err != nil || w.Value == nil || w.Bounce == nil || w.Bounced == nil {
			return Message{}, ErrWire
		}
		out.Source = senderRaw(a)
	} else if w.Value != nil || w.Bounce != nil || w.Bounced != nil {
		// Actual external-in has no internal value or bounce flags. Null
		// source plus the fields of an internal transfer is incomplete.
		return Message{}, ErrWire
	}
	if w.Value != nil {
		if _, e := rawUnits(*w.Value); e != nil {
			return Message{}, e
		}
		out.Value = *w.Value
	}
	if w.Content != nil {
		if w.Content.Body != nil {
			out.Body = *w.Content.Body
		}
		if w.Content.Hash != nil {
			out.BodyHash, e = ParseHash(*w.Content.Hash)
			if e != nil || out.BodyHash == [32]byte{} {
				return Message{}, ErrWire
			}
		}
		out.decoded = w.Content.Decoded
	}
	root, _, _, err := verifiedBody(&out)
	if err != nil {
		return Message{}, err
	}
	// Never publish an unchecked provider claim as a canonical BoC root.
	out.BodyHash = [32]byte{}
	if root != nil {
		out.BodyHash = [32]byte(root.Hash())
	}
	return out, nil
}
