package orderhttp

import (
	"context"
	"sort"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

// Both sources use the same strict (created_at,trade_id) cursor and
// validated project. The BNB profile requires the schema9 reader; defaults
// continue calling the exact old history function without BNB fields.
func (h *Handler) runtimeHistoryWithBNB(ctx context.Context, project string, limit int, cursor *orderstore.HistoryCursor) ([]any, *orderstore.HistoryCursor, error) {
	legacy, nextA, err := h.runtimeHistory(ctx, project, limit, cursor)
	if err != nil {
		return nil, nil, err
	}
	native, nextB, err := h.config.BNB.Reader.ListProjectNative(ctx, project, limit, cursor)
	if err != nil {
		return nil, nil, err
	}
	type entry struct {
		value any
		key   orderstore.HistoryCursor
	}
	combined := make([]entry, 0, len(legacy)+len(native))
	seen := map[string]bool{}
	add := func(o ownerHistoryOrder, v any) bool {
		if o.ProjectID != project || !validTradeID(o.TradeID) || o.CreatedAt.IsZero() || seen[o.TradeID] {
			return false
		}
		seen[o.TradeID] = true
		combined = append(combined, entry{v, orderstore.HistoryCursor{CreatedAt: o.CreatedAt, TradeID: o.TradeID}})
		return true
	}
	for _, row := range legacy {
		switch o := row.(type) {
		case ownerHistoryOrder:
			if !add(o, o) {
				return nil, nil, orderstore.ErrUnavailable
			}
		case usdcOwnerHistoryWire:
			if !add(o.ownerHistoryOrder, o) {
				return nil, nil, orderstore.ErrUnavailable
			}
		default:
			return nil, nil, orderstore.ErrUnavailable
		}
	}
	for _, o := range native {
		delivery := "not_started"
		if o.Status == "paid" {
			if h.bnbPaidUnavailable(ctx, o) {
				return nil, nil, orderstore.ErrUnavailable
			}
			delivery = h.deliveryState(ctx, project, o.TradeID)
		}
		row, ok := h.bnbOwnerHistory(project, o.TradeID, delivery, o)
		if !ok || !add(row.ownerHistoryOrder, row) {
			return nil, nil, orderstore.ErrUnavailable
		}
	}
	sort.Slice(combined, func(i, j int) bool {
		a, b := combined[i].key, combined[j].key
		if a.CreatedAt.Equal(b.CreatedAt) {
			return a.TradeID > b.TradeID
		}
		return a.CreatedAt.After(b.CreatedAt)
	})
	more := nextA != nil || nextB != nil || len(combined) > limit
	if len(combined) > limit {
		combined = combined[:limit]
	}
	if more && len(combined) != limit {
		return nil, nil, orderstore.ErrUnavailable
	}
	rows := make([]any, 0, len(combined))
	for _, e := range combined {
		rows = append(rows, e.value)
	}
	if more {
		return rows, &combined[len(combined)-1].key, nil
	}
	return rows, nil, nil
}
