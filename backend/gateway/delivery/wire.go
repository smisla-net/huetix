// Package delivery implements the simplified M0 project-scoped EPUSDT sender.
// The settlement transaction freezes its signed body. Retries never sign again.
package delivery

import (
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
)

var ErrInput = errors.New("callback_input_invalid")

// Destination, profile and key version must be the invoice's issuance snapshot,
// not the currently configured project or delivery settings.
type Snapshot struct{ ProjectID, TradeID, OrderID, Destination, KeyRef, KeyVersion, USD, USDT, Recipient string }
type SigningKey struct {
	ProjectID, Ref, Version string
	Secret                  []byte
}

func (SigningKey) String() string   { return "<callback key>" }
func (SigningKey) GoString() string { return "<callback key>" }

type Message struct {
	ProjectID, TradeID, Destination, KeyRef, KeyVersion string
	Body                                                []byte
}

func (Message) String() string   { return "<signed callback>" }
func (Message) GoString() string { return "<signed callback>" }

var number = regexp.MustCompile("^(0|[1-9][0-9]*)([.][0-9]+)?$")

func decimal(s string, scale int) (string, bool) {
	if len(s) > 80 || !number.MatchString(s) {
		return "", false
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		if len(s)-1-i > scale {
			return "", false
		}
		s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	}
	return s, s != "0"
}

// Match the external-ID domain accepted at invoice issuance, including literal & and =.
// EPUSDT signs that original value, not a URL-escaped variant.
func externalOrderID(s string) bool {
	return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}
func identifier(s string) bool {
	return externalOrderID(s) && !strings.ContainsAny(s, "&=")
}
func nonzeroHex(s string, size int) bool {
	if len(s) != 2+size*2 || !strings.HasPrefix(s, "0x") {
		return false
	}
	v, err := hex.DecodeString(s[2:])
	if err != nil {
		return false
	}
	for _, b := range v {
		if b != 0 {
			return true
		}
	}
	return false
}

// Freeze calls no DB, network or key service. The caller must supply a key
// resolved by the ORIGINAL (project, reference, version), verified receipt tx
// hash and saved amounts, then store Message in the same transaction as Paid.
func Freeze(s Snapshot, txHash string, key SigningKey) (Message, error) {
	var z Message
	usd, a := decimal(s.USD, 2)
	usdt, b := decimal(s.USDT, 18)
	if !a || !b || !identifier(s.ProjectID) || !identifier(s.TradeID) || !externalOrderID(s.OrderID) ||
		!identifier(s.KeyRef) || !identifier(s.KeyVersion) || s.ProjectID != key.ProjectID || s.KeyRef != key.Ref || s.KeyVersion != key.Version ||
		len(key.Secret) > 4096 || !utf8.Valid(key.Secret) || strings.TrimFunc(string(key.Secret), func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }) == "" || !nonzeroHex(s.Recipient, 20) || !nonzeroHex(txHash, 32) {
		return z, ErrInput
	}
	if _, err := destination(s.Destination); err != nil {
		return z, err
	}
	wire, err := paidwire.BSCUSDT(paidwire.Payment{
		TradeID: s.TradeID, OrderID: s.OrderID, USD: usd, Actual: usdt,
		Recipient: s.Recipient, TxID: strings.ToLower(txHash),
	}, key.Secret)
	if err != nil {
		return z, ErrInput
	}
	return Message{ProjectID: s.ProjectID, TradeID: s.TradeID, Destination: s.Destination, KeyRef: s.KeyRef, KeyVersion: s.KeyVersion, Body: wire}, nil
}
