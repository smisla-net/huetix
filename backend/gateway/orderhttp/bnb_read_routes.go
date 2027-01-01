package orderhttp

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

var nativeBNBEffectHash = regexp.MustCompile(`^0x[0-9a-f]{64}$`)

// The ordinary buyer routes use this only after a clean legacy miss. The
// read-only adapter never supplies terms for an unsupported method or origin.
func (h *Handler) readBNBBuyer(c *gin.Context, trade string) (buyerBNBInfo, int, bool) {
	if h.config.BNBRead == nil || !validTradeID(trade) {
		return buyerBNBInfo{}, 0, false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	o, handled, status := resolveBNBOrder(ctx, h.config.BNBRead, "", trade, true)
	if !handled || status != http.StatusOK {
		return buyerBNBInfo{}, status, handled
	}
	if !h.currentBNBCheckout(o) {
		return buyerBNBInfo{}, http.StatusNotFound, true
	}
	if o.Status == "paid" {
		if _, err := h.config.BNBRead.paidHash(ctx, o); err != nil {
			return buyerBNBInfo{}, http.StatusServiceUnavailable, true
		}
	}
	info, ok := bnbBuyerWire(trade, o)
	if !ok {
		return buyerBNBInfo{}, http.StatusServiceUnavailable, true
	}
	if (o.Status == "waiting" || o.Status == "expired") && h.config.BNB != nil && h.config.BNB.BuyerConfirming != nil && h.config.BNB.BuyerConfirming(o) {
		info.ConfirmationState = "confirming"
	}
	return info, http.StatusOK, true
}

// Unlike the legacy EVM projection, native evidence does not use tx_hash or
// a receipt-log ordinal. A paid status alone is not native payment evidence.
func (r BNBSQLReader) paidHash(ctx context.Context, o bnbstore.Invoice) (string, error) {
	var hash string
	err := r.DB.QueryRowContext(ctx, `SELECT bnb_tx_hash FROM huetix_m0.payment_effects
	   WHERE (project_id,trade_id,bnb_recipient,bnb_raw_wei)=($1,$2,$3,$4::numeric)
	   AND bnb_typed AND event_id='bsc.bnb:56:' || bnb_tx_hash`,
		o.ProjectID, o.TradeID, o.Recipient, o.Amount.PayableWei).Scan(&hash)
	if err != nil || !nativeBNBEffectHash.MatchString(hash) {
		return "", orderstore.ErrUnavailable
	}
	return hash, nil
}

func (h *Handler) bnbReadDetail(c *gin.Context, r *http.Request, project, trade string) bool {
	if h.config.BNBRead == nil {
		return false
	}
	o, handled, status := resolveBNBOrder(r.Context(), h.config.BNBRead, project, trade, true)
	if !handled {
		return false
	}
	if status == http.StatusNotFound {
		ownerError(c, http.StatusNotFound, "order_not_found")
		return true
	}
	if status != http.StatusOK {
		ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
		return true
	}
	delivery := "not_started"
	var hash *string
	if o.Status == "paid" {
		tx, err := h.config.BNBRead.paidHash(r.Context(), o)
		if err != nil {
			ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
			return true
		}
		hash = &tx
		delivery = h.deliveryState(r.Context(), project, trade)
	}
	data, ok := h.bnbOwnerHistory(project, trade, delivery, o)
	if !ok {
		ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
		return true
	}
	// ownerOrderDetail already admitted this project before either storage
	// reader; re-check that same authorization immediately before exposure.
	if !h.authorizeOwner(c, r, project, "order_not_found") {
		return true
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": struct {
		bnbOwnerHistoryWire
		ExpiresAt time.Time `json:"expires_at"`
		TxHash    *string   `json:"tx_hash"`
	}{data, o.ExpiresAt, hash}})
	return true
}
