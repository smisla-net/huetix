package orderhttp

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

type demoPriceReader func(ctx context.Context, project, method, currency, amount string) (owner.InvoicePrice, error)

type guestPrices struct {
	read   demoPriceReader
	slots  chan struct{}
	mu     sync.Mutex
	window time.Time
	total  int
	byPeer map[string]int
}

// Bound market demand across guest sessions at one peer.
// The counters are process-local and independent of the durable invoice quotas.
func (p *guestPrices) admit(peer string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	window := now.Truncate(time.Minute)
	if window.After(p.window) {
		p.window = window
		p.total = 0
		p.byPeer = make(map[string]int)
	}
	if p.total >= 120 || p.byPeer[peer] >= 18 {
		return false
	}
	p.total++
	p.byPeer[peer]++
	return true
}

func (d *guestAPI) invoicePrice(c *gin.Context) {
	input, ok := stringFields(c, 512, "method", "currency", "amount")
	if !ok {
		demoFail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	peer := d.peer(c.Request)
	if peer == "" {
		demoFail(c, http.StatusForbidden, "forbidden")
		return
	}
	select {
	case d.prices.slots <- struct{}{}:
		defer func() { <-d.prices.slots }()
	default:
		demoFail(c, http.StatusTooManyRequests, "limit")
		return
	}
	if !d.prices.admit(peer, time.Now()) {
		demoFail(c, http.StatusTooManyRequests, "limit")
		return
	}

	ctx := c.Request.Context()
	method := input["method"]
	policy, _, err := d.methods(ctx)
	if err != nil {
		demoUnavailable(c)
		return
	}
	idx := slices.IndexFunc(policy.Methods, func(m owner.DemoMethod) bool { return m.Method == method })
	if idx < 0 {
		demoFail(c, http.StatusForbidden, "not_allowed")
		return
	}

	// A guest disconnect must not repeatedly abort the shared market cache's
	// refresh. Complete this bounded read with no writes or response authority.
	quoteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 9*time.Second)
	price, err := d.prices.read(quoteCtx, policy.Project, method, input["currency"], input["amount"])
	cancel()
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, owner.ErrInvoicePriceInvalid):
		demoFail(c, http.StatusBadRequest, "invalid_request")
		return
	case errors.Is(err, owner.ErrInvoicePriceUnavailable):
		demoFail(c, http.StatusConflict, "price_unavailable")
		return
	case errors.Is(err, owner.ErrInvoicePriceOutOfRange):
		demoFail(c, http.StatusConflict, "price_out_of_range")
		return
	case err != nil:
		demoUnavailable(c)
		return
	}

	// Policy or session may have changed while loading the estimate. Return
	// the public price only while the original grant and live method agree.
	active, err := d.active(c.Request)
	if err != nil {
		demoUnavailable(c)
		return
	}
	if !active {
		demoFail(c, http.StatusUnauthorized, "expired")
		return
	}
	current, _, err := d.methods(ctx)
	if err != nil {
		demoUnavailable(c)
		return
	}
	allowed := policy.Methods[idx]
	if current.Project != policy.Project || current.Revision != policy.Revision || !slices.Contains(current.Methods, allowed) {
		demoFail(c, http.StatusForbidden, "not_allowed")
		return
	}
	if !allowed.Allows(price.USD) {
		demoFail(c, http.StatusConflict, "price_out_of_range")
		return
	}
	c.JSON(http.StatusOK, price)
}
