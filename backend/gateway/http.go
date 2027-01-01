package gateway

import (
	"context"
	"database/sql"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/checkoutsignal"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/ownerweb"
	"github.com/smisla-net/huetix/backend/gateway/publicreleases"
	"github.com/smisla-net/huetix/backend/gateway/telegrambot"
	"github.com/smisla-net/huetix/backend/paymentcontract"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

const Mode = "gateway"

type HTTPConfig struct {
	DemoOrigin                  string
	PreviousDemo                bool
	Bitcoin, Litecoin           *utxo.Rail
	OwnerOrigin, CheckoutOrigin string
	Username, PasswordHash      string
	ProxyNetworks               []netip.Prefix
	OwnerAssets                 fs.FS
	BuyerUIAssets               fs.FS // compiled checkout-only tree; nil uses the compatibility page
	BuyerUIGRAM                 bool  // only with the compiled native GRAM checkout
	Telegram                    *owner.TelegramProjectAPI
	TelegramSettingsState       owner.TelegramSettingsState
	CheckoutSupport             *CheckoutSupportWebAdmission

	// An explicitly commissioned, owner-only frozen country breakdown.
	// Nil leaves the route absent. It is not a setting or capture flag.
	CheckoutCountryAnalytics *owner.CheckoutCountryAnalyticsV1Selection
	CheckoutAudienceDir      string
	UpdateStatus             *owner.UpdateStatusSelection
	PublicReleases           *publicreleases.Feed

	// Separately qualified current schema owner grant-list GET; nil is dark.
	telegramProjectAccessRead  *owner.TelegramProjectAccessReadAdmission
	telegramProjectAccessWrite *owner.TelegramProjectAccessWriteAdmission
	TelegramBot                *telegrambot.Runtime

	// Only an independently commissioned Litecoin regtest fixture read.
	LitecoinRegtestReview *LitecoinRegtestReviewAdmission
	// CheckoutReady is explicitly supplied only by a qualified direct serving scope.
	CheckoutReady *checkoutsignal.Stock
}

// InvoiceOnlyCheckout keeps every issuer aligned with the mounted buyer routes.
func (cfg HTTPConfig) InvoiceOnlyCheckout() bool {
	return cfg.DemoOrigin != "" || cfg.PreviousDemo
}

type PaymentServices struct {
	workspace       *workspaceBSC
	sources         *workspaceSources
	Quote           func(context.Context) (orderstore.Quote, error)
	Ready           func(context.Context, string) (bool, error)
	DeliveryState   func(context.Context, string, string) (string, error)
	SourceStatus    func(context.Context) SourceStatus
	BuyerConfirming func(orderstore.Order) bool
	TONCatalog      bool
	TONSourceMode   owner.TONSourceMode
	TONReady        func(string) bool
	TONQuote        func(context.Context) (orderstore.TONQuote, error)
	TONUSDTQuote    func(context.Context) (orderstore.TONQuote, error)
	usdc            *usdcRuntime
	bnb             *bnbRuntime
	tron            *tronRuntime
	eth             *ethRuntime
	// Only a separately admitted compatible typed profile may set this.
	// Ordinary start (including the hard-OFF profile) does not select it.
	fixedFiatRead       bool
	fixedFiatReadTarget *fixedFiatHTTPReadTarget

	// Selected startup supplies this only after checking the compatible
	// installed profile and its protected project policy. There is no CLI or
	// environment selector here; nil leaves the ordinary merchant route OFF.
	manualRUBCreate  *manualRUBHTTPSelection
	commonManualFiat *commonManualFiatHTTPSelection

	BSCUSDTObservation func(context.Context, string) owner.BSCUSDTObservation
}

type SourceStatus struct {
	State         string `json:"state"`
	Ready         bool   `json:"ready"`
	Cursor        *int64 `json:"cursor"`
	Finalized     *int64 `json:"finalized"`
	Lag           *int64 `json:"lag"`
	LastError     string `json:"last_error,omitempty"`
	ActiveSource  string `json:"active_source,omitempty"`
	FailoverState string `json:"failover_state,omitempty"`
	HeldSource    string `json:"held_source,omitempty"`
}

// manualRUBHTTPSelection is not a grant issuer. It carries the accepted
// installation identity and typed policy to this one HTTP composition point.
// The caller that obtains/selects it is separate from mounting the route.
type manualRUBHTTPSelection struct {
	db             *sql.DB
	checkoutOrigin string
	policy         orderstore.ManualRUBPolicy
}

func (m *manualRUBHTTPSelection) bind(store *orderstore.Store) *orderstore.ManualRUBIssuer {
	if m == nil || store == nil || m.db == nil || m.db != store.DB || m.checkoutOrigin != store.CheckoutOrigin {
		return nil
	}
	// This constructor checks the actual installed issuer function and
	// restricted grants. It cannot provision settings, create the function,
	// broaden authority or fall back to the legacy USD issuer.
	i, err := orderstore.NewManualRUBIssuer(context.Background(), store, m.policy)
	if err != nil {
		return nil
	}
	return i
}

// NewHTTP serves the owner whenever PostgreSQL and auth are usable. Source
// readiness is evaluated independently at invoice publication.
func NewHTTP(db *sql.DB, cfg HTTPConfig, payments PaymentServices) (http.Handler, error) {
	return newHTTPWithRecentBSCQuote(db, cfg, payments, nil)
}

func newHTTPWithRecentBSCQuote(db *sql.DB, cfg HTTPConfig, payments PaymentServices, market *recentBSCMarketQuote) (http.Handler, error) {
	if db == nil || cfg.OwnerAssets == nil || cfg.OwnerOrigin == cfg.CheckoutOrigin {
		return nil, errors.New("invalid gateway HTTP configuration")
	}
	if target := payments.fixedFiatReadTarget; target != nil &&
		(!payments.fixedFiatRead || !target.matches(db, cfg.CheckoutOrigin)) {
		return nil, errFixedFiatRuntimeUnattested
	}
	if selected := payments.commonManualFiat; selected != nil &&
		(selected.target != payments.fixedFiatReadTarget || !selected.target.matches(db, cfg.CheckoutOrigin) ||
			!selected.admit.matchesCommon(db) || payments.manualRUBCreate != nil) {
		return nil, errFixedFiatRuntimeUnattested
	}
	proxied := len(cfg.ProxyNetworks) > 0
	stockSignal := cfg.CheckoutReady
	if proxied || !stockSignal.MatchesOrigin(cfg.CheckoutOrigin) {
		stockSignal = nil
	}
	var issueReadyPermit func(*http.Request, orderstore.Order) string
	if stockSignal != nil {
		issueReadyPermit = stockSignal.Permit
	}
	if live := payments.sources; live != nil {
		payments.TONReady = live.tonReady
		payments.TONQuote = CurrentTONNativeQuote
		payments.TONUSDTQuote = CurrentTONUSDTQuote
	}
	invoiceOnlyCheckout := cfg.InvoiceOnlyCheckout()
	ownerConfig := owner.Config{DemoOrigin: cfg.DemoOrigin, InvoiceOnlyCheckout: invoiceOnlyCheckout, Origin: cfg.OwnerOrigin, CheckoutOrigin: cfg.CheckoutOrigin, Username: cfg.Username,
		PasswordHash: cfg.PasswordHash, EnablePayments: true, TONCatalog: payments.TONCatalog, EnableTONIssuance: payments.TONQuote != nil && payments.TONReady != nil, TONObserved: payments.TONReady, EnableTONUSDTIssuance: payments.TONUSDTQuote != nil && payments.TONReady != nil, TrustProxyTLS: proxied}
	if cfg.Bitcoin != nil && (!cfg.Bitcoin.Bound(db) || cfg.Bitcoin.Method() != utxo.Bitcoin) {
		return nil, utxo.ErrStorage
	}
	if cfg.Litecoin != nil && (!cfg.Litecoin.Bound(db) || cfg.Litecoin.Method() != utxo.Litecoin) {
		return nil, utxo.ErrStorage
	}
	ownerConfig.Bitcoin, ownerConfig.Litecoin = cfg.Bitcoin, cfg.Litecoin
	ownerConfig.Telegram = cfg.Telegram
	ownerConfig.TelegramSettingsState = cfg.TelegramSettingsState
	ownerConfig.BSCUSDTObservation = payments.BSCUSDTObservation
	if live := payments.workspace; live != nil {
		ownerConfig.WorkspaceBSC = live.settings
		ownerConfig.PauseBSC = live.pause
		ownerConfig.BSCUSDTObservation = live.usdtObservation
		ownerConfig.BNBReady = live.bnbReady
		ownerConfig.USDCCatalog = true
		ownerConfig.USDCIssuance = true
		ownerConfig.USDCReady = live.usdcReady
		payments.SourceStatus = live.status
		payments.Ready = live.ready
		payments.BuyerConfirming = live.confirming
	}
	if optional := payments.usdc; optional != nil {
		ownerConfig.USDCCatalog = true
		ownerConfig.USDCIssuance = optional.quote != nil
		ownerConfig.USDCReady = optional.ready
		if obs := optional.observation; obs != nil && obs.recovery != nil {
			ownerConfig.USDCRecovery = obs.recoveryFor
		}
		ownerConfig.USDCReceiverQualified = optional.approvals.admits
		ownerConfig.USDCAnchor = func(ctx context.Context) (uint64, string, uint64, error) {
			h, err := optional.anchor(ctx)
			return h.Height, h.Hash, h.Time, err
		}
	}
	ownerConfig.Ethereum = payments.eth.ownerConfig()
	ownerConfig.TRON = payments.tron.ownerConfig()
	if live := payments.sources; live != nil {
		live.bindOwner(&ownerConfig)
	}
	auth, err := owner.New(db, ownerConfig)
	if err != nil {
		return nil, err
	}
	if payments.Quote == nil {
		payments.Quote = currentQuote
		if selected := payments.commonManualFiat; selected != nil && selected.ownerPolicyRead != nil {
			if market == nil {
				market = &recentBSCMarketQuote{}
			}
			payments.Quote = market.capture(currentQuote)
		} else {
			market = nil
		}
	} else {
		// A caller-supplied quote is not the stock external source.
		market = nil
	}
	orders := &orderstore.Store{DB: db, Quote: payments.Quote, Ready: payments.Ready, CheckoutOrigin: cfg.CheckoutOrigin, TONCatalog: payments.TONCatalog, TONReady: payments.TONReady, TONQuote: payments.TONQuote, TONUSDTQuote: payments.TONUSDTQuote}
	dispatch := payments.usdc.dispatch(cfg.CheckoutOrigin)
	native := payments.bnb.dispatch(cfg.CheckoutOrigin)
	if live := payments.workspace; live != nil {
		orders.SelectBSC = live.selectUSDT
		dispatch, native = live.dispatch(cfg.CheckoutOrigin)
	}
	if dispatch != nil {
		dispatch.LegacyTON = payments.TONCatalog
	}
	var fixedFiat *orderstore.Store
	if payments.fixedFiatRead {
		fixedFiat = orders
	}
	support, supportErr := prepareCheckoutSupportComposition(cfg, orders, auth)
	if supportErr != nil {
		log.Print("optional checkout support routes unavailable")
	}
	buyerUI := cfg.BuyerUIAssets
	var buyerUISupport orderhttp.BuyerUISupportMode
	if a := cfg.CheckoutSupport; a != nil {
		// The already admitted profile determines which compiled capability
		// may replace the compatibility page. A failed active request is not OFF.
		if supportErr != nil || support.buyerIngress() == nil || a.store == nil ||
			a.buyerReceipts || a.ownerReceipts {
			buyerUI = nil
		} else if a.store.LifecycleV1Ready() {
			buyerUISupport = orderhttp.BuyerUISupportLifecycleV3
		} else {
			buyerUISupport = orderhttp.BuyerUISupportWebV1
		}
	}
	tronDispatch, ethDispatch := payments.tron.dispatch(cfg.CheckoutOrigin), payments.eth.dispatch(cfg.CheckoutOrigin)
	if live := payments.sources; live != nil {
		orders.CheckTON = live.checkTON
		live.bindIssuers(cfg.CheckoutOrigin, tronDispatch, ethDispatch)
	}
	api, err := orderhttp.New(orderhttp.Config{DemoCheckout: invoiceOnlyCheckout, VerifyLinkQuote: auth.VerifyLinkQuote, ManagedLinkIssuance: payments.sources != nil, Bitcoin: cfg.Bitcoin, Litecoin: cfg.Litecoin, FixedFiatRead: fixedFiat, BuyerUIAssets: buyerUI, BuyerUIGRAM: cfg.BuyerUIGRAM, BuyerUISupport: buyerUISupport, CheckoutOrigin: cfg.CheckoutOrigin, OwnerOrigin: cfg.OwnerOrigin, Store: orders, USDC: dispatch, BNB: native, TRON: tronDispatch, Ethereum: ethDispatch,
		MerchantProject: auth.MerchantProject, AuthorizeMerchantCreate: auth.AuthorizeMerchantCreate, MerchantReadProject: auth.MerchantReadProject,
		OwnerProject: auth.AuthorizeOwner, AuthorizeOwnerCreate: auth.AuthorizeOwnerCreate, DeliveryState: payments.DeliveryState, BuyerConfirming: payments.BuyerConfirming, CheckoutReadyPermit: issueReadyPermit, AllowHTTPBehindTLSProxy: proxied})
	if err != nil {
		return nil, err
	}
	if live := ownerConfig.Sources; live != nil {
		live.OfferMethods = api.AvailablePayLinkMethods
	}
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	if err := r.SetTrustedProxies(nil); err != nil {
		return nil, err
	}
	r.Use(admitIngressWithCheckoutSupport(cfg.ProxyNetworks, support.buyerIngress()), startObservedRequestDiagnostics(runtimecfg.BuildID(), auth.ObserveHTTPFailure), owner.TONSourceDiagnostics(payments.TONSourceMode))
	r.GET("/livez", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/readyz", readyzHTTP(db))
	r.GET("/runtime", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		s := SourceStatus{State: "unconfigured"}
		if payments.SourceStatus != nil {
			s = payments.SourceStatus(ctx)
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"runtime_mode": Mode, "build_sha": runtimecfg.BuildID(), "source": s, "payment_ready": s.Ready})
	})
	if ownerConfig.Sources != nil {
		r.Use(auth.CheckoutAlias)
	}
	auth.Mount(r)
	// Only the owner may read a separately commissioned local notice.
	auth.MountUpdateStatus(r, cfg.UpdateStatus)
	auth.MountPublicReleases(r, cfg.PublicReleases)
	auth.MountWorkspaceMaintenance(r, cfg.UpdateStatus)
	auth.MountCheckoutAudience(r, cfg.CheckoutAudienceDir)
	if ownerConfig.Sources != nil {
		auth.MountWorkspaceCheckoutReporting(r, cfg.ProxyNetworks, cfg.CheckoutAudienceDir == "", cfg.CheckoutCountryAnalytics == nil || cfg.CheckoutCountryAnalytics.Reader == nil)
	}
	if selected := cfg.CheckoutCountryAnalytics; selected != nil && selected.Reader != nil {
		// Refused selection leaves the optional route dark without blocking payments.
		_ = auth.MountCheckoutCountryAnalyticsV1(r, *selected)
	}
	if write := cfg.telegramProjectAccessWrite; write != nil {
		if err := auth.MountTelegramProjectAccessWrite(r, write); err == nil {
			if bot := cfg.TelegramBot; bot.Matches(db, cfg.Username, cfg.OwnerOrigin) {
				bot.Bind(orders)
				auth.MountTelegramBot(r, bot)
				r.POST(telegrambot.WebhookPrefix+":route", func(c *gin.Context) { bot.Webhook(c.Writer, c.Request) })
			}
		}
	} else if read := cfg.telegramProjectAccessRead; read != nil {
		// A mismatched optional selection cannot take ordinary payments down.
		_ = auth.MountTelegramProjectAccessRead(r, read)
	}
	cfg.LitecoinRegtestReview.mount(r, auth, db, cfg)
	api.Mount(r)
	if ownerConfig.Sources != nil {
		auth.SetWorkspaceMerchantProbe(r)
		api.MountPayLinks(r)
	}
	support.mount(r)
	// No writer when the typed reader is not selected, the store does not
	// match, or the actual callable SQL capability is incomplete. Registered
	// old GET/checkout/drain behavior is independent of this optional write.
	if issuer := payments.manualRUBCreate.bind(fixedFiat); issuer != nil {
		// A refused mount registers no route. Keep the ordinary router usable.
		_ = api.MountFixedFiatMerchantCreate(r, issuer)
	}
	if selected := payments.commonManualFiat; selected != nil {
		if err := api.MountCommonManualFiatOwnerHistory(r, selected.admit.checkCommonReadSnapshot); err != nil {
			return nil, errFixedFiatRuntimeUnattested
		}
		r.GET("/api/admin/projects/:project_id/report/original-currency", auth.OriginalMerchantReportCommonHandler(selected.admit.checkCommonReadSnapshot))
		read := selected.ownerPolicyRead
		policyMounted := read != nil && auth.MountManualFiatOwnerPolicyReadWithComparison(r, read, market.snapshot) == nil
		ownerCreateMounted := false
		if issuer := selected.bind(fixedFiat); issuer != nil {
			_ = api.MountCommonManualFiatMerchantCreate(r, issuer)
			ownerCreateMounted = api.MountCommonManualFiatOwnerCreate(r, issuer, auth) == nil
		}
		if policyMounted {
			_ = auth.MountManualFiatOwnerDiscovery(r, read, ownerCreateMounted)
		}
	}
	if cfg.DemoOrigin != "" {
		origin, err := paymentcontract.AdmitTrustedCheckoutOrigin(cfg.DemoOrigin)
		if err != nil || origin.Base() != cfg.DemoOrigin || strings.Contains(strings.TrimPrefix(cfg.DemoOrigin, "https://"), ":") ||
			ownerConfig.Sources == nil || cfg.CheckoutOrigin == cfg.DemoOrigin || cfg.OwnerOrigin == cfg.DemoOrigin || !cfg.BuyerUIGRAM {
			return nil, errors.New("invalid dedicated demo host")
		}
		// The host must differ even if the other origin spells an explicit port.
		host := strings.TrimPrefix(cfg.DemoOrigin, "https://")
		for _, other := range []string{cfg.OwnerOrigin, cfg.CheckoutOrigin} {
			if strings.EqualFold(strings.Split(strings.TrimPrefix(other, "https://"), ":")[0], host) {
				return nil, errors.New("demo host overlaps an installation host")
			}
		}
		guests := gin.New()
		guests.RedirectTrailingSlash = false
		if err = guests.SetTrustedProxies(nil); err != nil {
			return nil, err
		}
		guests.Use(admitIngress(cfg.ProxyNetworks))
		var demoRate *demoUSDTRateCache
		if payments.sources != nil {
			demoRate = &payments.sources.demoRate
		}
		if err = api.MountDemo(guests, cfg.DemoOrigin, cfg.Username, ownerConfig.Sources.Key, auth.DemoInvoicePrice, demoRate.read); err != nil {
			return nil, err
		}
		if err = ownerweb.MountProfile(guests, cfg.DemoOrigin, proxied, cfg.OwnerAssets, "guest"); err != nil {
			return nil, err
		}
		if err = ownerweb.MountInvoiceOnly(r, cfg.OwnerOrigin, proxied, cfg.OwnerAssets, "owner"); err != nil {
			return nil, err
		}
		if payments.sources != nil {
			payments.sources.demoEstimates.Store(true)
		}
		return demoHosts(cfg, api, r, guests), nil
	}
	if cfg.PreviousDemo {
		if err := ownerweb.MountInvoiceOnly(r, cfg.OwnerOrigin, proxied, cfg.OwnerAssets, ""); err != nil {
			return nil, err
		}
		return demoHosts(cfg, api, r, nil), nil
	}
	if err := ownerweb.Mount(r, cfg.OwnerOrigin, proxied, cfg.OwnerAssets); err != nil {
		return nil, err
	}
	if stockSignal == nil {
		return r, nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if stockSignal.Serve(w, req) {
			return
		}
		r.ServeHTTP(w, owner.WithCheckoutObserved(req, stockSignal.Observed))
	}), nil
}

