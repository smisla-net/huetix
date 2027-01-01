package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

const (
	MerchantPath   = "/api/merchant/v1/order"
	checkoutPrefix = "/pay/checkout/"
	infoPath       = "/api/v1/pay/info"
)

type Store interface {
	CreateAuthorized(context.Context, string, orderstore.Intent, func(context.Context, *sql.Tx, string) error) (orderstore.Order, bool, error)
	Get(context.Context, string, string) (orderstore.Order, error)
	GetByTradeID(context.Context, string) (orderstore.Order, error)
	ListProjectOrders(context.Context, string, int, *orderstore.HistoryCursor) ([]orderstore.HistoryOrder, bool, error)
	ReadProjectOrder(context.Context, string, string) (orderstore.HistoryOrder, error)
}

type Config struct {
	DemoCheckout            bool
	VerifyLinkQuote         linkv2.Verifier
	ManagedLinkIssuance     bool // apply installation pause to unselected choices
	Bitcoin, Litecoin       *utxo.Rail
	CheckoutOrigin          string
	BuyerUIAssets           fs.FS              // nil uses the compatible checkout
	BuyerUIGRAM             bool               // only with the compiled native GRAM checkout
	BuyerUISupport          BuyerUISupportMode // optional support mode already validated by the gateway
	OwnerOrigin             string
	Store                   Store
	TRON                    *TRONDispatch
	Ethereum                *TRONDispatch
	USDC                    *USDCDispatch
	BNB                     *BNBDispatch
	BNBRead                 *BNBSQLReader
	MerchantProject         func(context.Context, string) (string, error)
	AuthorizeMerchantCreate func(context.Context, *sql.Tx, string, string) error
	MerchantReadProject     func(context.Context, string) (string, error)
	OwnerProject            func(*http.Request, string) error
	AuthorizeOwnerCreate    func(context.Context, *sql.Tx, *http.Request, string) error
	DeliveryState           func(context.Context, string, string) (string, error)

	// BuyerConfirming only reads a recent, bounded provisional observation for
	// this exact invoice. It must not perform RPC or storage writes.
	BuyerConfirming func(orderstore.Order) bool
	// Optional no-I/O hook consumed only by the compatible buyer checkout.
	CheckoutReadyPermit func(*http.Request, orderstore.Order) string

	// The typed reader must be the exact mounted stock store. Nil does not
	// inspect its columns or register any v2 endpoints.
	FixedFiatRead *orderstore.Store

	// Set only on a private HTTP listener reachable through the configured TLS
	// proxy, which preserves Host. No forwarded request header is trusted.
	AllowHTTPBehindTLSProxy bool
}

type Handler struct {
	config  Config
	buyerUI *buyerUIBundle
}

func New(config Config) (*Handler, error) {
	buyer, err := paymentcontract.AdmitTrustedCheckoutOrigin(config.CheckoutOrigin)
	if err != nil || buyer.Base() != config.CheckoutOrigin {
		return nil, errors.New("invalid checkout origin")
	}
	ownerOrigin, err := paymentcontract.AdmitTrustedCheckoutOrigin(config.OwnerOrigin)
	if err != nil || ownerOrigin.Base() != config.OwnerOrigin {
		return nil, errors.New("invalid owner origin")
	}
	if config.Store == nil || config.MerchantProject == nil || config.AuthorizeMerchantCreate == nil || config.OwnerProject == nil || config.AuthorizeOwnerCreate == nil {
		return nil, errors.New("order HTTP dependencies unavailable")
	}
	if config.FixedFiatRead != nil {
		store, ok := config.Store.(*orderstore.Store)
		if !ok || store != config.FixedFiatRead || store.DB == nil || store.CheckoutOrigin != config.CheckoutOrigin {
			return nil, errors.New("fixed fiat reader is not bound to the stock order store")
		}
	}
	if config.BNB != nil && config.BNBRead == nil {
		config.BNBRead = &config.BNB.Reader
	}
	workspace, err := selectBuyerUIBundle(config.BuyerUIAssets, config.BuyerUISupport)
	if err != nil {
		return nil, err
	}
	return &Handler{config: config, buyerUI: workspace}, nil
}

func (h *Handler) Mount(router gin.IRouter) {
	h.MountMerchant(router)
	h.MountBuyer(router)
	h.MountOwner(router)
}

