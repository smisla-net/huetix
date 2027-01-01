package delivery

import (
	"encoding/hex"
	"math/big"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
	"github.com/smisla-net/huetix/backend/gateway/tonmemo"
	tonaddress "github.com/xssnick/tonutils-go/address"
)

// TONSnapshot is purposefully separate from the original BSC signed wire.
type TONSnapshot struct {
	ProjectID, TradeID, OrderID, Destination, KeyRef, KeyVersion, USD string
	Amount, AmountRaw, Recipient, Memo                                string
}

var tonRawDigits = regexp.MustCompile(`^[1-9][0-9]{0,36}$`)
var tonHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// FreezeTON retains the original EPUSDT algorithm and ACK semantics, with a
// separately qualified wire profile. The existing BSC function is untouched.
func FreezeTON(s TONSnapshot, receivingHash string, key SigningKey) (Message, error) {
	return freezeTON(s, receivingHash, key, "ton.gram", 9, 1000000000)
}
func FreezeTONUSDT(s TONSnapshot, receivingHash string, key SigningKey) (Message, error) {
	return freezeTON(s, receivingHash, key, "usdt.ton", 6, 1000000)
}
func freezeTON(s TONSnapshot, receivingHash string, key SigningKey, method string, decimals int, scale int64) (Message, error) {
	var empty Message
	usd, usdOK := decimal(s.USD, 2)
	amount, amountOK := decimal(s.Amount, decimals)
	addr, addrErr := tonaddress.ParseAddr(s.Recipient)
	digest, hashErr := hex.DecodeString(receivingHash)
	if !usdOK || !amountOK || !identifier(s.ProjectID) || !identifier(s.TradeID) || !externalOrderID(s.OrderID) ||
		!identifier(s.KeyRef) || !identifier(s.KeyVersion) || s.ProjectID != key.ProjectID || s.KeyRef != key.Ref || s.KeyVersion != key.Version ||
		len(key.Secret) > 4096 || !utf8.Valid(key.Secret) || strings.TrimFunc(string(key.Secret), func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }) == "" ||
		addrErr != nil || addr == nil || addr.IsBounceable() || addr.IsTestnetOnly() || addr.Workchain() != 0 || addr.String() != s.Recipient ||
		!tonHash.MatchString(receivingHash) || hashErr != nil || len(digest) != 32 || !nonzeroHex("0x"+receivingHash, 32) ||
		!tonmemo.Valid(s.Memo) || !tonRawDigits.MatchString(s.AmountRaw) {
		return empty, ErrInput
	}
	q, ok := new(big.Rat).SetString(amount)
	if !ok {
		return empty, ErrInput
	}
	q.Mul(q, big.NewRat(scale, 1))
	if !q.IsInt() || q.Num().String() != s.AmountRaw || q.Num().BitLen() > 120 {
		return empty, ErrInput
	}
	if _, err := destination(s.Destination); err != nil {
		return empty, err
	}
	body, err := paidwire.TON(paidwire.Payment{
		TradeID: s.TradeID, OrderID: s.OrderID, USD: usd, Actual: amount,
		Recipient: s.Recipient, TxID: receivingHash,
	}, paidwire.TONFields{Method: method, AmountRaw: s.AmountRaw, Memo: s.Memo, Decimals: decimals}, key.Secret)
	if err != nil {
		return empty, ErrInput
	}
	return Message{ProjectID: s.ProjectID, TradeID: s.TradeID, Destination: s.Destination, KeyRef: s.KeyRef, KeyVersion: s.KeyVersion, Body: body}, nil
}
