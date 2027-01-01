// Package paidwire encodes the flat EPUSDT paid notifications consumed by
// existing merchants. Settlement validates the payment and its saved delivery
// binding before calling this package.
package paidwire

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

var errBody = errors.New("callback_body_invalid")

// Payment holds the common, already validated flat-profile fields. USD and
// Actual retain the exact decimal representation chosen by the adapter.
type Payment struct {
	TradeID, OrderID, USD, Actual, Recipient, TxID string
}

func BSCUSDT(p Payment, secret []byte) ([]byte, error) {
	return encode(p, secret, nil)
}

func BSCUSDC(p Payment, raw, eventID, contract string, secret []byte) ([]byte, error) {
	return encode(p, secret, []member{
		{"actual_amount_raw", raw},
		{"chain_id", 56},
		{"crypto", "USDC"},
		{"decimals", 18},
		{"event_id", eventID},
		{"network", "bsc"},
		{"token_contract", contract},
		{"trade_type", "usdc.bep20"},
	})
}

func BSCBNB(p Payment, raw, eventID string, secret []byte) ([]byte, error) {
	return encode(p, secret, []member{
		{"actual_amount_raw", raw},
		{"chain_id", 56},
		{"crypto", "BNB"},
		{"decimals", 18},
		{"event_id", eventID},
		{"network", "bsc"},
		{"trade_type", "bsc.bnb"},
	})
}

type TONFields struct {
	Method, AmountRaw, Memo string
	Decimals                int
}

func TON(p Payment, t TONFields, secret []byte) ([]byte, error) {
	return encode(p, secret, []member{
		{"actual_amount_raw", t.AmountRaw},
		{"decimals", t.Decimals},
		{"memo", t.Memo},
		{"network", "ton-mainnet"},
		{"trade_type", t.Method},
	})
}

type TRONFields struct {
	Method, AmountRaw, Contract, EventKind string
	EventIndex                             int
}

func TRON(p Payment, t TRONFields, secret []byte) ([]byte, error) {
	return encode(p, secret, []member{
		{"actual_amount_raw", t.AmountRaw},
		{"decimals", 6},
		{"event_index", strconv.Itoa(t.EventIndex)},
		{"event_kind", t.EventKind},
		{"network", "tron-mainnet"},
		{"token_contract", t.Contract}, // TRX carries an explicit empty string.
		{"trade_type", t.Method},
	})
}

type EthereumFields struct {
	ProjectID, Method, Asset, AmountRaw, Contract, EventID, EventKind string
	Decimals, EventIndex                                              int
}

func Ethereum(p Payment, e EthereumFields, secret []byte) ([]byte, error) {
	fields := []member{
		{"actual_amount_raw", e.AmountRaw},
		{"chain_id", 1},
		{"crypto", e.Asset},
		{"decimals", e.Decimals},
		{"event_id", e.EventID},
		{"event_kind", e.EventKind},
		{"network", "ethereum-mainnet"},
		{"project_id", e.ProjectID},
		{"trade_type", e.Method},
		{"tx_hash", p.TxID},
	}
	if e.Contract == "" {
		// Native ETH carries a null contract and has no receipt index.
		fields = append(fields, member{"token_contract", nil})
	} else {
		fields = append(fields, member{"token_contract", e.Contract}, member{"event_index", strconv.Itoa(e.EventIndex)})
	}
	return encode(p, secret, fields)
}

type UTXOFields struct {
	ProjectID, Network, Method, Asset, AmountRaw, EventID string
	Vout                                                  uint32
}

func UTXO(p Payment, u UTXOFields, secret []byte) ([]byte, error) {
	return encode(p, secret, []member{
		{"actual_amount_raw", u.AmountRaw},
		{"crypto", u.Asset},
		{"decimals", 8},
		{"event_id", u.EventID},
		{"network", u.Network},
		{"project_id", u.ProjectID},
		{"trade_type", u.Method},
		{"tx_hash", p.TxID},
		{"vout", strconv.FormatUint(uint64(u.Vout), 10)},
	})
}

// Only the paid profile encoders above can add a member. Its concrete scalar
// type determines both the JSON representation and the authenticated text.
type member struct {
	name  string
	value any
}

func encode(p Payment, secret []byte, profile []member) ([]byte, error) {
	fields := append([]member{
		{"actual_amount", p.Actual},
		{"amount", json.Number(p.USD)},
		{"block_transaction_id", p.TxID},
		{"order_id", p.OrderID},
		{"status", 2},
		{"token", p.Recipient},
		{"trade_id", p.TradeID},
	}, profile...)
	slices.SortFunc(fields, func(a, b member) int { return strings.Compare(a.name, b.name) })

	wire := make(map[string]any, len(fields)+1)
	var auth strings.Builder
	for _, f := range fields {
		wire[f.name] = f.value
		var text string
		switch v := f.value.(type) {
		case nil:
			continue
		case string:
			if v == "" {
				continue
			}
			text = v
		case json.Number:
			if v == "" {
				return nil, errBody
			}
			text = v.String()
		case int:
			text = strconv.Itoa(v)
		default:
			return nil, errBody
		}
		if auth.Len() != 0 {
			auth.WriteByte('&')
		}
		auth.WriteString(f.name)
		auth.WriteByte('=')
		auth.WriteString(text)
	}

	// Use the digest defined by the existing flat merchant protocol.
	digest := md5.New()
	digest.Write([]byte(auth.String()))
	digest.Write(secret)
	wire["signature"] = hex.EncodeToString(digest.Sum(nil))

	body, err := json.Marshal(wire)
	if err != nil || len(body) > 4096 {
		return nil, errBody
	}
	return body, nil
}
