package orderhttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

const (
	MerchantFixedFiatPath = "/api/merchant/v2/order"
	ownerFixedFiatPath    = "/api/admin/projects/:project_id/payments/v2"
)

// fixedFiatMerchantWire extends the strict public checkout projection.
// Callback profile is an immutable protocol label, not a key, destination,
// project configuration, or permission to create another order.
type fixedFiatMerchantWire struct {
	fiatorder.CheckoutV2
	ExternalOrderID string `json:"external_order_id"`
	PaymentURL      string `json:"payment_url"`
	CallbackProfile string `json:"callback_profile"`
}

func fixedFiatWireCallbackProfile(saved orderstore.FixedFiatSavedRead) string {
	switch saved.Checkout.Schema {
	case fiatorder.CheckoutSchemaV2:
		// The historical response carries the same fixed protocol label.
		return orderstore.FixedFiatCallbackProfileV2
	case fiatorder.ManualCheckoutSchemaV3:
		// Common rows must carry the saved typed profile, not current
		// project callback settings or a legacy fallback.
		if saved.CallbackProfile == orderstore.FixedFiatCallbackProfileV3 {
			return saved.CallbackProfile
		}
	}
	return ""
}

func fixedFiatMerchantData(saved orderstore.FixedFiatSavedRead) fixedFiatMerchantWire {
	return fixedFiatMerchantWire{
		CheckoutV2: saved.Checkout, ExternalOrderID: saved.ExternalOrderID, PaymentURL: saved.PaymentURL,
		CallbackProfile: fixedFiatWireCallbackProfile(saved),
	}
}

func (h *Handler) merchantReadFixedFiat(c *gin.Context, store *orderstore.Store) {
	privacy(c)
	r := c.Request
	if r.Method != http.MethodGet || !h.admit(r, h.config.CheckoutOrigin, true) || h.config.MerchantReadProject == nil {
		c.Status(http.StatusNotFound)
		return
	}
	token, ok := bearer(r.Header)
	if !ok {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	ref, ok := orderQuery(r)
	if !ok {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	project, err := h.config.MerchantReadProject(ctx, token)
	switch {
	case errors.Is(err, owner.ErrUnauthorized) || (err == nil && project == ""):
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	case err != nil || !projectPattern.MatchString(project):
		merchantError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return
	}
	saved, err := store.ReadFixedFiatByReference(ctx, project, ref)
	switch {
	case errors.Is(err, orderstore.ErrMissing):
		merchantError(c, http.StatusNotFound, "order_not_found")
		return
	case err != nil || fixedFiatWireCallbackProfile(saved) == "":
		merchantError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return
	}
	// Do not release a paid or waiting invoice after an authorization
	// change that occurred during the database read.
	again, err := h.config.MerchantReadProject(ctx, token)
	if errors.Is(err, owner.ErrUnauthorized) || (err == nil && again == "") {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	if err != nil || again != project {
		merchantError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "msg": "success", "data": fixedFiatMerchantData(saved)})
}

func (h *Handler) ownerReadFixedFiat(c *gin.Context, store *orderstore.Store) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if r.Method != http.MethodGet || !h.admit(r, h.config.OwnerOrigin, true) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	ref, ok := orderQuery(r)
	if !ok {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "order_not_found") {
		return
	}
	saved, err := store.ReadFixedFiatByReference(ctx, project, ref)
	switch {
	case errors.Is(err, orderstore.ErrMissing):
		ownerError(c, http.StatusNotFound, "order_not_found")
		return
	case err != nil || fixedFiatWireCallbackProfile(saved) == "":
		ownerError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return
	}
	if !h.authorizeOwner(c, r, project, "order_not_found") {
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": fixedFiatMerchantData(saved)})
}

type fixedFiatBuyerInfo struct {
	buyerInfo
	FiatSchema    string `json:"fiat_schema"`
	Minor         string `json:"fiat_minor"`
	Scale         uint8  `json:"fiat_scale"`
	Rate          string `json:"rate"`
	RateUnit      string `json:"rate_unit"`
	ChainID       uint64 `json:"chain_id"`
	TokenContract string `json:"token_contract"`
	AssetDecimals int    `json:"decimals"`
}

// readFixedFiatBuyer is called only after ordinary checkout ingress admission
// and before legacy decoders. A failed typed row is handled and held; only an
// exact absence of all typed markers can continue into ordinary lookup.
func (h *Handler) readFixedFiatBuyer(c *gin.Context, store *orderstore.Store, trade string) (fixedFiatBuyerInfo, int, bool) {
	var zero fixedFiatBuyerInfo
	if store == nil || !validTradeID(trade) {
		return zero, 0, false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	saved, err := store.ReadFixedFiatByTrade(ctx, trade)
	if errors.Is(err, orderstore.ErrMissing) {
		return zero, 0, false
	}
	if err != nil {
		return zero, http.StatusServiceUnavailable, true
	}
	v := saved.Checkout
	if v.TradeID != trade || orderStatus(v.Status) == 0 || fixedFiatWireCallbackProfile(saved) == "" {
		return zero, http.StatusServiceUnavailable, true
	}
	amountPolicy := fiatorder.AmountAlgorithmV1
	if v.Schema == fiatorder.ManualCheckoutSchemaV3 {
		amountPolicy = fiatorder.ManualAmountAlgorithmV2
	}
	out := fixedFiatBuyerInfo{
		buyerInfo: buyerInfo{
			TradeID: trade, Status: orderStatus(v.Status), Reselect: false,
			Network:   map[string]string{"network": "bsc", "crypto": v.Asset, "name": "Bsc"},
			TradeType: v.Method, Fiat: string(v.Fiat), Money: v.Money, Token: v.Recipient,
			ActualAmount: v.ActualAmount, ActualAmountRaw: v.PayableRaw, AmountPolicy: amountPolicy,
			CreatedAt: v.CreatedAt.Unix(), ExpiredAt: v.ExpiresAt.Unix(),
			CreatedAtUTC: v.CreatedAt.Format(time.RFC3339Nano), ExpiredAtUTC: v.ExpiresAt.Format(time.RFC3339Nano),
		},
		FiatSchema: v.Schema, Minor: v.Minor, Scale: v.Scale, Rate: v.Rate, RateUnit: v.RateUnit,
		ChainID: v.ChainID, TokenContract: v.TokenContract, AssetDecimals: v.AssetDecimals,
	}
	return out, http.StatusOK, true
}
