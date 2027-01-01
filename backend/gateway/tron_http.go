package gateway

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func (rt *tronRuntime) dispatch(origin string) *orderhttp.TRONDispatch {
	if rt == nil {
		return nil
	}
	store := rt.store(origin)
	return &orderhttp.TRONDispatch{
		CheckTRONBuyerHint: func(ctx context.Context, o orderhttp.TRONInvoice) (bool, bool) {
			return rt.preview.confirmingRead(ctx, o, rt.previewHintReady)
		},
		ReadInvoiceDiagnostics: store.ReadInvoiceDiagnostics,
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

// The issuance gate already matches the exact watch and the local worker.
// Recheck the local observation after its read in case it was revoked while
// that read was pending. This is only a buyer advisory, never payment status.
func (rt *tronRuntime) previewHintReady(ctx context.Context, method, recipient string, at time.Time) (bool, error) {
	if rt.db == nil {
		return false, nil
	}
	ready, err := rt.receivingReady(ctx, rt.db, method, recipient, at)
	return ready && rt.scanner.ObservedForward(method, recipient), err
}
