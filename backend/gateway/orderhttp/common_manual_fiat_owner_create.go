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

type commonManualOwnerCheck func(context.Context, *sql.Tx, *http.Request, string) error

// MountCommonManualFiatOwnerCreate is an optional binding for the caller
// already admitted to the installed issuer. It is not selected from
// startup here, and cannot mount a free-form writer or authority callback.
func (h *Handler) MountCommonManualFiatOwnerCreate(r gin.IRouter, issuer *orderstore.ManualFiatIssuerV2, auth *owner.Service) error {
	if h == nil || r == nil || issuer == nil || auth == nil {
		return orderstore.ErrUnavailable
	}
	store, ok := h.config.Store.(*orderstore.Store)
	if !ok || store == nil || store.DB == nil || h.config.FixedFiatRead != store ||
		store.CheckoutOrigin != h.config.CheckoutOrigin || !issuer.ForStore(store) {
		return orderstore.ErrUnavailable
	}
	bound, err := auth.BindCommonManualFiatOwnerAuthority(store.DB, h.config.OwnerOrigin, h.config.CheckoutOrigin)
	if err != nil {
		return orderstore.ErrUnavailable
	}
	r.POST(ownerFixedFiatPath, func(c *gin.Context) {
		h.ownerCreateCommonManualFiat(c, bound.Check, issuer.Issue)
	})
	return nil
}

func (h *Handler) ownerCreateCommonManualFiat(c *gin.Context, auth commonManualOwnerCheck, issue commonManualFiatCreateIssue) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if r == nil || r.Method != http.MethodPost || !projectPattern.MatchString(project) ||
		!h.admit(r, h.config.OwnerOrigin, false) || r.URL.Path != "/api/admin/projects/"+project+"/payments/v2" {
		c.Status(http.StatusNotFound)
		return
	}
	origins := headerValues(r.Header, "Origin")
	if len(origins) != 1 || origins[0] != h.config.OwnerOrigin || len(headerValues(r.Header, "Authorization")) != 0 {
		ownerError(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if auth == nil || issue == nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if err := auth(ctx, nil, r, project); err != nil {
		commonManualOwnerError(c, err)
		return
	}
	fields, ok := stringFields(c, 2048, "external_order_id", "trade_type", "fiat", "money")
	if !ok || !validReference(fields["external_order_id"]) {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	intent, err := orderstore.ParseManualFiatIntentV2(fields["external_order_id"], fields["trade_type"], fields["fiat"], fields["money"])
	if err != nil {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	inTx := false
	saved, created, err := issue(ctx, project, intent, func(ctx context.Context, tx *sql.Tx, scope string) error {
		inTx = false // the issuer must reauthorize its final or replay transaction
		if tx == nil || scope != project || ctx.Err() != nil {
			return orderstore.ErrUnavailable
		}
		err := auth(ctx, tx, r, scope)
		inTx = err == nil
		return err
	})
	if err != nil {
		commonManualOwnerError(c, err)
		return
	}
	if !inTx || ctx.Err() != nil || !h.validCommonManualCreateReadback(saved, project, intent, created) {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	// A revoke/reassignment during the SQL COMMIT or response-side
	// ownership check suppresses the link. No retry or reversal here.
	if err := auth(ctx, nil, r, project); err != nil || ctx.Err() != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	status := successStatus(created)
	c.JSON(status, gin.H{"code": status, "data": fixedFiatMerchantData(saved)})
}

func commonManualOwnerError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, owner.ErrUnauthorized):
		ownerError(c, http.StatusForbidden, "auth.session_expired")
	case errors.Is(err, owner.ErrNotFound):
		ownerError(c, http.StatusNotFound, "payment_not_available")
	default:
		status, code := createError(err)
		switch code {
		case "intent_conflict":
			code = "payment_conflict"
		case "order_create_unavailable":
			code = "payment_unconfirmed"
		}
		ownerError(c, status, code)
	}
}
