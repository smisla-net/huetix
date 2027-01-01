package merchant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	manualFiatPath     = "/api/merchant/v2/order"
	manualFiatSchema   = "huetix-bsc-usdt-checkout-v3"
	legacyRUBSchema    = "huetix-fixed-checkout-v2"
	manualFiatMethod   = "usdt.bep20"
	manualFiatAsset    = "USDT"
	manualFiatContract = "0x55d398326f99059ff775485246999027b3197955"
	manualFiatChainID  = 56
	manualFiatDecimals = 18
	manualFiatMaxRaw   = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
	manualZeroAddress  = "0x0000000000000000000000000000000000000000"

	// ManualPaidV3Profile is not the callback profile for legacy USD or historical RUB.
	ManualPaidV3Profile = "huetix-paid-v3"
	// LegacyRUBPaidV2Profile identifies the historical fixed-RUB callback.
	LegacyRUBPaidV2Profile = "huetix-paid-v2"
)

var (
	manualRecipient = regexp.MustCompile("^0x[0-9a-f]{40}$")
	manualStamp     = regexp.MustCompile("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")
)

// ManualFiatClient creates and reads v2 fixed-rate BSC USDT invoices.
// Each operation explicitly chooses a profile.
type ManualFiatClient struct {
	wire *Client
}

func (ManualFiatClient) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "merchant.ManualFiatClient(configured)")
}

// NewManualFiatClient uses the same exact HTTPS origin and project bearer
// restrictions as NewClient, with no redirects, retries, cookies, or proxy env.
func NewManualFiatClient(checkoutOrigin, token string, options ...ClientOptions) (*ManualFiatClient, error) {
	wire, err := NewClient(checkoutOrigin, token, options...)
	if err != nil {
		return nil, err
	}
	return &ManualFiatClient{wire: wire}, nil
}

// ManualFiatCreateInput is an immutable merchant intent. Reuse the same
// reference, currency, and decimal string after an uncertain POST.
type ManualFiatCreateInput struct {
	ExternalOrderID string
	Fiat            string // exact uppercase configured currency code
	Money           string // positive decimal, no exponent or rounding
}

// ExactFiatAmount is the stored original invoice price, not a conversion or a
// display estimate. Both strings preserve precision irrespective of integer size.
type ExactFiatAmount struct {
	Currency   string
	Decimal    string // canonical at Scale
	MinorUnits string // exact decimal integer, no leading zero
	Scale      int
}

// ExactAssetAmount is the stored on-chain amount in this wire profile.
type ExactAssetAmount struct {
	Asset    string
	Decimal  string // saved invoice amount, exactly two displayed decimal places
	Raw      string // exact on-chain integer
	Decimals int
}

type ManualFiatStatus string

const (
	ManualFiatWaiting   ManualFiatStatus = "waiting"
	ManualFiatPaid      ManualFiatStatus = "paid"
	ManualFiatExpired   ManualFiatStatus = "expired"
	ManualFiatCancelled ManualFiatStatus = "cancelled"
)

// ManualFiatOrder contains v2 checkout-v3 terms, separate from the v1 Order.
// Store the unchanged response before handing PaymentURL to the buyer.
type ManualFiatOrder struct {
	ExternalOrderID string
	TradeID         string
	TradeType       string
	ChainID         int
	TokenContract   string
	Recipient       string
	Original        ExactFiatAmount
	Amount          ExactAssetAmount
	Rate            string
	RateUnit        string
	Status          ManualFiatStatus
	PaymentURL      string
	CreatedAtUTC    string
	ExpiredAtUTC    string
	CallbackProfile string
	Created         *bool // true for a new POST, false on replay, nil for GET
}

// ManualFiatCurrencyFormat is a price format understood by the v2 MANUAL
// client, not evidence that a project can accept this currency.
type ManualFiatCurrencyFormat struct {
	Currency string
	Scale    int // maximum decimal places for an exact input price
}

var manualFiatScales = map[string]int{
	"JPY": 0, "CLP": 0, "VND": 0, "KRW": 0,
	"KWD": 3, "BHD": 3, "OMR": 3,
	"USD": 2, "EUR": 2, "CHF": 2, "GBP": 2, "CNY": 2, "RUB": 2, "UAH": 2, "BYN": 2, "KZT": 2,
	"PLN": 2, "CZK": 2, "NOK": 2, "SEK": 2, "DKK": 2, "AUD": 2, "CAD": 2, "NZD": 2, "SGD": 2, "HKD": 2,
	"INR": 2, "TRY": 2, "AED": 2, "SAR": 2,
}

