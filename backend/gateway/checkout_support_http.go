package gateway

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/checkoutsupport"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

const (
	checkoutSupportBase               = "/pay/checkout/"
	checkoutSupportOpenSuffix         = "support/open"
	checkoutSupportReadSuffix         = "support/messages"
	checkoutSupportAvailabilitySuffix = "support/availability"
	checkoutSupportPerMinute          = 120
	checkoutSupportPerProject         = 60
)

var errCheckoutSupportWebAdmission = errors.New("optional checkout support web admission unavailable")

// CheckoutSupportWebAdmission seals a dedicated, audited support pool to one
// ordinary payment pool and its configured origins. Its fields are not an
// enable switch or something a request can supply.
type CheckoutSupportWebAdmission struct {
	paymentDB                   *sql.DB
	store                       *checkoutsupport.PostgresStore
	ownerOrigin, checkoutOrigin string
	buyerHost                   string

	// Ordinary startup requests both sides on a copy of the validated
	// web admission. Only the isolated fixture selects a single side.
	buyerReceipts, ownerReceipts bool
}

// AdmitCheckoutSupportWeb is the explicit operator startup seam. The caller
// owns both pool lifetimes; supportDB must use the separately administered
// support runtime identity. This performs only reads, installs nothing, and
// grants no role privileges. Failure can leave ordinary checkout up without
// setting HTTPConfig.CheckoutSupport.
func AdmitCheckoutSupportWeb(ctx context.Context, paymentDB, supportDB *sql.DB, ownerOrigin, checkoutOrigin string) (*CheckoutSupportWebAdmission, error) {
	return admitCheckoutSupportWeb(ctx, paymentDB, supportDB, ownerOrigin, checkoutOrigin, false)
}

func admitCheckoutSupportWeb(ctx context.Context, paymentDB, supportDB *sql.DB, ownerOrigin, checkoutOrigin string,
	lifecycleV1 bool) (*CheckoutSupportWebAdmission, error) {
	if ctx == nil || paymentDB == nil || supportDB == nil || paymentDB == supportDB {
		return nil, errCheckoutSupportWebAdmission
	}
	owner, ownerErr := paymentcontract.AdmitTrustedCheckoutOrigin(ownerOrigin)
	buyer, buyerErr := paymentcontract.AdmitTrustedCheckoutOrigin(checkoutOrigin)
	if ownerErr != nil || buyerErr != nil || owner.Base() != ownerOrigin || buyer.Base() != checkoutOrigin {
		return nil, errCheckoutSupportWebAdmission
	}
	ownerURL, ownerErr := url.Parse(ownerOrigin)
	buyerURL, buyerErr := url.Parse(checkoutOrigin)
	if ownerErr != nil || buyerErr != nil || ownerURL.Hostname() == buyerURL.Hostname() {
		return nil, errCheckoutSupportWebAdmission
	}
	probe := checkoutsupport.NewPostgresStore
	if lifecycleV1 {
		probe = checkoutsupport.NewLifecycleV1Store
	}
	store, err := probe(ctx, supportDB)
	if err != nil || store == nil {
		return nil, errCheckoutSupportWebAdmission
	}
	return &CheckoutSupportWebAdmission{paymentDB: paymentDB, store: store, ownerOrigin: ownerOrigin,
		checkoutOrigin: checkoutOrigin, buyerHost: buyerURL.Host}, nil
}

type checkoutSupportHTTP struct {
	handler            http.Handler
	receiptPair        *checkoutsupport.GuestReadReceiptPair
	buyerHost          string
	buyerOrigin        string
	orders             *orderstore.Store
	store              *checkoutsupport.PostgresStore
	readSlots          chan struct{}
	budget             checkoutSupportBudget
	availabilitySlot   chan struct{}
	availabilityBudget checkoutSupportBudget
}

