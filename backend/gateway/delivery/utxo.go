package delivery

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
)

// FreezeUTXO receives the invoice's original callback version and a selected
// output, never current project settings or a transaction-wide amount.
type UTXOSnapshot struct {
	Project, Trade, External, URL, Version, USD, Address, Network, TxID string
	Vout                                                                uint32
	Atoms                                                               int64
}

func FreezeUTXO(s UTXOSnapshot, key SigningKey) (Message, error) {
	usd, ok := decimal(s.USD, 2)
	if !ok || !identifier(s.Project) || !identifier(s.Trade) || !externalOrderID(s.External) || s.Project != key.ProjectID ||
		key.Ref != "project-callback" || s.Version != key.Version || !identifier(s.Version) || len(key.Secret) < 16 || len(key.Secret) > 4096 ||
		!utf8.Valid(key.Secret) || strings.TrimSpace(string(key.Secret)) == "" || !utxoTx.MatchString(s.TxID) || s.TxID == strings.Repeat("0", 64) || s.Atoms <= 0 || !identifier(s.Address) {
		return Message{}, ErrInput
	}
	if _, err := destination(s.URL); err != nil {
		return Message{}, err
	}
	var method, asset string
	switch s.Network {
	case "bitcoin:main", "bitcoin:regtest":
		if s.Atoms > 2100000000000000 {
			return Message{}, ErrInput
		}
		method, asset = "bitcoin.btc", "BTC"
	case "litecoin:main", "litecoin:regtest":
		if s.Atoms > 8400000000000000 {
			return Message{}, ErrInput
		}
		method, asset = "litecoin.ltc", "LTC"
	default:
		return Message{}, ErrInput
	}
	raw := strconv.FormatInt(s.Atoms, 10)
	digits := strings.Repeat("0", max(0, 9-len(raw))) + raw
	split := len(digits) - 8
	amount := strings.TrimRight(strings.TrimRight(digits[:split]+"."+digits[split:], "0"), ".")
	index := strconv.FormatUint(uint64(s.Vout), 10)
	wire, err := paidwire.UTXO(paidwire.Payment{
		TradeID: s.Trade, OrderID: s.External, USD: usd, Actual: amount, Recipient: s.Address, TxID: s.TxID,
	}, paidwire.UTXOFields{
		ProjectID: s.Project, Network: s.Network, Method: method, Asset: asset, AmountRaw: raw,
		EventID: s.Network + ":" + s.TxID + ":" + index, Vout: s.Vout,
	}, key.Secret)
	if err != nil {
		return Message{}, ErrInput
	}
	return Message{ProjectID: s.Project, TradeID: s.Trade, Destination: s.URL, KeyRef: key.Ref, KeyVersion: s.Version, Body: wire}, nil
}

var utxoTx = regexp.MustCompile("^[0-9a-f]{64}$")
