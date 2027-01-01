package orderhttp

import (
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

// Public buyer coordinates are immutable for an exact trade. Retaining them
// for histories (including after expiry) does not give permission to pay
// again: the unchanged authoritative numerical status governs the actions.
type buyerInfo struct {
	*buyerTONFields
	TradeID             string `json:"trade_id"`
	Status              int    `json:"status"`
	Reselect            bool   `json:"reselect"`
	Network             any    `json:"network"`
	TradeType           string `json:"trade_type"`
	Fiat                string `json:"fiat"`
	Money               string `json:"money"`
	Token               string `json:"token"`
	ActualAmount        string `json:"actual_amount"`
	ActualAmountRaw     string `json:"actual_amount_raw"`
	AmountPolicy        string `json:"amount_policy"`
	CreatedAt           int64  `json:"created_at"`
	ExpiredAt           int64  `json:"expired_at"`
	CreatedAtUTC        string `json:"created_at_utc"`
	ExpiredAtUTC        string `json:"expired_at_utc"`
	ConfirmationState   string `json:"confirmation_state,omitempty"`
	CheckoutReadyPermit string `json:"checkout_ready_permit,omitempty"`
}

func savedBuyerInfo(order orderstore.Order) buyerInfo {
	data := buyerInfo{
		TradeID: order.TradeID, Status: orderStatus(order.Status), Network: paymentcontract.BSCUSDTNetwork(),
		TradeType: "usdt.bep20", Fiat: "USD", Money: order.PriceUSD, Token: order.Recipient,
		ActualAmount: order.PayableUSDT, ActualAmountRaw: order.PayableRaw, AmountPolicy: order.AmountPolicy,
		CreatedAt: order.CreatedAt.Unix(), ExpiredAt: order.ExpiresAt.Unix(),
		CreatedAtUTC: order.CreatedAt.UTC().Format(time.RFC3339Nano),
		ExpiredAtUTC: order.ExpiresAt.UTC().Format(time.RFC3339Nano),
	}
	if t := order.TON; t != nil {
		crypto := "GRAM"
		var master *string
		if t.Rail() == orderstore.TONUSDTMethod {
			crypto = "USDT"
			s := orderstore.TONUSDTMaster
			master = &s
		}
		data.TradeType, data.Network = t.Rail(), map[string]string{"network": "ton", "crypto": crypto, "name": crypto + " (TON)"}
		data.Token, data.ActualAmount = t.Friendly, t.PayableAmount
		data.buyerTONFields = &buyerTONFields{AddressRaw: t.OwnerRaw, NetworkGlobalID: orderstore.TONGlobalID, Decimals: t.Decimals(), TokenContract: master,
			MatchingPolicy: orderstore.TONMatchingPolicy, PaymentContract: orderstore.TONMethodContract, Memo: t.Memo, MemoRequired: true, PaymentURI: t.PaymentURI}
	}
	return data
}
