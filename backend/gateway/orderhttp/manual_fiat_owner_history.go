package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const ownerOriginalCurrencyOrdersPath = "/api/admin/projects/:project_id/original-currency-orders"

// MountCommonManualFiatOwnerHistory is called only by the separately
// attested common-runtime composition. It does not select a profile or add a
// route to ordinary startup. As with merchant typed reads, the typed and
// ordinary HTTP stores must be the same configured concrete stock store.
func (h *Handler) MountCommonManualFiatOwnerHistory(router gin.IRouter, admit func(context.Context, *sql.Tx) error) error {
	if h == nil || router == nil || admit == nil || h.config.FixedFiatRead == nil || h.config.OwnerProject == nil {
		return orderstore.ErrUnavailable
	}
	ordinary, ok := h.config.Store.(*orderstore.Store)
	if !ok || ordinary == nil || ordinary.DB == nil || ordinary != h.config.FixedFiatRead {
		return orderstore.ErrUnavailable
	}
	router.GET(ownerOriginalCurrencyOrdersPath, func(c *gin.Context) { h.ownerOriginalCurrencyOrders(c, ordinary, admit, false) })
	router.GET(ownerOriginalCurrencyOrdersPath+"/:trade_id", func(c *gin.Context) { h.ownerOriginalCurrencyOrders(c, ordinary, admit, true) })
	return nil
}

func (h *Handler) ownerOriginalCurrencyOrders(c *gin.Context, store *orderstore.Store,
	admit func(context.Context, *sql.Tx) error, exact bool) {
	privacy(c)
	r, project := c.Request, c.Param("project_id")
	const missingCode = "order_history_not_found"
	if r.Method != http.MethodGet || !h.admit(r, h.config.OwnerOrigin, !exact) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, missingCode) {
		return
	}
	var limit int
	var before *orderstore.HistoryCursor
	var trade *string
	if exact {
		id := c.Param("trade_id")
		if !validTradeID(id) {
			ownerError(c, http.StatusNotFound, missingCode)
			return
		}
		limit, trade = 1, &id
	} else {
		var ok bool
		limit, before, ok = historyQuery(r, project)
		if !ok {
			ownerError(c, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	orders, more, err := store.ReadManualFiatOwnerHistory(ctx, project, limit, before, trade, admit)
	if !h.authorizeOwner(c, r, project, missingCode) {
		return
	}
	if errors.Is(err, orderstore.ErrMissing) {
		ownerError(c, http.StatusNotFound, missingCode)
		return
	}
	if err != nil || len(orders) > limit || (more && len(orders) != limit) {
		ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
		return
	}
	if exact {
		if len(orders) != 1 || more || orders[0].TradeID != *trade {
			ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": orders[0]})
		return
	}
	var next *string
	if more {
		last := orders[len(orders)-1]
		value := historyCursor(project, last.CreatedAt, last.TradeID)
		next = &value
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": gin.H{"orders": orders, "next_cursor": next}})
}