func (h *Handler) MountMerchant(router gin.IRouter) {
	router.POST(MerchantPath, h.merchantCreate)
	if h.config.MerchantReadProject != nil {
		router.GET(MerchantPath, h.merchantRead)
		router.GET(merchantConnectionPath, h.merchantConnection)
		if h.config.FixedFiatRead != nil {
			router.GET(MerchantFixedFiatPath, func(c *gin.Context) { h.merchantReadFixedFiat(c, h.config.FixedFiatRead) })
		}
	}
}

func (h *Handler) MountOwner(router gin.IRouter) {
	router.POST("/api/admin/projects/:project_id/payments", h.ownerCreate)
	if h.config.FixedFiatRead != nil {
		router.GET(ownerFixedFiatPath, func(c *gin.Context) { h.ownerReadFixedFiat(c, h.config.FixedFiatRead) })
	}
	if h.config.BNB != nil {
		router.GET("/api/admin/projects/:project_id/bnb", h.bnbCapability)
	}
	router.GET("/api/admin/projects/:project_id/order-evidence", h.ownerEvidence)
	router.GET("/api/admin/projects/:project_id/orders", h.ownerHistory)
	router.GET("/api/admin/projects/:project_id/orders/:trade_id", h.ownerOrderDetail)
	router.GET("/api/admin/projects/:project_id/orders/:trade_id/diagnostics", h.ownerInvoiceDiagnostics())
}

func (h *Handler) MountBuyer(router gin.IRouter) {
	router.GET(checkoutPrefix+":trade_id", h.checkout)
	router.POST(infoPath, h.info)
	h.mountBuyerAssets(router)
}

func (h *Handler) admit(r *http.Request, origin string, query bool) bool {
	if r.URL == nil || (r.TLS == nil && !h.config.AllowHTTPBehindTLSProxy) ||
		!strings.EqualFold(r.Host, strings.TrimPrefix(origin, "https://")) ||
		r.URL.EscapedPath() != r.URL.Path || r.URL.Fragment != "" || r.URL.ForceQuery ||
		(!query && r.URL.RawQuery != "") {
		return false
	}
	if r.URL.IsAbs() && (r.URL.Scheme != "https" || !strings.EqualFold(r.URL.Host, r.Host) || r.URL.User != nil) {
		return false
	}
	origins := headerValues(r.Header, "Origin")
	return len(origins) == 0 || (len(origins) == 1 && origins[0] == origin)
}

// Only the concrete stock store is known to enforce the replacement guard.
func (h *Handler) usesLockedTONIssuer(method string) bool {
	stock, ok := h.config.Store.(*orderstore.Store)
	return ok && stock != nil && (method == orderstore.TONNativeMethod || method == orderstore.TONUSDTMethod)
}

