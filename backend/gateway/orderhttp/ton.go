package orderhttp

import (
	"context"
	"database/sql"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

type tonCreator interface {
	CreateTONAuthorized(context.Context, string, orderstore.Intent, func(context.Context, *sql.Tx, string) error) (orderstore.Order, bool, error)
}

type tonUSDTcreator interface {
	CreateTONUSDTAuthorized(context.Context, string, orderstore.Intent, func(context.Context, *sql.Tx, string) error) (orderstore.Order, bool, error)
}

func (h *Handler) createForMethod(ctx context.Context, method, project string, intent orderstore.Intent,
	authorize func(context.Context, *sql.Tx, string) error) (orderstore.Order, bool, error) {
	if method == orderstore.TONNativeMethod {
		if store, ok := h.config.Store.(tonCreator); ok {
			return store.CreateTONAuthorized(ctx, project, intent, authorize)
		}
		return orderstore.Order{}, false, orderstore.ErrPaymentNotReady
	}
	if method == orderstore.TONUSDTMethod {
		if store, ok := h.config.Store.(tonUSDTcreator); ok {
			return store.CreateTONUSDTAuthorized(ctx, project, intent, authorize)
		}
		return orderstore.Order{}, false, orderstore.ErrPaymentNotReady
	}
	return h.config.Store.CreateAuthorized(ctx, project, intent, authorize)
}

func admitMethod(fields map[string]string, legacyDefault bool) (method, errorCode string) {
	method = fields["trade_type"]
	_, explicitMethod := fields["trade_type"]
	contract, explicitContract := fields["payment_contract"]
	if !explicitMethod && legacyDefault {
		method = "usdt.bep20"
	}
	switch method {
	case "usdt.bep20":
		if explicitContract || legacyDefault && explicitMethod {
			return "", "invalid_request"
		}
	case orderstore.TONNativeMethod, orderstore.TONUSDTMethod:
		if contract != orderstore.TONMethodContract {
			return "", "memo_contract_required"
		}
	default:
		return "", "invalid_request"
	}
	return method, ""
}

func tonOrderWire(order orderstore.Order) gin.H {
	t := order.TON
	crypto := "GRAM"
	var master any
	if t.Rail() == orderstore.TONUSDTMethod {
		crypto = "USDT"
		master = orderstore.TONUSDTMaster
	}
	return gin.H{"trade_id": order.TradeID, "external_order_id": order.ExternalOrderID, "trade_type": t.Rail(),
		"mode": "fixed", "network": orderstore.TONNetwork, "network_global_id": orderstore.TONGlobalID,
		"chain_id": nil, "token_contract": master, "fiat": "USD", "crypto": crypto, "money": order.PriceUSD, "rate": t.RateUSDPerAsset, "rate_unit": "USD/" + crypto,
		"address": t.Friendly, "address_raw": t.OwnerRaw, "amount": t.PayableAmount, "amount_raw": order.PayableRaw, "decimals": t.Decimals(),
		"amount_policy": order.AmountPolicy, "matching_policy": orderstore.TONMatchingPolicy, "payment_contract": orderstore.TONMethodContract,
		"memo": t.Memo, "memo_required": true, "payment_uri": t.PaymentURI,
		"created_at": order.CreatedAt.Unix(), "expired_at": order.ExpiresAt.Unix(), "status": orderStatus(order.Status),
		"payment_url": order.PaymentURL, "reselect": false}
}

type buyerTONFields struct {
	ChainID         *int64  `json:"chain_id"`
	TokenContract   *string `json:"token_contract"`
	AddressRaw      string  `json:"address_raw"`
	NetworkGlobalID int     `json:"network_global_id"`
	Decimals        int     `json:"decimals"`
	MatchingPolicy  string  `json:"matching_policy"`
	PaymentContract string  `json:"payment_contract"`
	Memo            string  `json:"memo"`
	MemoRequired    bool    `json:"memo_required"`
	PaymentURI      string  `json:"payment_uri"`
}