// ManualFiatCurrencyFormats returns a fresh, code-sorted slice. Filtering or
// editing it cannot change validation, and it makes no server request.
func ManualFiatCurrencyFormats() []ManualFiatCurrencyFormat {
	out := make([]ManualFiatCurrencyFormat, 0, len(manualFiatScales))
	for currency, scale := range manualFiatScales {
		out = append(out, ManualFiatCurrencyFormat{Currency: currency, Scale: scale})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}

func manualFiatScale(fiat string) (int, bool) {
	scale, ok := manualFiatScales[fiat]
	return scale, ok
}

func manualFiatPrice(currency, value string) (ExactFiatAmount, bool) {
	scale, ok := manualFiatScale(currency)
	if !ok || len(value) > 33 || !positiveMoney(wireMoney, value) {
		return ExactFiatAmount{}, false
	}
	whole, frac, dotted := strings.Cut(value, ".")
	if len(whole) > 29 || len(frac) > scale {
		return ExactFiatAmount{}, false
	}
	exact := whole
	if scale > 0 {
		frac += strings.Repeat("0", scale-len(frac))
		exact += "." + frac
	} else if dotted {
		return ExactFiatAmount{}, false
	}
	return ExactFiatAmount{Currency: currency, Decimal: exact, MinorUnits: strings.TrimLeft(whole+frac, "0"), Scale: scale}, true
}

func manualAssetPrice(value, raw string) (ExactAssetAmount, bool) {
	if len(value) > 80 || !positiveMoney(wireMoney, value) || len(raw) > len(manualFiatMaxRaw) ||
		(len(raw) == len(manualFiatMaxRaw) && raw > manualFiatMaxRaw) {
		return ExactAssetAmount{}, false
	}
	whole, frac, _ := strings.Cut(value, ".")
	if len(frac) != 2 || strings.TrimLeft(whole+frac, "0")+strings.Repeat("0", manualFiatDecimals-2) != raw {
		return ExactAssetAmount{}, false
	}
	return ExactAssetAmount{Asset: manualFiatAsset, Decimal: value, Raw: raw, Decimals: manualFiatDecimals}, true
}

func manualWireInt(value any, expected int) bool {
	n, ok := value.(json.Number)
	return ok && n.String() == strconv.Itoa(expected)
}

func manualAddressOK(value string) bool {
	return manualRecipient.MatchString(value) && value != manualFiatContract && value != manualZeroAddress
}

func manualTimestamps(issued, expires string) bool {
	if !manualStamp.MatchString(issued) || !manualStamp.MatchString(expires) ||
		issued[:4] == "0000" || expires[:4] == "0000" {
		return false
	}
	a, errA := time.Parse(time.RFC3339, issued)
	b, errB := time.Parse(time.RFC3339, expires)
	return errA == nil && errB == nil && b.Sub(a) == 20*time.Minute
}

func decodeManualFiat(raw any, origin, ref string, created *bool, intent *ExactFiatAmount, legacyRUB bool) (ManualFiatOrder, bool) {
	schema, profile := manualFiatSchema, ManualPaidV3Profile
	if legacyRUB {
		schema, profile = legacyRUBSchema, LegacyRUBPaidV2Profile
	}
	d, ok := raw.(map[string]any)
	if !ok {
		return ManualFiatOrder{}, false
	}
	str := func(k string) string { s, _ := d[k].(string); return s }
	original, priceOK := manualFiatPrice(str("fiat"), str("money"))
	asset, assetOK := manualAssetPrice(str("actual_amount"), str("actual_amount_raw"))
	trade, address, rate := str("trade_id"), str("recipient"), str("rate")
	issued, expiry := str("created_at_utc"), str("expired_at_utc")
	rateUnit := original.Currency + "/USDT"
	status := ManualFiatStatus(str("status"))
	switch status {
	case ManualFiatWaiting, ManualFiatPaid, ManualFiatExpired, ManualFiatCancelled:
	default:
		return ManualFiatOrder{}, false
	}
	if !priceOK || !assetOK || (legacyRUB && original.Currency != "RUB") || original.Decimal != str("money") || original.MinorUnits != str("minor") ||
		(intent != nil && *intent != original) ||
		!manualWireInt(d["scale"], original.Scale) || !manualWireInt(d["chain_id"], manualFiatChainID) ||
		!manualWireInt(d["asset_decimals"], manualFiatDecimals) ||
		str("schema") != schema || str("external_order_id") != ref ||
		str("trade_type") != manualFiatMethod || str("token_contract") != manualFiatContract ||
		str("asset") != manualFiatAsset || str("rate_unit") != rateUnit || str("callback_profile") != profile ||
		!wireTradeID.MatchString(trade) || str("payment_url") != origin+"/pay/checkout/"+trade ||
		!manualAddressOK(address) || len(rate) > 66 || !positiveMoney(wireMoney, rate) ||
		!manualTimestamps(issued, expiry) || (created != nil && *created && status != ManualFiatWaiting) {
		return ManualFiatOrder{}, false
	}
	return ManualFiatOrder{
		ExternalOrderID: ref, TradeID: trade, TradeType: manualFiatMethod, ChainID: manualFiatChainID,
		TokenContract: manualFiatContract, Recipient: address, Original: original, Amount: asset,
		Rate: rate, RateUnit: rateUnit, Status: status, PaymentURL: str("payment_url"), CreatedAtUTC: issued,
		ExpiredAtUTC: expiry, CallbackProfile: profile, Created: created,
	}, true
}

type manualFiatPost struct {
	ExternalOrderID string `json:"external_order_id"`
	TradeType       string `json:"trade_type"`
	Fiat            string `json:"fiat"`
	Money           string `json:"money"`
}

// CreateOrder submits exactly one v2 POST under the project's create scope.
func (c *ManualFiatClient) CreateOrder(ctx context.Context, in ManualFiatCreateInput) (ManualFiatOrder, error) {
	return c.createOrder(ctx, in, false)
}

// CreateLegacyRUBOrder is for installations explicitly configured for the fixed-RUB v2 profile.
func (c *ManualFiatClient) CreateLegacyRUBOrder(ctx context.Context, ref, money string) (ManualFiatOrder, error) {
	return c.createOrder(ctx, ManualFiatCreateInput{ExternalOrderID: ref, Fiat: "RUB", Money: money}, true)
}

func (c *ManualFiatClient) createOrder(ctx context.Context, in ManualFiatCreateInput, legacyRUB bool) (ManualFiatOrder, error) {
	if ctx == nil || c == nil || c.wire == nil || c.wire.http == nil {
		return ManualFiatOrder{}, errors.New("client and context are required")
	}
	if !validRef(in.ExternalOrderID) {
		return ManualFiatOrder{}, errors.New("invalid external order ID")
	}
	price, ok := manualFiatPrice(in.Fiat, in.Money)
	if !ok {
		return ManualFiatOrder{}, errors.New("invalid exact MANUAL currency or amount")
	}
	body, err := json.Marshal(manualFiatPost{in.ExternalOrderID, manualFiatMethod, in.Fiat, in.Money})
	if err != nil || len(body) > 2048 {
		return ManualFiatOrder{}, errors.New("order request exceeds the Merchant API limit")
	}
	return c.request(ctx, http.MethodPost, manualFiatPath, in.ExternalOrderID, body, &price, legacyRUB)
}

// GetOrder reads a saved v2 checkout-v3 invoice. A legacy response is an error,
// not a reason to try v1. A reported Paid is not a merchant credit or ACK.
func (c *ManualFiatClient) GetOrder(ctx context.Context, ref string) (ManualFiatOrder, error) {
	return c.getOrder(ctx, ref, false)
}

// GetLegacyRUBOrder reads a saved fixed-RUB v2 invoice with the paid-v2 profile.
func (c *ManualFiatClient) GetLegacyRUBOrder(ctx context.Context, ref string) (ManualFiatOrder, error) {
	return c.getOrder(ctx, ref, true)
}

// ConfirmProject confirms read access to the expected project.
func (c *ManualFiatClient) ConfirmProject(ctx context.Context, expectedProjectID string) error {
	if c == nil {
		return errors.New("client is required")
	}
	return c.wire.ConfirmProject(ctx, expectedProjectID)
}

func (c *ManualFiatClient) getOrder(ctx context.Context, ref string, legacyRUB bool) (ManualFiatOrder, error) {
	if ctx == nil || c == nil || c.wire == nil || c.wire.http == nil {
		return ManualFiatOrder{}, errors.New("client and context are required")
	}
	if !validRef(ref) {
		return ManualFiatOrder{}, errors.New("invalid external order ID")
	}
	path := manualFiatPath + "?" + url.Values{"external_order_id": {ref}}.Encode()
	return c.request(ctx, http.MethodGet, path, ref, nil, nil, legacyRUB)
}

func (c *ManualFiatClient) request(ctx context.Context, verb, path, ref string, raw []byte, intent *ExactFiatAmount, legacyRUB bool) (ManualFiatOrder, error) {
	reply, err := c.wire.exchange(ctx, verb, path, raw)
	if err != nil {
		return ManualFiatOrder{}, err
	}
	post := verb == http.MethodPost
	var created *bool
	if post {
		state := reply.status == http.StatusCreated
		created = &state
	}
	order, ok := decodeManualFiat(reply.data, c.wire.origin, ref, created, intent, legacyRUB)
	if !ok {
		return ManualFiatOrder{}, reply.invalid("invalid_manual_fiat_order", post)
	}
	return order, nil
}
