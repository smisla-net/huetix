package fiatorder

import (
	"errors"
	"regexp"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

const CheckoutSchemaV2 = "huetix-fixed-checkout-v2"

var ErrInvalidCheckoutV2 = errors.New("invalid saved fiat checkout terms")

var checkoutTradeID = regexp.MustCompile("^[A-Za-z0-9]{18}$")
var checkoutRecipient = regexp.MustCompile("^0x[0-9a-f]{40}$")

// CheckoutRowV2 is one already authorized, project-bound persisted order.
// Status is the existing order state (or stock expiry projection), not
// evidence supplied by the buyer, source, quote or notification ACK.
type CheckoutRowV2 struct {
	TradeID, Method, Recipient, PayableRaw, Status string
	CreatedAt, ExpiresAt                           time.Time
}

// CheckoutV2 is an explicit buyer projection, not the private quote DTO.
// Money and all crypto quantities are exact strings. No note, key, actor,
// evidence reference or private policy revision belongs on the buyer wire.
type CheckoutV2 struct {
	Schema        string              `json:"schema"`
	TradeID       string              `json:"trade_id"`
	Status        string              `json:"status"`
	Method        string              `json:"trade_type"`
	ChainID       uint64              `json:"chain_id"`
	TokenContract string              `json:"token_contract"`
	Asset         string              `json:"asset"`
	AssetDecimals int                 `json:"asset_decimals"`
	Fiat          fiatamount.Currency `json:"fiat"`
	Money         string              `json:"money"`
	Minor         string              `json:"minor"`
	Scale         uint8               `json:"scale"`
	Rate          string              `json:"rate"`
	RateUnit      string              `json:"rate_unit"`
	Recipient     string              `json:"recipient"`
	ActualAmount  string              `json:"actual_amount"`
	PayableRaw    string              `json:"actual_amount_raw"`
	CreatedAt     time.Time           `json:"created_at_utc"`
	ExpiresAt     time.Time           `json:"expired_at_utc"`
}

// ProjectCheckoutV2 joins saved order fields to saved validated terms. It
// neither obtains a quote nor decides that a network transfer was paid.
// The quote's admission timestamp and the stock inclusion second are
// deliberately distinct; both were derived from the original DB clock sample.
func ProjectCheckoutV2(row CheckoutRowV2, terms FixedTerms) (CheckoutV2, error) {
	v := terms.DTO()
	if v.Schema != FixedTermsSchemaV1 || v.Original.Currency != fiatamount.RUB || row.Method != v.Pair.Method ||
		!checkoutTradeID.MatchString(row.TradeID) || !checkoutRecipient.MatchString(row.Recipient) ||
		row.Recipient == "0x0000000000000000000000000000000000000000" || row.Recipient == v.Pair.TokenContract ||
		row.PayableRaw == "" || row.PayableRaw != v.Allocation.PayableRaw {
		return CheckoutV2{}, ErrInvalidCheckoutV2
	}
	created, expires := row.CreatedAt.UTC(), row.ExpiresAt.UTC()
	if !validTime(created) || !validTime(expires) || !created.Equal(v.IssuedAt.Truncate(time.Second)) ||
		!expires.Equal(created.Add(1200*time.Second)) {
		return CheckoutV2{}, ErrInvalidCheckoutV2
	}
	switch row.Status {
	case "waiting", "paid", "expired", "cancelled":
	default:
		return CheckoutV2{}, ErrInvalidCheckoutV2
	}
	return CheckoutV2{
		Schema: CheckoutSchemaV2, TradeID: row.TradeID, Status: row.Status,
		Method: v.Pair.Method, ChainID: v.Pair.ChainID, TokenContract: v.Pair.TokenContract, Asset: "USDT", AssetDecimals: v.Pair.Decimals,
		Fiat: v.Original.Currency, Money: v.Original.Decimal, Minor: v.Original.Minor, Scale: v.Original.Scale,
		Rate: v.Evidence.FiatPerAsset, RateUnit: "RUB/USDT", Recipient: row.Recipient,
		ActualAmount: v.Allocation.PayableAsset, PayableRaw: v.Allocation.PayableRaw, CreatedAt: created, ExpiresAt: expires,
	}, nil
}
