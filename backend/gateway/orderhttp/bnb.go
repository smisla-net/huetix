package orderhttp

import (
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const (
	bnbWireNetwork = "bsc"
	bnbWireScale   = 18
)

var (
	bnbWireAddress = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	bnbWireDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)(?:\.([0-9]{1,18}))?$`)
	bnbWireRate    = regexp.MustCompile(`^(0|[1-9][0-9]*)(?:\.[0-9]+)?$`)
)

// These are staged projections of an authenticated, typed storage result.
// They do not mount routes or choose a reader. The dispatcher must select
// the persisted method before querying any old chain-56 ERC-20 projection.
type bnbAssetWire struct {
	ChainID       int64   `json:"chain_id"`
	TokenContract *string `json:"token_contract"`
	Decimals      int     `json:"decimals"`
}

func bnbAsset(o bnbstore.Invoice) bnbAssetWire {
	return bnbAssetWire{ChainID: o.ChainID, Decimals: bnbWireScale} // native: explicit JSON null contract
}

type buyerBNBInfo struct {
	buyerInfo
	bnbAssetWire
}

func bnbBuyerWire(tradeID string, o bnbstore.Invoice) (buyerBNBInfo, bool) {
	if o.TradeID != tradeID || !validBNBInvoice(o) {
		return buyerBNBInfo{}, false
	}
	return buyerBNBInfo{bnbAssetWire: bnbAsset(o), buyerInfo: buyerInfo{
		TradeID: o.TradeID, Status: orderStatus(o.Status), TradeType: o.Method,
		Network: map[string]string{"network": bnbWireNetwork, "crypto": "BNB", "name": "BNB (BSC)"},
		Fiat:    "USD", Money: o.Terms.PriceUSD, Token: o.Recipient,
		ActualAmount: o.Amount.PayableBNB, ActualAmountRaw: o.Amount.PayableWei, AmountPolicy: o.Terms.AmountPolicy,
		CreatedAt: o.CreatedAt.Unix(), ExpiredAt: o.ExpiresAt.Unix(),
		CreatedAtUTC: o.CreatedAt.UTC().Format(time.RFC3339Nano),
		ExpiredAtUTC: o.ExpiresAt.UTC().Format(time.RFC3339Nano),
	}}, true
}

type bnbMerchantOrderWire struct {
	bnbAssetWire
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

func (h *Handler) bnbMerchantWire(project, ref string, o bnbstore.Invoice) (bnbMerchantOrderWire, bool) {
	if o.ProjectID != project || o.ExternalOrderID != ref || !validBNBInvoice(o) || !h.currentBNBCheckout(o) {
		return bnbMerchantOrderWire{}, false
	}
	return bnbMerchantOrderWire{
		bnbAssetWire: bnbAsset(o), TradeID: o.TradeID, ExternalOrderID: o.ExternalOrderID, TradeType: o.Method,
		Mode: "fixed", Network: bnbWireNetwork, Fiat: "USD", Crypto: "BNB", Money: o.Terms.PriceUSD, Rate: o.Terms.RateUSDPerBNB,
		RateUnit: "USD/BNB", Address: o.Recipient, Amount: o.Amount.PayableBNB, AmountRaw: o.Amount.PayableWei,
		AmountPolicy: o.Terms.AmountPolicy, CreatedAt: o.CreatedAt.Unix(), ExpiredAt: o.ExpiresAt.Unix(),
		Status: orderStatus(o.Status), PaymentURL: o.PaymentURL,
	}, true
}

type bnbMerchantCreateResponse struct {
	bnbMerchantOrderWire
	ReceivedAmount *string `json:"received_amount"`
}

func (h *Handler) bnbMerchantCreateWire(project, ref string, o bnbstore.Invoice) (bnbMerchantCreateResponse, bool) {
	data, ok := h.bnbMerchantWire(project, ref, o)
	return bnbMerchantCreateResponse{bnbMerchantOrderWire: data}, ok
}

type bnbOwnerCreateWire struct {
	bnbMerchantOrderWire
	CheckoutURL string `json:"checkout_url"`
}

func (h *Handler) bnbOwnerCreate(project, ref string, o bnbstore.Invoice) (bnbOwnerCreateWire, bool) {
	data, ok := h.bnbMerchantWire(project, ref, o)
	if !ok {
		return bnbOwnerCreateWire{}, false
	}
	return bnbOwnerCreateWire{bnbMerchantOrderWire: data, CheckoutURL: data.PaymentURL}, true
}

type bnbOwnerHistoryWire struct {
	ownerHistoryOrder
	ChainID       int64   `json:"chain_id"`
	TokenContract *string `json:"token_contract"`
}

// exactTrade is empty for a previously authorized list page only. The
// shared reader must still enforce project/cursor scope before paging, and
// detail attaches verified effect evidence separately (native tx hash only).
func (h *Handler) bnbOwnerHistory(project, exactTrade, delivery string, o bnbstore.Invoice) (bnbOwnerHistoryWire, bool) {
	if o.ProjectID != project || (exactTrade != "" && o.TradeID != exactTrade) || !validBNBInvoice(o) {
		return bnbOwnerHistoryWire{}, false
	}
	switch {
	case o.Status != "paid" && delivery == "not_started":
	case o.Status == "paid" && (delivery == "pending" || delivery == "retry" || delivery == "acknowledged" ||
		delivery == "stopped" || delivery == "unavailable"):
	default:
		return bnbOwnerHistoryWire{}, false
	}
	var checkoutURL *string
	if h.currentBNBCheckout(o) {
		checkoutURL = &o.PaymentURL // preserve history even if its URL has been retired
	}
	return bnbOwnerHistoryWire{ChainID: o.ChainID, ownerHistoryOrder: ownerHistoryOrder{
		ProjectID: project, ExternalOrderID: o.ExternalOrderID, TradeID: o.TradeID,
		Money: o.Terms.PriceUSD, Amount: o.Amount.PayableBNB, AmountRaw: o.Amount.PayableWei, Address: o.Recipient,
		PaymentState: o.Status, DeliveryState: delivery, CreatedAt: o.CreatedAt.UTC(),
		CheckoutURL: checkoutURL, TradeType: o.Method, Network: bnbWireNetwork, Crypto: "BNB", Decimals: bnbWireScale,
	}}, true
}

func (h *Handler) currentBNBCheckout(o bnbstore.Invoice) bool {
	// The configured checkout origin must already pass Handler.New.
	return h.config.CheckoutOrigin != "" && o.PaymentURL == h.config.CheckoutOrigin+checkoutPrefix+o.TradeID
}

func validBNBInvoice(o bnbstore.Invoice) bool {
	if o.Method != bnbsource.Method || o.ChainID != orderstore.ChainID ||
		o.Terms.AmountPolicy != bnbstore.NativeAmountPolicy || o.Terms.QuoteSourceVersion != bnbstore.NativeQuoteSource ||
		o.CallbackProfile != bnbstore.NativeCallbackProfile || !projectPattern.MatchString(o.ProjectID) ||
		!validTradeID(o.TradeID) || !validReference(o.ExternalOrderID) || orderStatus(o.Status) == 0 ||
		!validUSD(o.Terms.PriceUSD) || o.CreatedAt.IsZero() || !o.ExpiresAt.After(o.CreatedAt) ||
		!bnbWireAddress.MatchString(o.Recipient) || o.Recipient == "0x"+strings.Repeat("0", 40) ||
		o.Recipient == orderstore.TokenContract || o.Recipient == "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d" ||
		len(o.Terms.RateUSDPerBNB) > 64 || !bnbWireRate.MatchString(o.Terms.RateUSDPerBNB) ||
		!strings.ContainsAny(o.Terms.RateUSDPerBNB, "123456789") ||
		len(o.Amount.PayableBNB) > 80 || len(o.Amount.PayableWei) > 78 {
		return false
	}
	parts := bnbWireDecimal.FindStringSubmatch(o.Amount.PayableBNB)
	if parts == nil {
		return false
	}
	raw := strings.TrimLeft(parts[1]+parts[2]+strings.Repeat("0", bnbWireScale-len(parts[2])), "0")
	if raw == "" || raw != o.Amount.PayableWei {
		return false
	}
	// These issued terms use the exact versioned quantum. No requote,
	// float, fee or post-settlement normalization enters the projection.
	n, ok := new(big.Int).SetString(raw, 10)
	return ok && n.BitLen() <= 256 && new(big.Int).Mod(n, big.NewInt(bnbstore.NativeQuantumWei)).Sign() == 0
}
