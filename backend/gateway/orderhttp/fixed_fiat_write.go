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

type manualRUBCreateAuthorize = func(context.Context, *sql.Tx, string) error

// This seam is private; the ordinary mount can only bind the concrete issuer
// on the exact store also serving the saved v2 read and ordinary checkout.
type manualRUBCreateIssue func(context.Context, string, orderstore.ManualRUBIntent, manualRUBCreateAuthorize) (orderstore.FixedFiatSavedRead, bool, error)

// MountFixedFiatMerchantCreate attaches the normal v2 POST. The caller must
// compose it with the matching saved-order reader and writer-aware settlement.
// NewHTTP does not call this until that integration has passed on the exact
// compatible runtime. This method supplies neither a policy nor authority.
func (h *Handler) MountFixedFiatMerchantCreate(r gin.IRouter, issuer *orderstore.ManualRUBIssuer) error {
	if h == nil || r == nil || issuer == nil {
		return orderstore.ErrUnavailable
	}
	store, ok := h.config.Store.(*orderstore.Store)
	if !ok || store == nil || store.DB == nil || h.config.FixedFiatRead != store ||
		store.CheckoutOrigin != h.config.CheckoutOrigin || !issuer.ForStore(store) ||
		h.config.MerchantProject == nil || h.config.AuthorizeMerchantCreate == nil ||
		h.config.MerchantReadProject == nil {
		return orderstore.ErrUnavailable
	}
	r.POST(MerchantFixedFiatPath, func(c *gin.Context) {
		h.merchantCreateFixedFiat(c, issuer.Issue)
	})
	return nil
}

func (h *Handler) merchantCreateFixedFiat(c *gin.Context, issue manualRUBCreateIssue) {
	privacy(c)
	r := c.Request
	if r.Method != http.MethodPost || !h.admit(r, h.config.CheckoutOrigin, false) ||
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
	if !ok || !validReference(fields["external_order_id"]) ||
		fields["trade_type"] != fiatamount.BSCUSDTMethod || fields["fiat"] != string(fiatamount.RUB) {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ref := fields["external_order_id"]
	intent, err := orderstore.ParseManualRUBIntent(ref, fields["trade_type"], fields["fiat"], fields["money"])
	if err != nil {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	// Compare the public saved projection to the same canonical original price.
	// No conversion or currency-derived substitute for the saved crypto terms.
	original, err := fiatamount.ParseAmount(fiatamount.RUB, fields["money"])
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
	if !authorizedInTx || !h.validFixedFiatCreateReadback(saved, project, ref, original) || ctx.Err() != nil {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	// A revoke racing a successful commit suppresses the response; retrying
	// the same reference when authorized uses the issuer's immutable result.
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
	c.JSON(status, gin.H{"code": status, "msg": "success", "data": fixedFiatMerchantData(saved)})
}

func (h *Handler) validFixedFiatCreateReadback(saved orderstore.FixedFiatSavedRead, project, ref string, original fiatamount.Amount) bool {
	v := saved.Checkout
	return saved.ProjectID == project && saved.ExternalOrderID == ref && validTradeID(v.TradeID) &&
		saved.PaymentURL == h.config.CheckoutOrigin+checkoutPrefix+v.TradeID &&
		v.Schema == fiatorder.CheckoutSchemaV2 && orderStatus(v.Status) != 0 &&
		v.Method == fiatamount.BSCUSDTMethod && v.ChainID == fiatamount.BSCUSDTChainID &&
		v.TokenContract == fiatamount.BSCUSDTContract && v.Asset == "USDT" && v.AssetDecimals == fiatamount.BSCUSDTDecimals &&
		v.Fiat == fiatamount.RUB && v.Scale == 2 && v.RateUnit == "RUB/USDT" &&
		v.Money == original.Decimal() && v.Minor == original.Minor() && v.Recipient != "" &&
		v.ActualAmount != "" && v.PayableRaw != "" && v.Rate != "" &&
		!v.CreatedAt.IsZero() && v.ExpiresAt.Equal(v.CreatedAt.Add(1200*time.Second))
}