func readyzHTTP(db *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if failure := probeReadyDB(ctx, db); failure.phase != "" {
			c.Set(readyDBFailureKey, failure)
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.Status(http.StatusOK)
	}
}

func admitIngress(networks []netip.Prefix) gin.HandlerFunc {
	return admitIngressWithCheckoutSupport(networks, nil)
}

func admitIngressWithCheckoutSupport(networks []netip.Prefix, web *checkoutSupportHTTP) gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		// Container health never carries the optional buyer ingress proof.
		if r.Method == http.MethodGet && (r.URL.Path == "/readyz" || r.URL.Path == "/livez") {
			c.Next()
			return
		}
		if r.TLS != nil {
			if web != nil {
				c.Request = web.withAdmittedIngress(r)
			}
			c.Next()
			return
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip, parseErr := netip.ParseAddr(host)
		proto := r.Header.Values("X-Forwarded-Proto")
		if err == nil && parseErr == nil && len(proto) == 1 && proto[0] == "https" {
			for _, network := range networks {
				if network.Contains(ip.Unmap()) {
					if web != nil && network.IsValid() && network.Bits() > 0 {
						c.Request = web.withAdmittedIngress(r)
					}
					c.Next()
					return
				}
			}
		}
		c.AbortWithStatus(http.StatusNotFound)
	}
}

