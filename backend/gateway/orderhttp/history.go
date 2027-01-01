package orderhttp

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const defaultHistoryPage = 25

type ownerHistoryOrder struct {
	ProjectID       string    `json:"project_id"`
	ExternalOrderID string    `json:"external_order_id"`
	TradeID         string    `json:"trade_id"`
	Money           string    `json:"money"`
	Amount          string    `json:"amount"`
	Address         string    `json:"address"`
	PaymentState    string    `json:"payment_state"`
	DeliveryState   string    `json:"delivery_state"`
	CreatedAt       time.Time `json:"created_at"`
	CheckoutURL     *string   `json:"checkout_url"`
	TradeType       string    `json:"trade_type,omitempty"`
	Network         string    `json:"network,omitempty"`
	Crypto          string    `json:"crypto,omitempty"`
	Decimals        int       `json:"decimals,omitempty"`
	AddressRaw      string    `json:"address_raw,omitempty"`
	AmountRaw       string    `json:"amount_raw,omitempty"`
	Memo            string    `json:"memo,omitempty"`
	PaymentContract string    `json:"payment_contract,omitempty"`
}

func (h *Handler) ownerHistory(c *gin.Context) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if !h.admit(r, h.config.OwnerOrigin, true) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	if strings.HasPrefix(r.URL.RawQuery, exactOrderIDParameter) {
		h.ownerExactOrderIdentities(c, project)
		return
	}
	limit, cursor, ok := historyQuery(r, project)
	if !ok {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "order_history_not_found") {
		return
	}
	if h.config.TRON != nil || h.config.Ethereum != nil || h.config.Bitcoin != nil || h.config.Litecoin != nil {
		rows, next, err := h.tronMixedHistory(ctx, project, limit, cursor)
		if err != nil {
			ownerError(c, 503, "order_history_unavailable")
			return
		}
		if !h.authorizeOwner(c, r, project, "order_history_not_found") {
			return
		}
		var encoded *string
		if next != nil {
			v := historyCursor(project, next.CreatedAt, next.TradeID)
			encoded = &v
		}
		c.JSON(200, gin.H{"code": 200, "data": gin.H{"orders": rows, "next_cursor": encoded}})
		return
	}
	if h.config.USDC != nil {
		read := h.runtimeHistory
		if h.config.BNB != nil {
			read = h.runtimeHistoryWithBNB
		}
		orders, next, err := read(ctx, project, limit, cursor)
		if err != nil {
			ownerError(c, 503, "order_history_unavailable")
			return
		}
		if !h.authorizeOwner(c, r, project, "order_history_not_found") {
			return
		}
		var encoded *string
		if next != nil {
			value := historyCursor(project, next.CreatedAt, next.TradeID)
			encoded = &value
		}
		c.JSON(200, gin.H{"code": 200, "data": gin.H{"orders": orders, "next_cursor": encoded}})
		return
	}
	orders, more, err := h.config.Store.ListProjectOrders(ctx, project, limit, cursor)
	if err != nil || len(orders) > limit || (more && len(orders) != limit) {
		ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
		return
	}
	data := make([]ownerHistoryOrder, 0, len(orders))
	for _, order := range orders {
		item, ok := h.historyOrder(project, order)
		if !ok {
			ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
			return
		}
		data = append(data, item)
	}
	// A revoked session must not receive project history after a pending read.
	if !h.authorizeOwner(c, r, project, "order_history_not_found") {
		return
	}
	var next *string
	if more {
		last := orders[len(orders)-1]
		value := historyCursor(project, last.CreatedAt, last.TradeID)
		next = &value
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": gin.H{"orders": data, "next_cursor": next}})
}

