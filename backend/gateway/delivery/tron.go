package delivery

import (
	"math/big"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
)

type TRONSnapshot struct {
	ProjectID, TradeID, OrderID, Destination, KeyRef, KeyVersion, USD string
	Method, Contract, Recipient, Amount, AmountRaw, TxID, EventKind   string
	EventIndex                                                        int
}

var (
	tronRawDigits    = regexp.MustCompile(`^[1-9][0-9]{0,77}$`)
	tronAddressShape = regexp.MustCompile(`^T[1-9A-HJ-NP-Za-km-z]{33}$`)
)

func FreezeTRON(s TRONSnapshot, key SigningKey) (Message, error) {
	var empty Message
	usd, usdOK := decimal(s.USD, 2)
	_, amountOK := decimal(s.Amount, 6)
	if !usdOK || !amountOK || !identifier(s.ProjectID) || !identifier(s.TradeID) || !externalOrderID(s.OrderID) ||
		!identifier(s.KeyRef) || !identifier(s.KeyVersion) || s.ProjectID != key.ProjectID || s.KeyRef != key.Ref || s.KeyVersion != key.Version ||
		len(key.Secret) > 4096 || !utf8.Valid(key.Secret) || strings.TrimFunc(string(key.Secret), func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }) == "" ||
		!tronAddressShape.MatchString(s.Recipient) || !tonHash.MatchString(s.TxID) || !nonzeroHex("0x"+s.TxID, 32) ||
		!tronRawDigits.MatchString(s.AmountRaw) || s.EventIndex < 0 || s.EventIndex > 2147483647 {
		return empty, ErrInput
	}
	r, ok := new(big.Rat).SetString(s.Amount)
	if !ok {
		return empty, ErrInput
	}
	r.Mul(r, big.NewRat(1_000_000, 1))
	if !r.IsInt() || r.Num().Sign() <= 0 || r.Num().String() != s.AmountRaw {
		return empty, ErrInput
	}
	switch s.Method {
	case "usdt.trc20":
		if s.Contract != "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t" || s.EventKind != "trc20_log" || r.Num().BitLen() > 256 {
			return empty, ErrInput
		}
	case "tron.trx":
		if s.Contract != "" || s.EventKind != "native_transfer" || s.EventIndex != 0 || !r.Num().IsInt64() {
			return empty, ErrInput
		}
	default:
		return empty, ErrInput
	}
	if _, err := destination(s.Destination); err != nil {
		return empty, err
	}
	body, err := paidwire.TRON(paidwire.Payment{
		TradeID: s.TradeID, OrderID: s.OrderID, USD: usd, Actual: s.Amount,
		Recipient: s.Recipient, TxID: s.TxID,
	}, paidwire.TRONFields{
		Method: s.Method, AmountRaw: s.AmountRaw, Contract: s.Contract,
		EventKind: s.EventKind, EventIndex: s.EventIndex,
	}, key.Secret)
	if err != nil {
		return empty, ErrInput
	}
	return Message{ProjectID: s.ProjectID, TradeID: s.TradeID, Destination: s.Destination, KeyRef: s.KeyRef, KeyVersion: s.KeyVersion, Body: body}, nil
}
