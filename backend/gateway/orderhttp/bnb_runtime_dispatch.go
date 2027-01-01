package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// BNBDispatch is supplied only by the selectable ordinary schema profile.
// Read routes remain enabled during an issuance pause.
func (d *BNBDispatch) issuer(project string) bnbstore.Issuer {
	if d.SelectIssuer != nil {
		return d.SelectIssuer(project)
	}
	return d.Issuer
}

type BNBDispatch struct {
	SelectIssuer    func(string) bnbstore.Issuer
	BuyerConfirming func(bnbstore.Invoice) bool
	Issuer          bnbstore.Issuer
	Reader          BNBSQLReader
	Scope           func(context.Context, string) (BNBCapability, bool, error)
}

type BNBCapability struct {
	Recipient                          string
	Enabled, Ready, Issuance, Callback bool
}

func (h *Handler) bnbCapability(c *gin.Context) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if !h.admit(r, h.config.OwnerOrigin, false) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	if r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, done := context.WithTimeout(r.Context(), 5*time.Second)
	defer done()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "bnb_not_available") {
		return
	}
	if h.config.BNB == nil || h.config.BNB.Scope == nil {
		ownerError(c, http.StatusNotFound, "bnb_not_available")
		return
	}
	info, ok, err := h.config.BNB.Scope(ctx, project)
	if err != nil {
		ownerError(c, http.StatusServiceUnavailable, "bnb_not_available")
		return
	}
	if !ok {
		ownerError(c, http.StatusNotFound, "bnb_not_available")
		return
	}
	if !bnbWireAddress.MatchString(info.Recipient) || !h.authorizeOwner(c, r, project, "bnb_not_available") {
		if !c.Writer.Written() {
			ownerError(c, http.StatusServiceUnavailable, "bnb_not_available")
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": gin.H{
		"trade_type": bnbsource.Method, "network": "bsc", "address": info.Recipient,
		"enabled": info.Enabled, "receiving_ready": info.Ready, "issuance_enabled": info.Issuance, "callback_compatible": info.Callback,
	}})
}

func (h *Handler) merchantCreateBNB(c *gin.Context, ctx context.Context, project, token string, intent orderstore.Intent) {
	order, created, err := h.config.BNB.issuer(project).CreateAuthorized(ctx, project, intent,
		func(ctx context.Context, tx *sql.Tx, p string) error {
			return h.config.AuthorizeMerchantCreate(ctx, tx, token, p)
		})
	if err != nil {
		status, code := createError(err)
		merchantError(c, status, code)
		return
	}
	data, ok := h.bnbMerchantCreateWire(project, intent.ExternalOrderID, order)
	if !ok || order.Status == "paid" && h.bnbPaidUnavailable(ctx, order) {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	status := successStatus(created)
	c.JSON(status, gin.H{"code": status, "msg": "success", "data": data})
}

func (h *Handler) ownerCreateBNB(c *gin.Context, r *http.Request, project string, intent orderstore.Intent) {
	order, created, err := h.config.BNB.issuer(project).CreateAuthorized(r.Context(), project, intent,
		func(ctx context.Context, tx *sql.Tx, p string) error {
			return h.config.AuthorizeOwnerCreate(ctx, tx, r, p)
		})
	switch {
	case errors.Is(err, owner.ErrUnauthorized):
		ownerError(c, http.StatusForbidden, "auth.session_expired")
		return
	case errors.Is(err, owner.ErrNotFound):
		ownerError(c, http.StatusNotFound, "payment_not_available")
		return
	case err != nil:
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
	if !validBNBInvoice(order) || order.ProjectID != project || order.ExternalOrderID != intent.ExternalOrderID ||
		!h.currentBNBCheckout(order) || order.Status == "paid" && h.bnbPaidUnavailable(r.Context(), order) ||
		h.config.OwnerProject(r, project) != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	status := successStatus(created)
	c.JSON(status, gin.H{"code": status, "data": gin.H{"trade_id": order.TradeID, "checkout_url": order.PaymentURL}})
}

func (h *Handler) bnbPaidUnavailable(ctx context.Context, o bnbstore.Invoice) bool {
	_, err := h.config.BNB.Reader.paidHash(ctx, o)
	return err != nil
}

func (h *Handler) merchantReadBNB(c *gin.Context, ctx context.Context, project, ref string) bool {
	if h.config.BNB == nil {
		return false
	}
	o, handled, status := resolveBNBOrder(ctx, h.config.BNB.Reader, project, ref, false)
	if !handled {
		return false
	}
	if status == http.StatusNotFound {
		merchantError(c, status, "order_not_found")
		return true
	}
	data, ok := h.bnbMerchantWire(project, ref, o)
	if status != http.StatusOK || !ok || o.Status == "paid" && h.bnbPaidUnavailable(ctx, o) {
		merchantError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return true
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "msg": "success", "data": data})
	return true
}

func (h *Handler) bnbEvidence(c *gin.Context, r *http.Request, project, ref string) bool {
	if h.config.BNB == nil {
		return false
	}
	o, handled, status := resolveBNBOrder(r.Context(), h.config.BNB.Reader, project, ref, false)
	if !handled {
		return false
	}
	if status == http.StatusNotFound {
		ownerError(c, status, "order_evidence_not_found")
		return true
	}
	delivery := "not_started"
	if status != http.StatusOK || o.Status == "paid" && h.bnbPaidUnavailable(r.Context(), o) {
		ownerError(c, http.StatusServiceUnavailable, "order_evidence_unavailable")
		return true
	}
	if o.Status == "paid" {
		delivery = h.deliveryState(r.Context(), project, o.TradeID)
	}
	if !h.authorizeOwner(c, r, project, "order_evidence_not_found") {
		return true
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": gin.H{"project_id": project, "external_order_id": ref,
		"trade_id": o.TradeID, "payment_state": o.Status, "delivery_state": delivery, "trade_type": bnbsource.Method}})
	return true
}
