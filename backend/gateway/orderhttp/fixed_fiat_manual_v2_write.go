package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

type commonManualFiatCreateIssue func(context.Context, string, orderstore.ManualFiatIntentV2, manualRUBCreateAuthorize) (orderstore.FixedFiatSavedRead, bool, error)

// MountCommonManualFiatMerchantCreate selects the common issuer for the
// existing merchant v2 POST. The installation selects this OR the historical
// RUB-only writer, never both. Nil/off leaves the existing GET and checkout
// paths unchanged. An arbitrary Store adapter cannot install this route.
func (h *Handler) MountCommonManualFiatMerchantCreate(r gin.IRouter, issuer *orderstore.ManualFiatIssuerV2) error {
	if h == nil || r == nil || issuer == nil {
		return orderstore.ErrUnavailable
	}
	store, ok := h.config.Store.(*orderstore.Store)
	if !ok || store == nil || store.DB == nil || h.config.FixedFiatRead != store ||
		store.CheckoutOrigin != h.config.CheckoutOrigin || !issuer.ForStore(store) ||
		h.config.MerchantProject == nil || h.config.AuthorizeMerchantCreate == nil || h.config.MerchantReadProject == nil {
		return orderstore.ErrUnavailable
	}
	r.POST(MerchantFixedFiatPath, func(c *gin.Context) { h.merchantCreateCommonManualFiat(c, issuer.Issue) })
	return nil
}

func (h *Handler) merchantCreateCommonManualFiat(c *gin.Context, issue commonManualFiatCreateIssue) {
	privacy(c)
	r := c.Request
	if r.Method != http.MethodPost || r.URL == nil || !h.admit(r, h.config.CheckoutOrigin, false) ||
		r.URL.Path != MerchantFixedFiatPath {
		c.Status(http.StatusNotFound)
		return
	}
	token, ok := bearer(r.Header)
	if !ok {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	fields, ok := stringFields(c, 2048, "external_order_id", "trade_type", "fiat", "money")
	if !ok || !validReference(fields["external_order_id"]) {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	intent, err := orderstore.ParseManualFiatIntentV2(fields["external_order_id"], fields["trade_type"], fields["fiat"], fields["money"])
	if err != nil {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	project, err := h.config.MerchantProject(ctx, token)
	if errors.Is(err, owner.ErrUnauthorized) || (err == nil && project == "") {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	if err != nil || !projectPattern.MatchString(project) {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	authorizedInTx := false
	saved, created, err := issue(ctx, project, intent, func(ctx context.Context, tx *sql.Tx, scoped string) error {
		authorizedInTx = false
		if tx == nil || scoped != project || ctx.Err() != nil {
			return orderstore.ErrUnavailable
		}
		err := h.config.AuthorizeMerchantCreate(ctx, tx, token, scoped)
		authorizedInTx = err == nil
		return err
	})
	if err != nil {
		status, code := createError(err)
		merchantError(c, status, code)
		return
	}
	if !authorizedInTx || !h.validCommonManualCreateReadback(saved, project, intent, created) || ctx.Err() != nil {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	// Recheck even an already-saved typed replay. A concurrent revoke
	// suppresses the response, never a reason to mutate or retry the commit.
	current, err := h.config.MerchantProject(ctx, token)
	if errors.Is(err, owner.ErrUnauthorized) || (err == nil && current == "") {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	if err != nil || current != project || ctx.Err() != nil {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	status := successStatus(created)
	c.JSON(status, gin.H{"code": status, "msg": "success", "data": fixedFiatMerchantWire{
		CheckoutV2: saved.Checkout, ExternalOrderID: saved.ExternalOrderID, PaymentURL: saved.PaymentURL,
		CallbackProfile: saved.CallbackProfile,
	}})
}

func (h *Handler) validCommonManualCreateReadback(saved orderstore.FixedFiatSavedRead, project string, in orderstore.ManualFiatIntentV2, created bool) bool {
	v := saved.Checkout
	p, original := in.Pair(), in.Original()
	switch v.Schema {
	case fiatorder.CheckoutSchemaV2:
		// Only an exact historical V1 RUB replay may use that shape; new
		// common inserts always return the versioned new typed projection.
		if created || original.Currency() != fiatamount.RUB || saved.CallbackProfile != orderstore.FixedFiatCallbackProfileV2 {
			return false
		}
	case fiatorder.ManualCheckoutSchemaV3:
		if saved.CallbackProfile != orderstore.FixedFiatCallbackProfileV3 || (created && v.Status != "waiting") {
			return false
		}
	default:
		return false
	}
	return saved.ProjectID == project && saved.ExternalOrderID == in.Reference() && validTradeID(v.TradeID) &&
		saved.PaymentURL == h.config.CheckoutOrigin+checkoutPrefix+v.TradeID && orderStatus(v.Status) != 0 &&
		v.Method == p.Method && v.ChainID == p.ChainID && v.TokenContract == p.TokenContract &&
		v.Asset == "USDT" && v.AssetDecimals == p.AssetDecimals && v.Fiat == original.Currency() && v.Scale == original.Scale() &&
		v.RateUnit == string(original.Currency())+"/USDT" && v.Money == original.Decimal() && v.Minor == original.Minor() &&
		v.Recipient != "" && v.ActualAmount != "" && v.PayableRaw != "" && v.Rate != "" &&
		!v.CreatedAt.IsZero() && v.ExpiresAt.Equal(v.CreatedAt.Add(1200*time.Second))
}