func ProxyNetworks(raw string) ([]netip.Prefix, error) {
	if raw == "" {
		return nil, nil
	}
	var result []netip.Prefix
	for _, entry := range strings.Split(raw, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(entry))
		if err != nil || p.Bits() == 0 {
			return nil, errors.New("invalid trusted proxy network")
		}
		result = append(result, p.Masked())
	}
	return result, nil
}

// Only the invoice page, its sealed assets and status API are public on a
// demo checkout host. Never mount chat, merchant APIs, aliases or pay links.
func demoHosts(cfg HTTPConfig, api *orderhttp.Handler, admin, guests http.Handler) http.Handler {
	buyer := gin.New()
	buyer.RedirectTrailingSlash = false
	buyer.Use(admitIngress(cfg.ProxyNetworks))
	api.MountBuyer(buyer)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case guests != nil && strings.EqualFold(r.Host, strings.TrimPrefix(cfg.DemoOrigin, "https://")):
			guests.ServeHTTP(w, r)
		case strings.EqualFold(r.Host, strings.TrimPrefix(cfg.CheckoutOrigin, "https://")):
			buyer.ServeHTTP(w, r)
		case r.URL.Path == "/livez" || r.URL.Path == "/readyz" || strings.EqualFold(r.Host, strings.TrimPrefix(cfg.OwnerOrigin, "https://")):
			admin.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
