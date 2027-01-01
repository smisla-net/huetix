package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// Optional dispatcher for an expressly migrated start, not a second router.
func (d *USDCDispatch) issuer() usdcstore.Issuer {
	if d.SelectIssuer != nil {
		return d.SelectIssuer()
	}
	return d.Issuer
}

type USDCDispatch struct {
	SelectIssuer    func() usdcstore.Issuer
	Issuer          usdcstore.Issuer
	Reader          usdcstore.RuntimeReader
	LegacyTON       bool
	BuyerConfirming func(usdcstore.Invoice) bool
}

func (h *Handler) admitRuntimeMethod(values map[string]string, legacy bool) (string, string) {
	if rail := h.utxoMethod(values["trade_type"]); rail != nil {
		if values["payment_contract"] != utxoContract(rail.Method()) {
			return "", "payment_contract_required"
		}
		return rail.Method(), ""
	}
	switch values["trade_type"] {
	case "usdt.erc20", "usdc.erc20", "ethereum.eth", "ethereum.erc20":
		if v, ok := values["payment_contract"]; ok && v != "ethereum-amount-v1" {
			return "", "invalid_request"
		}
		return ethrail.Canonical(values["trade_type"]), ""
	case "usdc.trc20":
		return "", "payment_method_deprecated"
	case "usdt.trc20", "tron.trx":
		if values["payment_contract"] != tronContract {
			return "", "payment_contract_required"
		}
		return values["trade_type"], ""
	}
	if h.config.BNB != nil && values["trade_type"] == "bsc.bnb" {
		if _, extra := values["payment_contract"]; extra {
			return "", "invalid_request"
		}
		return "bsc.bnb", ""
	}
	if h.config.USDC != nil && values["trade_type"] == usdcstore.Method {
		if _, extra := values["payment_contract"]; extra {
			return "", "invalid_request"
		}
		return usdcstore.Method, ""
	}
	return admitMethod(values, legacy)
}

func (h *Handler) guardRuntimeCreate(ctx context.Context, tx *sql.Tx, project, ref, method string) error {
	if h.config.USDC == nil {
		return nil
	}
	return usdcstore.GuardRuntimeIntent(ctx, tx, project, ref, method)
}

func (h *Handler) merchantCreateUSDC(c *gin.Context, ctx context.Context, project, token string, intent orderstore.Intent) {
	o, created, err := h.config.USDC.issuer().CreateAuthorized(ctx, project, intent,
		func(ctx context.Context, tx *sql.Tx, verified string) error {
			return h.config.AuthorizeMerchantCreate(ctx, tx, token, verified)
		})
	if err != nil {
		status, code := createError(err)
		merchantError(c, status, code)
		return
	}
	data, valid := h.usdcMerchantCreateWire(project, intent.ExternalOrderID, o)
	if !valid {
		merchantError(c, 503, "order_create_unavailable")
		return
	}
	status := successStatus(created)
	c.JSON(status, gin.H{"code": status, "msg": "success", "data": data})
}

func (h *Handler) ownerCreateUSDC(c *gin.Context, r *http.Request, project string, intent orderstore.Intent) {
	o, created, err := h.config.USDC.issuer().CreateAuthorized(r.Context(), project, intent,
		func(ctx context.Context, tx *sql.Tx, verified string) error {
			return h.config.AuthorizeOwnerCreate(ctx, tx, r, verified)
		})
	switch {
	case errors.Is(err, owner.ErrUnauthorized):
		ownerError(c, 403, "auth.session_expired")
		return
	case errors.Is(err, owner.ErrNotFound):
		ownerError(c, 404, "payment_not_available")
		return
	case err != nil:
		status, code := createError(err)
		if code == "intent_conflict" {
			code = "payment_conflict"
		} else if code == "order_create_unavailable" {
			code = "payment_unconfirmed"
		}
		ownerError(c, status, code)
		return
	}
	data, valid := h.usdcOwnerCreate(project, intent.ExternalOrderID, o)
	if !valid || h.config.OwnerProject(r, project) != nil {
		ownerError(c, 503, "payment_unconfirmed")
		return
	}
	status := successStatus(created)
	c.JSON(status, gin.H{"code": status, "data": data})
}