func (h *Handler) merchantCreate(c *gin.Context) {
	privacy(c)
	if !h.admit(c.Request, h.config.CheckoutOrigin, false) {
		c.Status(http.StatusNotFound)
		return
	}
	token, ok := bearer(c.Request.Header)
	if !ok {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	fields, ok := stringFieldsOptional(c, 2048, []string{"external_order_id", "trade_type", "money", "fiat"},
		[]string{"payment_contract", "expected_project_id", "expected_network", "expected_address", "expected_callback_version"})
	expected, valid := merchantReceiverExpectation(fields)
	if !ok || !valid || !validReference(fields["external_order_id"]) || !validUSD(fields["money"]) ||
		fields["fiat"] != "USD" {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	method, methodErr := h.admitRuntimeMethod(fields, false)
	tronRequested := isEthereum(fields["trade_type"]) || isTRON(fields["trade_type"]) || fields["trade_type"] == "usdc.trc20"
	if methodErr != "" && !tronRequested {
		merchantError(c, http.StatusBadRequest, methodErr)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 18*time.Second)
	defer cancel()
	project, err := h.config.MerchantProject(ctx, token)
	if errors.Is(err, owner.ErrUnauthorized) || (err == nil && project == "") {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	if err != nil {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	if methodErr != "" {
		merchantError(c, http.StatusBadRequest, methodErr)
		return
	}
	ref := fields["external_order_id"]
	if rail := h.utxoMethod(method); rail != nil {
		h.createUTXO(c, c.Request.WithContext(ctx), rail, project, token, orderstore.Intent{ExternalOrderID: ref, PriceUSD: fields["money"]}, expected)
		return
	}
	if isTRON(method) || isEthereum(method) {
		h.tronCreate(c, c.Request.WithContext(ctx), project, token, method, orderstore.Intent{ExternalOrderID: ref, PriceUSD: fields["money"]})
		return
	}
	if method == "usdc.bep20" {
		h.merchantCreateUSDC(c, ctx, project, token, orderstore.Intent{ExternalOrderID: ref, PriceUSD: fields["money"]})
		return
	}
	if method == "bsc.bnb" {
		h.merchantCreateBNB(c, ctx, project, token, orderstore.Intent{ExternalOrderID: ref, PriceUSD: fields["money"]})
		return
	}
	order, created, err := h.createForMethod(ctx, method, project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: fields["money"]},
		func(ctx context.Context, tx *sql.Tx, verifiedProject string) error {
			if err := h.config.AuthorizeMerchantCreate(ctx, tx, token, verifiedProject); err != nil {
				return err
			}
			if h.usesLockedTONIssuer(method) {
				// Stock TON checks the exact reference under its project lock.
				return nil
			}
			return h.guardRuntimeCreate(ctx, tx, verifiedProject, ref, method)
		})
	if err != nil {
		status, code := createError(err)
		merchantError(c, status, code)
		return
	}
	if order.ProjectID != project || order.ExternalOrderID != ref || !validTradeID(order.TradeID) || orderStatus(order.Status) == 0 {
		merchantError(c, http.StatusServiceUnavailable, "order_create_unavailable")
		return
	}
	merchantOrder(c, successStatus(created), order)
}

func (h *Handler) merchantRead(c *gin.Context) {
	privacy(c)
	if !h.admit(c.Request, h.config.CheckoutOrigin, true) {
		c.Status(http.StatusNotFound)
		return
	}
	token, ok := bearer(c.Request.Header)
	if !ok {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	ref, ok := orderQuery(c.Request)
	if !ok {
		merchantError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	project, err := h.config.MerchantReadProject(ctx, token)
	if errors.Is(err, owner.ErrUnauthorized) || (err == nil && project == "") {
		merchantError(c, http.StatusUnauthorized, "credential_authentication_failed")
		return
	}
	if err != nil {
		merchantError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return
	}
	if h.merchantReadUSDC(c, ctx, project, ref) {
		return
	}
	order, err := h.config.Store.Get(ctx, project, ref)
	if errors.Is(err, orderstore.ErrMissing) {
		if o, status, ok := h.readUTXO(ctx, project, ref, false); ok {
			p, e := h.config.MerchantReadProject(ctx, token)
			if status != 200 || e != nil || p != project {
				merchantError(c, 503, "order_read_unavailable")
				return
			}
			h.sendUTXOMerchant(c, o, 200, false)
			return
		}
		if h.merchantReadBNB(c, ctx, project, ref) {
			return
		}
		if o, s, ok := h.tronRead(ctx, project, ref, false); ok {
			if s != 200 {
				merchantError(c, s, "order_read_unavailable")
				return
			}
			p, err := h.config.MerchantReadProject(ctx, token)
			if err != nil || p != project {
				merchantError(c, 503, "order_read_unavailable")
				return
			}
			c.JSON(200, gin.H{"code": 200, "msg": "success", "data": tronMerchant(o)})
			return
		}

		merchantError(c, http.StatusNotFound, "order_not_found")
		return
	}
	if err != nil || order.ProjectID != project || order.ExternalOrderID != ref || !validTradeID(order.TradeID) || orderStatus(order.Status) == 0 {
		merchantError(c, http.StatusServiceUnavailable, "order_read_unavailable")
		return
	}
	merchantOrder(c, http.StatusOK, order)
}

func (h *Handler) info(c *gin.Context) {
	privacy(c)
	if !h.admit(c.Request, h.config.CheckoutOrigin, false) {
		c.Status(http.StatusNotFound)
		return
	}
	fields, ok := stringFields(c, 512, "trade_id")
	if !ok || !validTradeID(fields["trade_id"]) {
		c.JSON(http.StatusBadRequest, gin.H{"status_code": http.StatusBadRequest, "message": "invalid request"})
		return
	}
	data, status := h.buyerSnapshot(c, fields["trade_id"], true)
	if status != http.StatusOK {
		c.JSON(status, gin.H{"status_code": status, "message": "order not available"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status_code": http.StatusOK, "message": "success", "data": data, "request_id": ""})
}

// The browser page and the read API use the same stored projection. Only
// the API refreshes optional confirmation hints and requests a ready permit.
func (h *Handler) buyerSnapshot(c *gin.Context, trade string, poll bool) (any, int) {
	if result, status, handled := h.readFixedFiatBuyer(c, h.config.FixedFiatRead, trade); handled {
		return result, status
	}
	if result, status, handled := h.readUSDCBuyer(c, trade); handled {
		return result, status
	}
	order, status := h.readBuyer(c, trade)
	if status == http.StatusNotFound {
		return h.otherBuyerSnapshot(c, trade, poll)
	}
	if status != http.StatusOK {
		return nil, status
	}
	data := savedBuyerInfo(order)
	now := time.Now()
	if poll && order.TON == nil && order.Status == "waiting" && !now.Before(order.CreatedAt) && now.Before(order.ExpiresAt) &&
		h.config.BuyerConfirming != nil {
		if h.config.BuyerConfirming(order) {
			data.ConfirmationState = "confirming"
		} else if h.config.CheckoutReadyPermit != nil {
			data.CheckoutReadyPermit = h.config.CheckoutReadyPermit(c.Request, order)
		}
	}
	return data, http.StatusOK
}

func (h *Handler) otherBuyerSnapshot(c *gin.Context, trade string, poll bool) (any, int) {
	ctx := c.Request.Context()
	if o, status, ok := h.readUTXO(ctx, "", trade, true); ok {
		if status != http.StatusOK {
			return nil, status
		}
		return utxoBuyer(o), status
	}
	if data, status, handled := h.readBNBBuyer(c, trade); handled {
		return data, status
	}
	var native buyerNativeTerms
	o, status, handled := h.tronReadWithBuyerProfile(ctx, "", trade, true, &native)
	if !handled {
		return nil, http.StatusNotFound
	}
	if status != http.StatusOK {
		return nil, status
	}
	data := tronBuyer(o)
	if native.profile != "" {
		data["ethereum_native_payment_profile"] = native.profile
	}
	if poll {
		h.addBuyerNetworkStatus(c, data, o, native)
	}
	return data, status
}

func (h *Handler) addBuyerNetworkStatus(c *gin.Context, data gin.H, o TRONInvoice, native buyerNativeTerms) {
	watch := native.ethereumPreviewWatchHeld
	// This reports the saved USDC watch, not a transfer or provider status.
	if o.Method == ethrail.USDC && o.Status == "waiting" && watch.Valid {
		data["ethereum_observation_held"] = watch.Bool
	}
	if o.Status != "waiting" && o.Status != "expired" {
		return
	}
	if native.profile == "eip7702-direct-v1" {
		// Plain native observation cannot establish retained delegated credit.
		if native.networkConfirmed {
			data["confirmation_state"] = "network_confirmed"
		}
	} else if isTRON(o.Method) {
		if d := h.config.TRON; d != nil && d.CheckTRONBuyerHint != nil {
			matched, verified := d.CheckTRONBuyerHint(c.Request.Context(), o)
			if matched && verified {
				data["confirmation_state"] = "confirming"
			} else if matched && o.Status == "waiting" {
				data["confirmation_state"] = "unverified"
			}
		}
	} else if d := h.config.Ethereum; watch.Valid && !watch.Bool && d != nil && d.BuyerConfirming != nil && d.BuyerConfirming(o) {
		data["confirmation_state"] = "confirming"
	}
}

func (h *Handler) readBuyer(c *gin.Context, id string) (orderstore.Order, int) {
	if !validTradeID(id) {
		return orderstore.Order{}, http.StatusNotFound
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	order, err := h.config.Store.GetByTradeID(ctx, id)
	if errors.Is(err, orderstore.ErrMissing) {
		return orderstore.Order{}, http.StatusNotFound
	}
	if err != nil || order.TradeID != id || orderStatus(order.Status) == 0 {
		return orderstore.Order{}, http.StatusServiceUnavailable
	}
	return order, http.StatusOK
}
