package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func (h *Handler) ownerCreate(c *gin.Context) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if !h.admit(r, h.config.OwnerOrigin, false) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "payment_not_available") {
		return
	}
	values, ok := stringFieldsOptional(c, 2048, []string{"external_order_id", "amount"}, []string{"trade_type", "payment_contract"})
	ref, amount := values["external_order_id"], values["amount"]
	if !ok || !validReference(ref) || !validUSD(amount) {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	method, methodErr := h.admitRuntimeMethod(values, true)
	if methodErr != "" {
		ownerError(c, http.StatusBadRequest, methodErr)
		return
	}
	if rail := h.utxoMethod(method); rail != nil {
		h.createUTXO(c, r, rail, project, "", orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount}, nil)
		return
	}
	if isTRON(method) || isEthereum(method) {
		h.tronCreate(c, r, project, "", method, orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount})
		return
	}
	if method == "usdc.bep20" {
		h.ownerCreateUSDC(c, r, project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount})
		return
	}
	if method == "bsc.bnb" {
		h.ownerCreateBNB(c, r, project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount})
		return
	}
	order, created, err := h.createForMethod(ctx, method, project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount},
		func(ctx context.Context, tx *sql.Tx, verifiedProject string) error {
			if err := h.config.AuthorizeOwnerCreate(ctx, tx, r, verifiedProject); err != nil {
				return err
			}
			if h.usesLockedTONIssuer(method) {
				// Stock TON checks the exact reference under its project lock.
				return nil
			}
			return h.guardRuntimeCreate(ctx, tx, verifiedProject, ref, method)
		})
	if errors.Is(err, owner.ErrUnauthorized) {
		ownerError(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if errors.Is(err, owner.ErrNotFound) {
		ownerError(c, http.StatusNotFound, "payment_not_available")
		return
	}
	if err != nil {
		status, code := createError(err)
		switch code {
		case "intent_conflict":
			code = "payment_conflict"
		case "order_create_unavailable":
			code = "payment_unconfirmed"
		}
		ownerError(c, status, code)
		return
	}
	// After a dispatched write, a revoked session must not receive the link.
	// A retry by a current session will read the original idempotency key.
	if h.config.OwnerProject(r, project) != nil || order.ProjectID != project || order.ExternalOrderID != ref ||
		!validTradeID(order.TradeID) || order.PaymentURL != h.config.CheckoutOrigin+checkoutPrefix+order.TradeID {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	status := successStatus(created)
	data := gin.H{"trade_id": order.TradeID, "checkout_url": order.PaymentURL}
	if order.TON != nil {
		data = tonOrderWire(order)
		data["checkout_url"] = order.PaymentURL
	}
	c.JSON(status, gin.H{"code": status, "data": data})
}

func (h *Handler) ownerEvidence(c *gin.Context) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if !h.admit(r, h.config.OwnerOrigin, true) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	ref, ok := orderQuery(r)
	if !ok {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "order_evidence_not_found") {
		return
	}
	if h.usdcEvidence(c, r, project, ref) {
		return
	}
	order, err := h.config.Store.Get(ctx, project, ref)
	if errors.Is(err, orderstore.ErrMissing) {
		if h.readUTXOOwner(c, r, project, ref, false) || h.bnbEvidence(c, r, project, ref) {
			return
		}
		if h.tronReadOwner(c, r, project, ref, false) {
			return
		}
		ownerError(c, http.StatusNotFound, "order_evidence_not_found")
		return
	}
	if err != nil || order.ProjectID != project || order.ExternalOrderID != ref || !validTradeID(order.TradeID) || orderStatus(order.Status) == 0 {
		ownerError(c, http.StatusServiceUnavailable, "order_evidence_unavailable")
		return
	}
	delivery := "not_started"
	if order.Status == "paid" {
		delivery = h.deliveryState(ctx, project, order.TradeID)
	}
	data := gin.H{
		"project_id": project, "external_order_id": ref, "trade_id": order.TradeID,
		"payment_state": order.Status, "delivery_state": delivery,
	}
	// Use only the explicit persisted TON method. A legacy untyped lookup
	// is not authority to resolve an ambiguous submission on either TON rail.
	if order.TON != nil {
		switch order.TON.Method {
		case orderstore.TONNativeMethod, orderstore.TONUSDTMethod:
			data["trade_type"] = order.TON.Method
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": data})
}

func (h *Handler) deliveryState(ctx context.Context, project, tradeID string) string {
	if h.config.DeliveryState == nil {
		return "unavailable"
	}
	state, err := h.config.DeliveryState(ctx, project, tradeID)
	if err == nil {
		switch state {
		case "pending", "retry", "acknowledged", "stopped":
			return state
		}
	}
	return "unavailable"
}

func (h *Handler) authorizeOwner(c *gin.Context, r *http.Request, project, missingCode string) bool {
	err := h.config.OwnerProject(r, project)
	switch {
	case err == nil:
		return true
	case errors.Is(err, owner.ErrUnauthorized):
		ownerError(c, http.StatusForbidden, "auth.session_expired")
	case errors.Is(err, owner.ErrNotFound):
		ownerError(c, http.StatusNotFound, missingCode)
	default:
		ownerError(c, http.StatusServiceUnavailable, "payment_not_available")
	}
	return false
}

func ownerError(c *gin.Context, status int, code string) {
	c.JSON(status, gin.H{"code": status, "error": gin.H{"code": code}})
}
