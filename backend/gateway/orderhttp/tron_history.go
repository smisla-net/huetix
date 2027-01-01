package orderhttp

import (
	"context"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"sort"
)

// Merge keyset pages by the shared immutable order key. Each candidate
// source is consulted with the SAME cursor/limit and returns only its own
// rails. Never append separately paginated histories or swallow a failed read.
func (h *Handler) tronMixedHistory(ctx context.Context, project string, limit int, cursor *orderstore.HistoryCursor) ([]any, *orderstore.HistoryCursor, error) {
	if h.config.TRON == nil && h.config.Ethereum == nil && h.config.Bitcoin == nil && h.config.Litecoin == nil {
		return nil, nil, orderstore.ErrUnavailable
	}
	var others []any
	var more bool
	if h.config.USDC != nil {
		read := h.runtimeHistory
		if h.config.BNB != nil {
			read = h.runtimeHistoryWithBNB
		}
		rows, next, err := read(ctx, project, limit, cursor)
		if err != nil {
			return nil, nil, err
		}
		others, more = rows, next != nil
	} else {
		legacy, next, err := h.config.Store.ListProjectOrders(ctx, project, limit, cursor)
		if err != nil {
			return nil, nil, err
		}
		for _, o := range legacy {
			row, ok := h.historyOrder(project, o)
			if !ok {
				return nil, nil, orderstore.ErrUnavailable
			}
			others = append(others, row)
		}
		more = next
	}
	if len(others) > limit || more && len(others) != limit {
		return nil, nil, orderstore.ErrUnavailable
	}
	var rows []TRONInvoice
	for _, d := range []*TRONDispatch{h.config.TRON, h.config.Ethereum} {
		if d == nil {
			continue
		}
		if d.ListProject == nil {
			return nil, nil, orderstore.ErrUnavailable
		}
		vs, extra, e := d.ListProject(ctx, project, limit, cursor)
		if e != nil {
			return nil, nil, e
		}
		if len(vs) > limit || extra && len(vs) != limit {
			return nil, nil, orderstore.ErrUnavailable
		}
		for _, v := range vs {
			if (d == h.config.Ethereum) != isEthereum(v.Method) {
				return nil, nil, orderstore.ErrUnavailable
			}
		}
		rows = append(rows, vs...)
		more = more || extra
	}
	if len(others) > limit {
		return nil, nil, orderstore.ErrUnavailable
	}
	type item struct {
		row any
		key orderstore.HistoryCursor
	}
	combined := make([]item, 0, len(others)+len(rows))
	seen := map[string]bool{}
	after := func(a, b orderstore.HistoryCursor) bool {
		return a.CreatedAt.Before(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.TradeID < b.TradeID
	}
	add := func(v any, p string, k orderstore.HistoryCursor) bool {
		if seen[k.TradeID] || p != project || !validTradeID(k.TradeID) || k.CreatedAt.IsZero() || cursor != nil && !after(k, *cursor) {
			return false
		}
		seen[k.TradeID] = true
		combined = append(combined, item{v, k})
		return true
	}
	for _, row := range others {
		var hrow ownerHistoryOrder
		switch o := row.(type) {
		case ownerHistoryOrder:
			hrow = o
		case usdcOwnerHistoryWire:
			hrow = o.ownerHistoryOrder
		case bnbOwnerHistoryWire:
			hrow = o.ownerHistoryOrder
		default:
			return nil, nil, orderstore.ErrUnavailable
		}
		if !add(row, hrow.ProjectID, orderstore.HistoryCursor{CreatedAt: hrow.CreatedAt, TradeID: hrow.TradeID}) {
			return nil, nil, orderstore.ErrUnavailable
		}
	}
	for _, o := range rows {
		if !h.tronValid(o) || o.ProjectID != project {
			return nil, nil, orderstore.ErrUnavailable
		}
		if !add(h.tronHistoryRow(ctx, o), o.ProjectID, orderstore.HistoryCursor{CreatedAt: o.CreatedAt, TradeID: o.TradeID}) {
			return nil, nil, orderstore.ErrUnavailable
		}
	}
	for _, rail := range []*utxo.Rail{h.config.Bitcoin, h.config.Litecoin} {
		if rail == nil {
			continue
		}
		slice, extra, e := rail.List(ctx, project, limit, cursor)
		if e != nil {
			return nil, nil, e
		}
		more = more || extra
		for _, o := range slice {
			if !add(h.utxoOwner(o, false), o.Project, orderstore.HistoryCursor{CreatedAt: o.Created, TradeID: o.Trade}) {
				return nil, nil, orderstore.ErrUnavailable
			}
		}
	}
	sort.Slice(combined, func(i, j int) bool { return after(combined[j].key, combined[i].key) })
	more = more || len(combined) > limit
	if len(combined) > limit {
		combined = combined[:limit]
	}
	results := make([]any, 0, len(combined))
	for _, v := range combined {
		results = append(results, v.row)
	}
	if more {
		return results, &combined[len(combined)-1].key, nil
	}
	return results, nil, nil
}