func (a *CheckoutSupportWebAdmission) bind(orders *orderstore.Store, ownerOrigin, checkoutOrigin string) *checkoutSupportHTTP {
	if a == nil || a.store == nil || orders == nil || a.paymentDB == nil || a.paymentDB != orders.DB ||
		a.ownerOrigin != ownerOrigin || a.checkoutOrigin != checkoutOrigin || orders.CheckoutOrigin != checkoutOrigin {
		return nil
	}
	web := &checkoutSupportHTTP{orders: orders, store: a.store, buyerHost: a.buyerHost, buyerOrigin: a.checkoutOrigin,
		readSlots: make(chan struct{}, 2), availabilitySlot: make(chan struct{}, 1)}
	service, err := checkoutsupport.New(a.store, web.evidence)
	if err != nil {
		return nil
	}
	web.handler, err = checkoutsupport.NewGuestHTTP(service, checkoutsupport.GuestHTTPConfig{
		Origin: a.checkoutOrigin, Resolve: web.resolve, IngressAdmitted: web.ingressAdmitted, Admit: web.admitProject,
	})
	if err != nil {
		return nil
	}
	return web
}

func (web *checkoutSupportHTTP) mount(router gin.IRouter) {
	if web == nil {
		return
	}
	router.HEAD(checkoutSupportBase+":trade_id/"+checkoutSupportAvailabilitySuffix, web.available)
	handler := gin.WrapH(web.handler)
	router.POST(checkoutSupportBase+":trade_id/"+checkoutSupportOpenSuffix, handler)
	if web.store.LifecycleV1Ready() {
		router.GET(checkoutsupport.GuestLifecycleRoute, handler)
	}
	messages, read := web.receiptPair.Handlers()
	if messages == nil || read == nil {
		router.GET(checkoutSupportBase+":trade_id/"+checkoutSupportReadSuffix, handler)
	} else {
		router.GET(checkoutSupportBase+":trade_id/"+checkoutSupportReadSuffix, gin.WrapH(messages))
		router.GET(checkoutsupport.GuestReadReceiptRoute, gin.WrapH(read))
		router.POST(checkoutsupport.GuestReadReceiptRoute, gin.WrapH(read))
	}
	router.POST(checkoutSupportBase+":trade_id/"+checkoutSupportReadSuffix, handler)
}

type checkoutSupportIngressKey struct{}

// Mark only exact candidate buyer paths after the stock ingress accepted
// this request. Never inspect forwarded headers or synthesize r.TLS here.
func (web *checkoutSupportHTTP) withAdmittedIngress(r *http.Request) *http.Request {
	if web == nil || r.URL == nil || r.Host != web.buyerHost || !strings.HasPrefix(r.URL.Path, checkoutSupportBase) ||
		r.URL.RawPath != "" || r.URL.EscapedPath() != r.URL.Path {
		return r
	}
	trade, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, checkoutSupportBase), "/")
	if !ok || len(trade) != 18 ||
		!(rest == checkoutSupportAvailabilitySuffix && r.Method == http.MethodHead ||
			rest == checkoutSupportOpenSuffix && r.Method == http.MethodPost ||
			rest == checkoutsupport.GuestLifecyclePath && r.Method == http.MethodGet && web.store.LifecycleV1Ready() ||
			(rest == checkoutSupportReadSuffix || web.receiptPair != nil && rest == checkoutsupport.GuestReadReceiptSuffix) &&
				(r.Method == http.MethodGet || r.Method == http.MethodPost)) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), checkoutSupportIngressKey{}, web))
}

func (web *checkoutSupportHTTP) ingressAdmitted(r *http.Request) bool {
	return r.Context().Value(checkoutSupportIngressKey{}) == web
}

