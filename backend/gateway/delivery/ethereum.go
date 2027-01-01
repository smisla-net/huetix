package delivery

import (
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
)

// EthereumSnapshot is an immutable invoice plus its already verified chain-1
// receipt. EventIndex is the ordinal in the entire receipt.logs, not the block
// logIndex or position after filtering. Native uses -1, never a log ordinal.
type EthereumSnapshot struct {
	ProjectID, TradeID, OrderID, Destination, KeyRef, KeyVersion, USD string
	Method, Contract, Recipient, Amount, AmountRaw, TxID, EventKind   string
	EventIndex                                                        int
}

// FreezeEthereum serializes the epusdt-ethereum-v1 body once, inside settlement.
// Existing callback dialects and retry bytes are not read or modified.
func FreezeEthereum(s EthereumSnapshot, key SigningKey) (Message, error) {
	var z Message
	const usdt = "0xdac17f958d2ee523a2206206994597c13d831ec7"
	const usdc = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
	usd, ok := decimal(s.USD, 2)
	if !ok || !identifier(s.ProjectID) || !identifier(s.TradeID) || !externalOrderID(s.OrderID) ||
		!identifier(s.KeyRef) || !identifier(s.KeyVersion) || s.ProjectID != key.ProjectID || s.KeyRef != key.Ref || s.KeyVersion != key.Version ||
		len(key.Secret) > 4096 || !utf8.Valid(key.Secret) || strings.TrimFunc(string(key.Secret), func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }) == "" ||
		!nonzeroHex(s.Recipient, 20) || strings.HasPrefix(strings.ToLower(s.Recipient), "0x"+strings.Repeat("0", 36)) ||
		strings.EqualFold(s.Recipient, usdt) || strings.EqualFold(s.Recipient, usdc) ||
		!nonzeroHex(s.TxID, 32) || strings.ToLower(s.TxID) != s.TxID {
		return z, ErrInput
	}
	if _, err := destination(s.Destination); err != nil {
		return z, err
	}
	scale := 6
	var crypto string
	eventID := "ethereum-mainnet:" + s.TxID + ":" + s.EventKind
	switch s.Method {
	case "usdt.erc20", "usdc.erc20":
		want := usdt
		crypto = "USDT"
		if s.Method == "usdc.erc20" {
			want = usdc
			crypto = "USDC"
		}
		if s.Contract != want || s.EventKind != "erc20_log" || s.EventIndex < 0 || s.EventIndex > 2147483647 {
			return z, ErrInput
		}
		eventID += ":" + strconv.Itoa(s.EventIndex)
	case "ethereum.eth":
		if s.Contract != "" || s.EventKind != "native_transfer" || s.EventIndex != -1 {
			return z, ErrInput
		}
		crypto = "ETH"
		scale = 18
	default:
		return z, ErrInput
	}
	// Use integer decimal scaling. Require canonical raw units and exact
	// agreement with the saved display string without floating point.
	if _, ok := decimal(s.Amount, scale); !ok || !(len(s.AmountRaw) > 0 && len(s.AmountRaw) <= 78) {
		return z, ErrInput
	}
	parts := strings.SplitN(s.Amount, ".", 2)
	frac := ""
	if len(parts) == 2 {
		frac = parts[1]
	}
	digits := strings.TrimLeft(parts[0]+frac+strings.Repeat("0", scale-len(frac)), "0")
	n, ok := new(big.Int).SetString(digits, 10)
	if !ok || n.Sign() <= 0 || n.BitLen() > 256 || digits != s.AmountRaw {
		return z, ErrInput
	}
	body, err := paidwire.Ethereum(paidwire.Payment{
		TradeID: s.TradeID, OrderID: s.OrderID, USD: usd, Actual: s.Amount,
		Recipient: s.Recipient, TxID: s.TxID,
	}, paidwire.EthereumFields{
		ProjectID: s.ProjectID, Method: s.Method, Asset: crypto, AmountRaw: s.AmountRaw,
		Contract: s.Contract, EventID: eventID, EventKind: s.EventKind, Decimals: scale, EventIndex: s.EventIndex,
	}, key.Secret)
	if err != nil {
		return z, ErrInput
	}
	return Message{ProjectID: s.ProjectID, TradeID: s.TradeID, Destination: s.Destination, KeyRef: s.KeyRef, KeyVersion: s.KeyVersion, Body: body}, nil
}
