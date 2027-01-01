package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/checkoutsupport"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

type checkoutSupportCompositionIngressKey struct{}

type checkoutSupportComposition struct {
	web                  *checkoutSupportHTTP
	inbox, reply, status http.Handler
	ownerReceipts        http.Handler
	proof                *byte
	proxies              []netip.Prefix
}

// prepareCheckoutSupportComposition is called with the same stock orders and
// authenticated owner service that NewHTTP creates. It builds every support
// handler before any registration, so a refused scope cannot leave a partial
// buyer/staff mount. The metadata-only owner status is available when no
// chat handler is selected. It neither opens a pool nor starts a worker.
func prepareCheckoutSupportComposition(cfg HTTPConfig, orders *orderstore.Store,
	auth *owner.Service) (*checkoutSupportComposition, error) {
	a := cfg.CheckoutSupport
	if auth == nil {
		if a == nil {
			return nil, nil
		}
		return nil, errCheckoutSupportWebAdmission
	}
	proof := new(byte)
	admitted := func(request *http.Request) bool {
		return request.Context().Value(checkoutSupportCompositionIngressKey{}) == proof
	}
	cfgOwner := checkoutsupport.OperatorInboxHTTPConfig{
		Origin: cfg.OwnerOrigin, Authorize: auth.AuthorizeOwner, IngressAdmitted: admitted,
	}
	var web *checkoutSupportHTTP
	var policy func(context.Context, string) (bool, error)
	if a != nil {
		web = a.bind(orders, cfg.OwnerOrigin, cfg.CheckoutOrigin)
		if web == nil {
			return nil, errCheckoutSupportWebAdmission
		}
		policy = a.store.OperatorWebPolicy
	}
	cfgStatus := cfgOwner
	cfgStatus.Authorize = func(r *http.Request, project string) error {
		err := auth.AuthorizeOwner(r, project)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, owner.ErrUnauthorized), errors.Is(err, owner.ErrNotFound):
			return checkoutsupport.ErrAccess
		default:
			return checkoutsupport.ErrUnavailable
		}
	}
	status, err := checkoutsupport.NewOperatorStatusHTTP(cfgStatus, policy, web != nil && web.store.LifecycleV1Ready())
	if err != nil {
		return nil, errCheckoutSupportWebAdmission
	}
	out := &checkoutSupportComposition{web: web, status: status, proof: proof, proxies: append([]netip.Prefix(nil), cfg.ProxyNetworks...)}
	if web == nil {
		return out, nil
	}
	service, err := checkoutsupport.New(a.store, web.evidence)
	if err != nil {
		return nil, errCheckoutSupportWebAdmission
	}
	inbox, err := checkoutsupport.NewOperatorInboxHTTP(service, cfgOwner)
	if err != nil {
		return nil, errCheckoutSupportWebAdmission
	}
	reply, err := checkoutsupport.NewOperatorReplyHTTP(service, checkoutsupport.OperatorReplyHTTPConfig{
		Origin: a.ownerOrigin, IngressAdmitted: admitted,
		Authorize: func(request *http.Request, scope checkoutsupport.Scope) error {
			return auth.AuthorizeOwner(request, scope.Project())
		},
	})
	if err != nil {
		return nil, errCheckoutSupportWebAdmission
	}
	out.inbox, out.reply = inbox, reply
	if (a.buyerReceipts || a.ownerReceipts) && a.store.LifecycleV1Ready() {
		return nil, errCheckoutSupportWebAdmission
	}
	if a.buyerReceipts || a.ownerReceipts {
		// Refusal leaves the entire requested receipt selection dark,
		// without taking down the previously admitted v2 conversation.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		pair, err := a.store.AdmitGuestReadReceipts(ctx, a.buyerReceipts, cfg.CheckoutOrigin, web.handler)
		if err != nil || a.buyerReceipts && pair == nil {
			return out, nil
		}
		staff, err := a.store.AdmitOperatorReadReceipts(ctx, a.ownerReceipts, cfg.OwnerOrigin, inbox)
		if err != nil || a.ownerReceipts && staff == nil || ctx.Err() != nil {
			return out, nil
		}
		web.receiptPair, out.ownerReceipts = pair, staff
	}
	return out, nil
}

// buyerIngress and mount are nil-safe. The caller must pass the former to
// the ordinary ingress and then call the latter at the support mount slot.
func (c *checkoutSupportComposition) buyerIngress() *checkoutSupportHTTP {
	if c == nil {
		return nil
	}
	return c.web
}

func (c *checkoutSupportComposition) mount(r gin.IRouter) {
	if c == nil || r == nil {
		return
	}
	mark := func(ctx *gin.Context) {
		ctx.Request = ctx.Request.WithContext(context.WithValue(ctx.Request.Context(), checkoutSupportCompositionIngressKey{}, c.proof))
		ctx.Next()
	}
	guard := admitIngress(c.proxies)
	r.GET(checkoutsupport.OperatorStatusRoute, guard, mark, gin.WrapH(c.status))
	if c.web == nil {
		return
	}
	c.web.mount(r)
	r.POST(checkoutsupport.OperatorInboxRoute, guard, mark, gin.WrapH(c.inbox))
	if c.web.store.LifecycleV1Ready() {
		r.POST(checkoutsupport.OperatorLifecycleRoute, guard, mark, gin.WrapH(c.inbox))
	}
	r.POST(checkoutsupport.OperatorTranscriptRoute, guard, mark, gin.WrapH(c.inbox))
	r.POST(checkoutsupport.OperatorReplyRoute, guard, mark, gin.WrapH(c.reply))
	if c.ownerReceipts != nil {
		r.GET(checkoutsupport.OperatorReadReceiptRoute, guard, mark, gin.WrapH(c.ownerReceipts))
		r.POST(checkoutsupport.OperatorReadReceiptRoute, guard, mark, gin.WrapH(c.ownerReceipts))
	}
}
