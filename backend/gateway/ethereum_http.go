package gateway

import (
	"context"
	"database/sql"

	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func (rt *ethRuntime) dispatch(origin string) *orderhttp.TRONDispatch {
	if rt == nil {
		return nil
	}
	store := rt.store(origin)
	return &orderhttp.TRONDispatch{
		ReadInvoiceDiagnostics: store.ReadInvoiceDiagnostics,
		BuyerConfirming: func(o orderhttp.TRONInvoice) bool {
			if o.Method == "ethereum.eth" {
				return rt.confirmingNativePreview(o)
			}
			return rt.confirmingTokenPreview(o)
		},
		CreateAuthorized: func(ctx context.Context, project, method string, intent orderstore.Intent, auth func(context.Context, *sql.Tx, string) error) (orderhttp.TRONInvoice, bool, error) {
			v, b, e := store.CreateAuthorized(ctx, project, method, intent, auth)
			return orderhttp.TRONInvoice(v), b, e
		},
		Get: func(ctx context.Context, project, id string) (orderhttp.TRONInvoice, error) {
			v, e := store.Get(ctx, project, id)
			return orderhttp.TRONInvoice(v), e
		},
		GetByTrade: func(ctx context.Context, id string) (orderhttp.TRONInvoice, error) {
			v, e := store.GetByTrade(ctx, id)
			return orderhttp.TRONInvoice(v), e
		},
		GetBuyerByTrade: func(ctx context.Context, id string) (orderhttp.TRONInvoice, bool, error) {
			v, delegated, e := store.GetBuyerByTrade(ctx, id)
			return orderhttp.TRONInvoice(v), delegated, e
		},
		GetBuyerProgressByTrade: func(ctx context.Context, id string) (orderhttp.TRONInvoice, orderstore.EthereumBuyerProgress, error) {
			v, progress, e := store.GetBuyerProgressByTrade(ctx, id)
			return orderhttp.TRONInvoice(v), progress, e
		},
		GetByProjectTrade: func(ctx context.Context, project, id string) (orderhttp.TRONInvoice, error) {
			v, e := store.GetByProjectTrade(ctx, project, id)
			return orderhttp.TRONInvoice(v), e
		},
		ListProject: func(ctx context.Context, project string, limit int, cursor *orderstore.HistoryCursor) ([]orderhttp.TRONInvoice, bool, error) {
			vs, more, e := store.ListProject(ctx, project, limit, cursor)
			if e != nil {
				return nil, false, e
			}
			result := make([]orderhttp.TRONInvoice, len(vs))
			for i, v := range vs {
				result[i] = orderhttp.TRONInvoice(v)
			}
			return result, more, nil
		},
	}
}
