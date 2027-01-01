package delivery

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/linkv2"
)

const linkV2Profile = linkv2.Format

var (
	linkV2OrderID   = regexp.MustCompile(`^paylink2:[0-9a-f]{32}$`)
	linkV2EventID   = regexp.MustCompile(`^[0-9A-Za-z:._-]{1,224}$`)
	linkV2RawAmount = regexp.MustCompile(`^[1-9][0-9]{0,77}$`)
)

// LinkV2Payment carries the exact event identity and base-unit amount already
// verified by the rail. The callback projection never changes payment state.
type LinkV2Payment struct {
	EventID, ExternalID, Method, USD, RawAmount, TxID string
}

// OverlayLinkV2 keeps the ordinary callback bytes for every unrelated
// payment. A routed payment must use the saved link terms and freeze its own
// single message inside the same transaction as the ordinary settlement.
func OverlayLinkV2(ctx context.Context, tx *sql.Tx, ordinary Message, paid LinkV2Payment) (Message, error) {
	return overlayLinkV2(ctx, tx, ordinary, paid, linkv2.ForSettlement)
}

type linkV2TermsReader func(context.Context, *sql.Tx, string, string, string, string, string) (linkv2.Terms, bool, error)

func overlayLinkV2(ctx context.Context, tx *sql.Tx, ordinary Message, paid LinkV2Payment, load linkV2TermsReader) (Message, error) {
	if !linkV2OrderID.MatchString(paid.ExternalID) {
		return ordinary, nil
	}
	terms, routed, err := load(ctx, tx, ordinary.ProjectID, ordinary.TradeID, paid.ExternalID, paid.Method, paid.USD)
	if err != nil {
		return Message{}, err
	}
	if !routed {
		return ordinary, nil
	}
	return freezeLinkV2(ordinary.ProjectID, ordinary.TradeID, paid, terms)
}

type linkV2Payload struct {
	Version    string       `json:"version"`
	EventID    string       `json:"event_id"`
	ProjectID  string       `json:"project_id"`
	TradeID    string       `json:"trade_id"`
	ExternalID string       `json:"external_order_id"`
	Reference  string       `json:"reference"`
	Status     string       `json:"status"`
	Method     string       `json:"method"`
	Amount     string       `json:"actual_amount"`
	RawAmount  string       `json:"actual_amount_raw"`
	Decimals   int          `json:"decimals"`
	TxID       string       `json:"txid"`
	Quote      linkv2.Quote `json:"quote"`
}

func freezeLinkV2(project, trade string, paid LinkV2Payment, terms linkv2.Terms) (Message, error) {
	size, ok := linkV2Decimals(paid.Method)
	if !ok || !identifier(project) || !identifier(trade) || !linkV2OrderID.MatchString(paid.ExternalID) ||
		!linkV2EventID.MatchString(paid.EventID) || !externalOrderID(terms.Reference) || !identifier(terms.KeyVersion) ||
		len(terms.SigningKey) > 4096 || !utf8.ValidString(terms.SigningKey) || strings.TrimSpace(terms.SigningKey) == "" ||
		strings.IndexFunc(terms.SigningKey, unicode.IsControl) >= 0 || terms.Quote.Validate() != nil {
		return Message{}, ErrInput
	}
	usd, usdOK := decimal(paid.USD, 2)
	quoteUSD, quoteOK := decimal(terms.Quote.USD, 2)
	if !usdOK || !quoteOK || usd != quoteUSD {
		return Message{}, ErrInput
	}
	hash := strings.TrimPrefix(paid.TxID, "0x")
	if !utxoTx.MatchString(hash) || !nonzeroHex("0x"+hash, 32) {
		return Message{}, ErrInput
	}
	if _, err := destination(terms.Destination); err != nil {
		return Message{}, err
	}
	amount, ok := formatLinkV2Amount(paid.RawAmount, size)
	if !ok {
		return Message{}, ErrInput
	}

	payload, err := json.Marshal(linkV2Payload{
		Version: linkV2Profile, EventID: paid.EventID, ProjectID: project, TradeID: trade,
		ExternalID: paid.ExternalID, Reference: terms.Reference, Status: "paid", Method: paid.Method,
		Amount: amount, RawAmount: paid.RawAmount, Decimals: size, TxID: paid.TxID, Quote: terms.Quote.Published(),
	})
	if err != nil {
		return Message{}, ErrInput
	}
	// Receivers authenticate the exact raw JSON payload value, prefixed by
	// "huetix-paylink-v2" and a NUL byte. Parsing then reserializing may
	// change the signed bytes. The immutable outbox retains those bytes.
	mac := hmac.New(sha256.New, []byte(terms.SigningKey))
	mac.Write([]byte(linkV2Profile + "\x00"))
	mac.Write(payload)
	wire, err := json.Marshal(struct {
		Payload   json.RawMessage `json:"payload"`
		Signature string          `json:"signature"`
	}{Payload: payload, Signature: hex.EncodeToString(mac.Sum(nil))})
	if err != nil || len(wire) > 4096 {
		return Message{}, ErrInput
	}
	return Message{ProjectID: project, TradeID: trade, Destination: terms.Destination, KeyRef: linkV2Profile, KeyVersion: terms.KeyVersion, Body: wire}, nil
}

func linkV2Decimals(method string) (int, bool) {
	switch method {
	case "usdt.bep20", "usdc.bep20", "bsc.bnb", "ethereum.eth":
		return 18, true
	case "ton.gram":
		return 9, true
	case "bitcoin.btc", "litecoin.ltc":
		return 8, true
	case "usdt.ton", "usdt.erc20", "usdc.erc20", "usdt.trc20", "tron.trx":
		return 6, true
	default:
		return 0, false
	}
}

func formatLinkV2Amount(raw string, scale int) (string, bool) {
	if !linkV2RawAmount.MatchString(raw) {
		return "", false
	}
	if n, ok := new(big.Int).SetString(raw, 10); !ok || n.BitLen() > 256 {
		return "", false
	}
	digits := strings.Repeat("0", max(0, scale+1-len(raw))) + raw
	split := len(digits) - scale
	return strings.TrimRight(strings.TrimRight(digits[:split]+"."+digits[split:], "0"), "."), true
}