func (h *Handler) merchantReadUSDC(c *gin.Context, ctx context.Context, project, ref string) bool {
	if h.config.USDC == nil {
		return false
	}
	o, err := h.config.USDC.Reader.ByReference(ctx, project, ref)
	if errors.Is(err, orderstore.ErrMissing) {
		return false
	}
	data, valid := h.usdcMerchantWire(project, ref, o)
	if err != nil || !valid {
		merchantError(c, 503, "order_read_unavailable")
		return true
	}
	c.JSON(200, gin.H{"code": 200, "msg": "success", "data": data})
	return true
}

func (h *Handler) readUSDCBuyer(c *gin.Context, trade string) (buyerUSDCInfo, int, bool) {
	if h.config.USDC == nil || !validTradeID(trade) {
		return buyerUSDCInfo{}, 0, false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	o, err := h.config.USDC.Reader.ByTrade(ctx, trade)
	if errors.Is(err, orderstore.ErrMissing) {
		return buyerUSDCInfo{}, 0, false
	}
	info, valid := usdcBuyerWire(trade, o)
	if err != nil || !valid {
		return buyerUSDCInfo{}, 503, true
	}
	if (info.Status == 1 || info.Status == 3) && h.config.USDC.BuyerConfirming != nil && h.config.USDC.BuyerConfirming(o) {
		info.ConfirmationState = "confirming"
	}
	return info, 200, true
}

func (h *Handler) usdcEvidence(c *gin.Context, r *http.Request, project, ref string) bool {
	if h.config.USDC == nil {
		return false
	}
	o, err := h.config.USDC.Reader.ByReference(r.Context(), project, ref)
	if errors.Is(err, orderstore.ErrMissing) {
		return false
	}
	if err != nil || o.ProjectID != project || o.ExternalID != ref || !validUSDCInvoice(o) {
		ownerError(c, 503, "order_evidence_unavailable")
		return true
	}
	if !h.authorizeOwner(c, r, project, "order_evidence_not_found") {
		return true
	}
	delivery := "not_started"
	if o.Status == "paid" {
		delivery = h.deliveryState(r.Context(), project, o.TradeID)
	}
	c.JSON(200, gin.H{"code": 200, "data": gin.H{"project_id": project, "external_order_id": ref, "trade_id": o.TradeID,
		"payment_state": o.Status, "delivery_state": delivery, "trade_type": usdcstore.Method}})
	return true
}

func (h *Handler) usdcDetail(c *gin.Context, r *http.Request, project, trade string) bool {
	if h.config.USDC == nil {
		return false
	}
	o, err := h.config.USDC.Reader.ByProjectTrade(r.Context(), project, trade)
	if errors.Is(err, orderstore.ErrMissing) {
		return false
	}
	if err != nil {
		ownerError(c, 503, "order_history_unavailable")
		return true
	}
	delivery := "not_started"
	var hash *string
	if o.Status == "paid" {
		delivery = h.deliveryState(r.Context(), project, trade)
		var tx string
		err = h.config.USDC.Reader.DB.QueryRowContext(r.Context(), `SELECT tx_hash FROM huetix_m0.payment_effects
		   WHERE (project_id,trade_id,chain_id)=($1,$2,56)`, project, trade).Scan(&tx)
		if err == nil {
			hash = &tx
		} else if !errors.Is(err, sql.ErrNoRows) {
			ownerError(c, 503, "order_history_unavailable")
			return true
		}
	}
	data, ok := h.usdcOwnerHistory(project, trade, delivery, o)
	if !ok {
		ownerError(c, 503, "order_history_unavailable")
		return true
	}
	if !h.authorizeOwner(c, r, project, "order_not_found") {
		return true
	}
	c.JSON(200, gin.H{"code": 200, "data": struct {
		usdcOwnerHistoryWire
		ExpiresAt time.Time `json:"expires_at"`
		TxHash    *string   `json:"tx_hash"`
	}{data, o.ExpiresAt, hash}})
	return true
}
