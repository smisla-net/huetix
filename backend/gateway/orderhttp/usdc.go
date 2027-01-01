package orderhttp

import (
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

const usdcNetwork = "bsc"

var (
	usdcRecipient = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	usdcDecimal   = regexp.MustCompile(`^(0|[1-9][0-9]*)(?:\.([0-9]{1,18}))?$`)
	usdcRate      = regexp.MustCompile(`^(0|[1-9][0-9]*)(?:\.[0-9]+)?$`)
)

// The order handlers use these projections for the stored USDC method.
// Dispatch enforces admission and authorization before projection and
// rejects invalid USDC rows without falling back to another method.
type usdcAssetWire struct {
	ChainID       int64  `json:"chain_id"`
	TokenContract string `json:"token_contract"`
	Decimals      int    `json:"decimals"`
}

func usdcAsset(o usdcstore.Invoice) usdcAssetWire {
	return usdcAssetWire{ChainID: o.ChainID, TokenContract: o.Contract, Decimals: o.Decimals}
}

type buyerUSDCInfo struct {
	buyerInfo
	usdcAssetWire
}

func usdcBuyerWire(tradeID string, o usdcstore.Invoice) (buyerUSDCInfo, bool) {
	if o.TradeID != tradeID || !validUSDCInvoice(o) {
		return buyerUSDCInfo{}, false
	}
	return buyerUSDCInfo{
		usdcAssetWire: usdcAsset(o),
		buyerInfo: buyerInfo{
			TradeID: o.TradeID, Status: orderStatus(o.Status), TradeType: o.Method,
			Network: map[string]string{"network": usdcNetwork, "crypto": "USDC", "name": "USDC (BEP20)"},
			Fiat:    "USD", Money: o.PriceUSD, Token: o.Recipient, ActualAmount: o.Amount,
			ActualAmountRaw: o.RawAmount, AmountPolicy: o.AmountPolicy,
			CreatedAt: o.CreatedAt.Unix(), ExpiredAt: o.ExpiresAt.Unix(),
			CreatedAtUTC: o.CreatedAt.UTC().Format(time.RFC3339Nano),
			ExpiredAtUTC: o.ExpiresAt.UTC().Format(time.RFC3339Nano),
		},
	}, true
}

type usdcMerchantOrderWire struct {
	usdcAssetWire
	TradeID         string `json:"trade_id"`
	ExternalOrderID string `json:"external_order_id"`
	TradeType       string `json:"trade_type"`
	Mode            string `json:"mode"`
	Network         string `json:"network"`
	Fiat            string `json:"fiat"`
	Crypto          string `json:"crypto"`
	Money           string `json:"money"`
	Rate            string `json:"rate"`
	RateUnit        string `json:"rate_unit"`
	Address         string `json:"address"`
	Amount          string `json:"amount"`
	AmountRaw       string `json:"amount_raw"`
	AmountPolicy    string `json:"amount_policy"`
	CreatedAt       int64  `json:"created_at"`
	ExpiredAt       int64  `json:"expired_at"`
	Status          int    `json:"status"`
	PaymentURL      string `json:"payment_url"`
	Reselect        bool   `json:"reselect"`
}

func (h *Handler) usdcMerchantWire(project, ref string, o usdcstore.Invoice) (usdcMerchantOrderWire, bool) {
	if o.ProjectID != project || o.ExternalID != ref || !validUSDCInvoice(o) || !h.currentUSDCCheckout(o) {
		return usdcMerchantOrderWire{}, false
	}
	return usdcMerchantOrderWire{
		usdcAssetWire: usdcAsset(o),
		TradeID:       o.TradeID, ExternalOrderID: o.ExternalID, TradeType: o.Method, Mode: "fixed",
		Network: usdcNetwork, Fiat: "USD", Crypto: "USDC", Money: o.PriceUSD,
		Rate: o.RateUSDPerUSDC, RateUnit: "USD/USDC", Address: o.Recipient, Amount: o.Amount,
		AmountRaw: o.RawAmount, AmountPolicy: o.AmountPolicy, CreatedAt: o.CreatedAt.Unix(),
		ExpiredAt: o.ExpiresAt.Unix(), Status: orderStatus(o.Status), PaymentURL: o.PaymentURL,
	}, true
}

type usdcMerchantCreateResponse struct {
	usdcMerchantOrderWire
	ReceivedAmount *string `json:"received_amount"`
}

func (h *Handler) usdcMerchantCreateWire(project, ref string, o usdcstore.Invoice) (usdcMerchantCreateResponse, bool) {
	data, ok := h.usdcMerchantWire(project, ref, o)
	return usdcMerchantCreateResponse{usdcMerchantOrderWire: data}, ok
}

type usdcOwnerCreateWire struct {
	usdcMerchantOrderWire
	CheckoutURL string `json:"checkout_url"`
}

func (h *Handler) usdcOwnerCreate(project, ref string, o usdcstore.Invoice) (usdcOwnerCreateWire, bool) {
	data, ok := h.usdcMerchantWire(project, ref, o)
	if !ok {
		return usdcOwnerCreateWire{}, false
	}
	return usdcOwnerCreateWire{usdcMerchantOrderWire: data, CheckoutURL: data.PaymentURL}, true
}

type usdcOwnerHistoryWire struct {
	ownerHistoryOrder
	ChainID       int64  `json:"chain_id"`
	TokenContract string `json:"token_contract"`
}

// tradeID is always supplied for a detail read and empty only for an already
// scoped list page. No query, pagination or mixed catalog arbitration occurs
// in this serializer. A retired checkout origin does not hide saved history.
func (h *Handler) usdcOwnerHistory(project, tradeID, delivery string, o usdcstore.Invoice) (usdcOwnerHistoryWire, bool) {
	if o.ProjectID != project || (tradeID != "" && o.TradeID != tradeID) || !validUSDCInvoice(o) {
		return usdcOwnerHistoryWire{}, false
	}
	switch {
	case o.Status != "paid" && delivery == "not_started":
	case o.Status == "paid" && (delivery == "pending" || delivery == "retry" || delivery == "acknowledged" ||
		delivery == "stopped" || delivery == "unavailable"):
	default:
		return usdcOwnerHistoryWire{}, false
	}
	var checkoutURL *string
	if h.currentUSDCCheckout(o) {
		checkoutURL = &o.PaymentURL
	}
	return usdcOwnerHistoryWire{
		ChainID: o.ChainID, TokenContract: o.Contract,
		ownerHistoryOrder: ownerHistoryOrder{
			ProjectID: project, ExternalOrderID: o.ExternalID, TradeID: o.TradeID,
			Money: o.PriceUSD, Amount: o.Amount, AmountRaw: o.RawAmount, Address: o.Recipient,
			PaymentState: o.Status, DeliveryState: delivery, CreatedAt: o.CreatedAt.UTC(),
			CheckoutURL: checkoutURL, TradeType: o.Method, Network: usdcNetwork, Crypto: "USDC", Decimals: o.Decimals,
		},
	}, true
}

func (h *Handler) currentUSDCCheckout(o usdcstore.Invoice) bool {
	// CheckoutOrigin has already passed New's trusted-origin validation.
	return h.config.CheckoutOrigin != "" && o.PaymentURL == h.config.CheckoutOrigin+checkoutPrefix+o.TradeID
}

func validUSDCInvoice(o usdcstore.Invoice) bool {
	if o.Method != usdcstore.Method || o.ChainID != orderstore.ChainID || o.Contract != usdcstore.Contract ||
		o.Decimals != usdcstore.Decimals || o.AmountPolicy != usdcstore.AmountPolicy ||
		o.CallbackProfile != usdcstore.CallbackProfile || !projectPattern.MatchString(o.ProjectID) ||
		!validTradeID(o.TradeID) || !validReference(o.ExternalID) || orderStatus(o.Status) == 0 ||
		!validUSD(o.PriceUSD) || o.CreatedAt.IsZero() || !o.ExpiresAt.After(o.CreatedAt) ||
		!usdcRecipient.MatchString(o.Recipient) || o.Recipient == "0x"+strings.Repeat("0", 40) ||
		o.Recipient == usdcstore.Contract || o.Recipient == orderstore.TokenContract ||
		len(o.RateUSDPerUSDC) > 64 || !usdcRate.MatchString(o.RateUSDPerUSDC) ||
		!strings.ContainsAny(o.RateUSDPerUSDC, "123456789") ||
		len(o.Amount) > 80 || len(o.RawAmount) > 78 {
		return false
	}
	parts := usdcDecimal.FindStringSubmatch(o.Amount)
	if parts == nil {
		return false
	}
	// Preserve PostgreSQL's saved decimal spelling in the public views. This
	// comparison checks coherence, it never requotes or rounds the invoice.
	raw := strings.TrimLeft(parts[1]+parts[2]+strings.Repeat("0", o.Decimals-len(parts[2])), "0")
	if raw == "" || raw != o.RawAmount {
		return false
	}
	n, ok := new(big.Int).SetString(raw, 10)
	return ok && n.BitLen() <= 256
}
