// Package tonsource reads and validates bounded TON mainnet receiving history.
// It provides observations, not payment effects, and does not write a cursor.
package tonsource

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	ta "github.com/xssnick/tonutils-go/address"
)

const (
	Network          = "ton-mainnet"
	GlobalID         = -239
	ProfileFinalized = "toncenter-v3-finalized-v1"
	ProfileIndexedMC = "toncenter-v3-indexed-mc-v1"
)

var (
	ErrAddress         = errors.New("invalid TON mainnet address")
	ErrConfig          = errors.New("invalid TON Center configuration")
	ErrUnavailable     = errors.New("TON Center unavailable")
	ErrWire            = errors.New("invalid or incomplete TON Center wire response")
	ErrNetwork         = errors.New("TON Center not on mainnet")
	ErrStale           = errors.New("TON Center masterchain index stale")
	ErrUnfinalized     = errors.New("TON transaction not at verified finality")
	ErrHistoryGap      = errors.New("TON history missing required predecessor")
	ErrHistoryConflict = errors.New("TON history contradicts an exact cursor")
)

type Address struct {
	account [32]byte
	valid   bool
}

func ParseAddress(s string) (Address, error) {
	a, e := parseAddress(s)
	if e != nil || a.Workchain() != 0 {
		return Address{}, ErrAddress
	}
	return fromBasechain(a), nil
}
func fromBasechain(a *ta.Address) Address { return Address{account: [32]byte(a.Data()), valid: true} }
func parseAddress(s string) (*ta.Address, error) {
	if s == "" || len(s) > 70 {
		return nil, ErrAddress
	}
	var a *ta.Address
	var e error
	if strings.Contains(s, ":") {
		prefix, _, _ := strings.Cut(s, ":")
		if prefix != "0" && prefix != "-1" {
			return nil, ErrAddress
		}
		a, e = ta.ParseRawAddr(s)
	} else {
		// Normalize the alphabet only, never the case or the account bytes.
		if len(s) != 48 {
			return nil, ErrAddress
		}
		raw, err := decodeB64(s, 36)
		if err != nil || len(raw) != 36 || raw[0] != 0x11 && raw[0] != 0x51 {
			return nil, ErrAddress
		}
		a, e = ta.ParseAddr(base64.RawURLEncoding.EncodeToString(raw))
	}
	if e != nil || a == nil || a.IsTestnetOnly() || a.Anycast() != nil || len(a.Data()) != 32 || a.Workchain() != 0 && a.Workchain() != -1 {
		return nil, ErrAddress
	}
	return a, nil
}
func (a Address) Raw() string {
	if !a.valid {
		return ""
	}
	return "0:" + hex.EncodeToString(a.account[:])
}

// Friendly returns a checksummed mainnet address; nonBounce=true is suitable
// for the first native deposit into an uninitialized wallet.
func (a Address) Friendly(nonBounce bool) string {
	if !a.valid {
		return ""
	}
	return ta.NewAddress(0, 0, a.account[:]).Bounce(!nonBounce).String()
}
func senderRaw(a *ta.Address) string {
	return fmt.Sprintf("%d:%s", a.Workchain(), hex.EncodeToString(a.Data()))
}

func ParseHash(s string) ([32]byte, error) {
	var zero [32]byte
	if len(s) == 64 {
		p, e := hex.DecodeString(s)
		if e == nil {
			return [32]byte(p), nil
		}
	}
	data, e := decodeB64(s, 32)
	if e != nil || len(data) != 32 {
		return zero, ErrWire
	}
	return [32]byte(data), nil
}
func decodeB64(s string, limit int) ([]byte, error) {
	if len(s) == 0 || len(s) > base64.StdEncoding.EncodedLen(limit) || strings.ContainsAny(s, " \t\r\n") {
		return nil, ErrWire
	}
	var enc *base64.Encoding
	if strings.ContainsAny(s, "-_") {
		if strings.Contains(s, "=") {
			enc = base64.URLEncoding
		} else {
			enc = base64.RawURLEncoding
		}
	} else {
		if strings.Contains(s, "=") {
			enc = base64.StdEncoding
		} else {
			enc = base64.RawStdEncoding
		}
	}
	p, e := enc.Strict().DecodeString(s)
	if e != nil || len(p) > limit {
		return nil, ErrWire
	}
	return p, nil
}

type Cursor struct {
	LT   uint64
	Hash [32]byte
}

func (c Cursor) Empty() bool { return c.LT == 0 && c.Hash == [32]byte{} }
func (c Cursor) valid() bool { return c.Empty() || c.LT > 0 && c.Hash != [32]byte{} }

// Boundary exposes the provider-observed metadata for audits and storage.
// Only an unchanged value issued by the same Client authorizes reads.
type Boundary struct {
	MCSeqno  uint32
	Time     time.Time
	Profile  string
	RootHash [32]byte
	FileHash [32]byte
	issuer   *Client
	seal     boundaryFacts
}
type boundaryFacts struct {
	seqno   uint32
	at      time.Time
	profile string
	root    [32]byte
	file    [32]byte
}

func (b Boundary) facts() boundaryFacts {
	return boundaryFacts{b.MCSeqno, b.Time, b.Profile, b.RootHash, b.FileHash}
}

type BlockRef struct {
	Workchain int32
	Shard     string
	Seqno     uint32
}
type Description struct {
	Type      string `json:"type"`
	Aborted   *bool  `json:"aborted"`
	Destroyed *bool  `json:"destroyed"`
	Credit    *struct {
		Amount *string `json:"credit"`
	} `json:"credit_ph"`
	Compute *struct {
		Skipped, Success *bool
		ExitCode         *int32 `json:"exit_code"`
		Reason           *string
	} `json:"compute_ph"`
	Action *struct {
		Valid, Success *bool
		ResultCode     *int32 `json:"result_code"`
		NoFunds        *bool  `json:"no_funds"`
	} `json:"action"`
	Bounce json.RawMessage `json:"bounce"`
}
type Message struct {
	Hash            [32]byte
	Source          string
	Destination     Address
	Value           string
	Bounce, Bounced *bool
	Body            string
	BodyHash        [32]byte
	decoded         json.RawMessage
}
type Transaction struct {
	Account                       Address
	Cursor, Prev                  Cursor
	UnixTime                      uint32
	MCSeqno                       uint32
	Block                         BlockRef
	Profile                       string
	OrigStatus, EndStatus         string
	Inbound                       *Message
	Description                   Description
	Outgoing                      int
	Raw                           json.RawMessage
	BeforeCodeHash, AfterCodeHash [32]byte
	finalized                     bool
}
type Page struct {
	Transactions []Transaction // oldest first within this bounded chunk
	Next         Cursor        // exact predecessor still to read; equals stop when reached
	Reached      bool
}