// Availability is a one-bit read for the exact buyer checkout. It never opens a
// ticket, sets a cookie, or changes the authoritative write-time policy check.
// A separate bounded lane cannot exhaust active support's request budget.
func (web *checkoutSupportHTTP) available(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	r := c.Request
	query := r.URL
	site := r.Header.Values("Sec-Fetch-Site")
	origin := r.Header.Values("Origin")
	if !web.ingressAdmitted(r) || r.RequestURI != query.Path || query.Host != "" || query.Scheme != "" || query.Opaque != "" ||
		query.RawQuery != "" || query.Fragment != "" || query.ForceQuery || r.ContentLength != 0 ||
		len(r.TransferEncoding) != 0 || len(site) != 1 || site[0] != "same-origin" ||
		len(origin) > 1 || len(origin) == 1 && origin[0] != web.buyerOrigin {
		c.Status(http.StatusNotFound)
		return
	}
	select {
	case web.availabilitySlot <- struct{}{}:
		defer func() { <-web.availabilitySlot }()
	default:
		c.Status(http.StatusNotFound)
		return
	}
	if !web.availabilityBudget.take(time.Now(), "") {
		c.Status(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 750*time.Millisecond)
	defer cancel()
	scope, _, err := web.saved(ctx, c.Param("trade_id"))
	if err != nil || !web.availabilityBudget.take(time.Now(), scope.Project()) || !web.store.WebAvailable(ctx, scope) {
		c.Status(http.StatusNotFound)
		return
	}
	writeCheckoutSupportAvailable(c.Writer, web.store.LifecycleV1Ready())
}

// Only the exact successful, no-store saved-order oracle above reveals the
// configured dialect. This marker is not a cookie, ticket or authorization.
func writeCheckoutSupportAvailable(w http.ResponseWriter, lifecycleV3 bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Huetix-Checkout-Support", "web-v1")
	if lifecycleV3 {
		w.Header().Set("X-Huetix-Checkout-Support-Lifecycle", "v3")
	}
	w.WriteHeader(http.StatusNoContent)
}

// Project selection comes from the stock read of the saved invoice. The first
// mount deliberately only recognizes the existing BSC/USDT legacy reader. No
// quote, provider, speculative status, user-supplied project or balance is
// accessed by this seam.
func (web *checkoutSupportHTTP) saved(ctx context.Context, trade string) (checkoutsupport.Scope, checkoutsupport.PaymentSummary, error) {
	select {
	case web.readSlots <- struct{}{}:
		defer func() { <-web.readSlots }()
	default:
		return checkoutsupport.Scope{}, checkoutsupport.PaymentSummary{}, checkoutsupport.ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	o, err := web.orders.GetByTradeID(bounded, trade)
	if err != nil || o.TradeID != trade || o.TON != nil || o.ChainID != orderstore.ChainID || o.TokenContract != orderstore.TokenContract {
		return checkoutsupport.Scope{}, checkoutsupport.PaymentSummary{}, checkoutsupport.ErrAccess
	}
	scope, err := checkoutsupport.CheckoutScope(o.ProjectID, o.TradeID)
	if err != nil {
		return checkoutsupport.Scope{}, checkoutsupport.PaymentSummary{}, checkoutsupport.ErrAccess
	}
	switch status := checkoutsupport.PaymentStatus(o.Status); status {
	case checkoutsupport.Waiting, checkoutsupport.Paid, checkoutsupport.Expired, checkoutsupport.Cancelled:
		return scope, checkoutsupport.PaymentSummary{Method: "usdt.bep20", Status: status}, nil
	default:
		return checkoutsupport.Scope{}, checkoutsupport.PaymentSummary{}, checkoutsupport.ErrAccess
	}
}

func (web *checkoutSupportHTTP) resolve(ctx context.Context, trade string) (checkoutsupport.Scope, error) {
	if !web.budget.take(time.Now(), "") {
		return checkoutsupport.Scope{}, checkoutsupport.ErrCapacity
	}
	scope, _, err := web.saved(ctx, trade)
	return scope, err
}

func (web *checkoutSupportHTTP) evidence(ctx context.Context, scope checkoutsupport.Scope) (checkoutsupport.PaymentSummary, error) {
	actual, view, err := web.saved(ctx, scope.Trade())
	if err != nil || actual != scope {
		return checkoutsupport.PaymentSummary{}, checkoutsupport.ErrAccess
	}
	return view, nil
}

func (web *checkoutSupportHTTP) admitProject(_ context.Context, scope checkoutsupport.Scope) error {
	if !web.budget.take(time.Now(), scope.Project()) {
		return checkoutsupport.ErrCapacity
	}
	// This is only an admission budget. The support store enforces the
	// current project policy/epoch with its own role inside every operation.
	return nil
}

// Fixed-window admission is process-local, policy-free and bounded: an
// already-admitted installation request can claim at most one project entry
// in this window. No buyer identity or address is kept.
type checkoutSupportBudget struct {
	mu       sync.Mutex
	start    time.Time
	total    uint16
	projects map[string]uint16
}

func (b *checkoutSupportBudget) take(now time.Time, project string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.start.IsZero() || now.Sub(b.start) >= time.Minute {
		b.start, b.total, b.projects = now, 0, make(map[string]uint16)
	}
	if project == "" {
		if b.total >= checkoutSupportPerMinute {
			return false
		}
		b.total++
		return true
	}
	if b.projects[project] >= checkoutSupportPerProject || len(b.projects) >= checkoutSupportPerMinute && b.projects[project] == 0 {
		return false
	}
	b.projects[project]++
	return true
}