func (h *Handler) ownerOrderDetail(c *gin.Context) {
	privacy(c)
	r := c.Request
	project, tradeID := c.Param("project_id"), c.Param("trade_id")
	if !h.admit(r, h.config.OwnerOrigin, true) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	if r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "order_not_found") {
		return
	}
	if !validTradeID(tradeID) {
		ownerError(c, http.StatusNotFound, "order_not_found")
		return
	}
	if h.usdcDetail(c, r, project, tradeID) {
		return
	}
	order, err := h.config.Store.ReadProjectOrder(ctx, project, tradeID)
	if errors.Is(err, orderstore.ErrMissing) {
		if h.readUTXOOwner(c, r, project, tradeID, true) || h.bnbReadDetail(c, r, project, tradeID) {
			return
		}
		if h.tronReadOwner(c, r, project, tradeID, true) {
			return
		}
		ownerError(c, http.StatusNotFound, "order_not_found")
		return
	}
	data, ok := h.historyOrder(project, order)
	if err != nil || !ok || order.TradeID != tradeID || order.ExpiresAt.IsZero() {
		ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
		return
	}
	if !h.authorizeOwner(c, r, project, "order_not_found") {
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": struct {
		ownerHistoryOrder
		ExpiresAt time.Time `json:"expires_at"`
		TxHash    *string   `json:"tx_hash"`
	}{data, order.ExpiresAt, order.TxHash}})
}

func (h *Handler) historyOrder(project string, order orderstore.HistoryOrder) (ownerHistoryOrder, bool) {
	if order.ProjectID != project || !validTradeID(order.TradeID) || orderStatus(order.Status) == 0 || order.CreatedAt.IsZero() {
		return ownerHistoryOrder{}, false
	}
	var checkoutURL *string
	if order.PaymentURL == h.config.CheckoutOrigin+checkoutPrefix+order.TradeID {
		checkoutURL = &order.PaymentURL
	}
	item := ownerHistoryOrder{
		ProjectID: project, ExternalOrderID: order.ExternalOrderID, TradeID: order.TradeID,
		Money: order.PriceUSD, Amount: order.PayableUSDT, Address: order.Recipient,
		PaymentState: order.Status, DeliveryState: order.DeliveryState, CreatedAt: order.CreatedAt,
		CheckoutURL: checkoutURL,
	}
	if ton := order.TON; ton != nil {
		item.TradeType, item.Network, item.Crypto, item.Decimals = ton.Method, orderstore.TONNetwork, "GRAM", orderstore.TONNativeDecimals
		if ton.Method == orderstore.TONUSDTMethod {
			item.Crypto, item.Decimals = "USDT", orderstore.TONUSDTDecimals
		}
		item.Address, item.AddressRaw, item.Amount, item.AmountRaw, item.Memo, item.PaymentContract = ton.Address, ton.AddressRaw, ton.Amount, ton.AmountRaw, ton.Memo, orderstore.TONMethodContract
	}
	return item, true
}

func historyQuery(r *http.Request, project string) (int, *orderstore.HistoryCursor, bool) {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.URL.RawQuery) > 256 {
		return 0, nil, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return 0, nil, false
	}
	limit := defaultHistoryPage
	var cursor *orderstore.HistoryCursor
	for key, values := range q {
		if len(values) != 1 {
			return 0, nil, false
		}
		value := values[0]
		switch key {
		case "limit":
			limit, err = strconv.Atoi(value)
			if err != nil || limit < 1 || limit > orderstore.MaxHistoryPage || strconv.Itoa(limit) != value {
				return 0, nil, false
			}
		case "cursor":
			cursor = parseHistoryCursor(project, value)
			if cursor == nil {
				return 0, nil, false
			}
		default:
			return 0, nil, false
		}
	}
	return limit, cursor, true
}

func historyCursor(project string, createdAt time.Time, tradeID string) string {
	value := project + "|" + createdAt.UTC().Format(time.RFC3339Nano) + "|" + tradeID
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func parseHistoryCursor(project, value string) *orderstore.HistoryCursor {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 || parts[0] != project || !validTradeID(parts[2]) {
		return nil
	}
	createdAt, err := time.Parse(time.RFC3339Nano, parts[1])
	if err != nil || createdAt.IsZero() || historyCursor(project, createdAt, parts[2]) != value {
		return nil
	}
	return &orderstore.HistoryCursor{CreatedAt: createdAt, TradeID: parts[2]}
}
