package orderhttp

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

const exactOrderIDParameter = "exact_id="

type ownerExactOrderIdentity struct {
	TradeID         string `json:"trade_id"`
	ExternalOrderID string `json:"external_order_id"`
}

// Preserve historical orders independently of live rail readiness. Each
// equality has its own index (trade PK or project/ref unique). The two arms
// can agree on one row; neither arm is a fallback for the other.
const exactStockOrderIdentity = `
 SELECT project_id,trade_id,external_order_id,'stock' AS storage_kind
 FROM huetix_m0.orders WHERE project_id=$1 AND trade_id=$2
 UNION
 SELECT project_id,trade_id,external_order_id,'stock'
 FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`

// The optional registry also contains legacy aliases. Require the persisted
// invoice and the actually mounted network rather than counting an alias,
// an orphan registry row, or invoices for a different deployment profile.
const exactUTXOOrderIdentity = `
 UNION
 SELECT i.project_id,i.trade_id,i.external_order_id,'utxo'
 FROM (
   SELECT project_id,trade_id,external_order_id,method
   FROM huetix_utxo.identities WHERE project_id=$1 AND trade_id=$2
   UNION
   SELECT project_id,trade_id,external_order_id,method
   FROM huetix_utxo.identities WHERE project_id=$1 AND external_order_id=$2
 ) k
 JOIN huetix_utxo.invoices i USING (project_id,trade_id,external_order_id,method)
 WHERE (i.method='bitcoin.btc' AND i.network=$3) OR (i.method='litecoin.ltc' AND i.network=$4)`

// This is an exact identity lookup, not a history page, substring search,
// current checkout link or payment/readiness decision. Full order detail
// remains subject to the ordinary, rail-specific owner readers.
func (h *Handler) ownerExactOrderIdentities(c *gin.Context, project string) {
	r := c.Request
	raw := strings.TrimPrefix(r.URL.RawQuery, exactOrderIDParameter)
	id, err := "", orderstore.ErrInvalid
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 && len(raw) <= 3*128 && !strings.Contains(raw, "&") {
		id, err = url.QueryUnescape(raw)
	}
	if err != nil || !validReference(id) {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	const missing = "order_history_not_found"
	if !h.authorizeOwner(c, r, project, missing) {
		return
	}
	matches, err := h.findExactOrderIdentities(ctx, project, id)
	if !h.authorizeOwner(c, r, project, missing) {
		return
	}
	if err != nil || ctx.Err() != nil {
		ownerError(c, http.StatusServiceUnavailable, "order_history_unavailable")
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": gin.H{
		"lookup_mode": "exact_project_order_identity_v1", "project_id": project, "matches": matches,
	}})
}

func (h *Handler) findExactOrderIdentities(ctx context.Context, project, id string) ([]ownerExactOrderIdentity, error) {
	stock, ok := h.config.Store.(*orderstore.Store)
	if !ok || stock == nil || stock.DB == nil {
		return nil, orderstore.ErrUnavailable
	}
	bitcoin, litecoin := "", ""
	if rail := h.config.Bitcoin; rail != nil {
		if !rail.Bound(stock.DB) || rail.Method() != utxo.Bitcoin || rail.Network() == "" {
			return nil, orderstore.ErrUnavailable
		}
		bitcoin = rail.Network()
	}
	if rail := h.config.Litecoin; rail != nil {
		if !rail.Bound(stock.DB) || rail.Method() != utxo.Litecoin || rail.Network() == "" {
			return nil, orderstore.ErrUnavailable
		}
		litecoin = rail.Network()
	}
	query, args := exactStockOrderIdentity, []any{project, id}
	if bitcoin != "" || litecoin != "" {
		query += exactUTXOOrderIdentity
		args = append(args, bitcoin, litecoin)
	}
	// Both keys are unique per project, but an ID can legally be the
	// external reference of a different invoice. Do not choose a winner.
	// Fetch one extra so a broken uniqueness/provenance invariant fails closed.
	rows, err := stock.DB.QueryContext(ctx, `SELECT project_id,trade_id,external_order_id,storage_kind
 FROM (`+query+`) matches ORDER BY trade_id COLLATE pg_catalog."C",storage_kind LIMIT 3`, args...)
	if err != nil {
		return nil, orderstore.ErrUnavailable
	}
	defer rows.Close()
	out := make([]ownerExactOrderIdentity, 0, 2)
	for rows.Next() {
		var m ownerExactOrderIdentity
		var p, kind string
		if rows.Scan(&p, &m.TradeID, &m.ExternalOrderID, &kind) != nil || p != project ||
			(kind != "stock" && kind != "utxo") ||
			!validTradeID(m.TradeID) || !validReference(m.ExternalOrderID) ||
			(m.TradeID != id && m.ExternalOrderID != id) || len(out) == 2 {
			return nil, orderstore.ErrUnavailable
		}
		for _, prev := range out {
			if prev.TradeID == m.TradeID || prev.ExternalOrderID == m.ExternalOrderID {
				return nil, orderstore.ErrUnavailable
			}
		}
		out = append(out, m)
	}
	if rows.Err() != nil {
		return nil, orderstore.ErrUnavailable
	}
	return out, nil
}
