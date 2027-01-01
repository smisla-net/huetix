package gateway

import (
	"context"
	"database/sql"

	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// BindTelegramProjectAccessWrite explicitly qualifies the two owner grant
// functions for the ordinary current schema runtime with the manual fiat writer OFF.
func (a *FixedFiatRuntimeHTTPAdmission) BindTelegramProjectAccessWrite(ctx context.Context, cfg HTTPConfig) (HTTPConfig, error) {
	if a == nil || !a.matchesCommon(a.db) || a.state.WriterCapability || a.pin.RequireProjectInvoiceCreatedHook ||
		cfg.telegramProjectAccessWrite != nil || cfg.telegramProjectAccessRead != nil {
		return cfg, errFixedFiatRuntimeUnattested
	}
	write, err := owner.AdmitTelegramProjectAccessWrite(ctx, a.db, cfg.OwnerOrigin, a.checkTelegramProjectAccessWriteStock)
	if err != nil {
		return cfg, err
	}
	cfg.telegramProjectAccessWrite = write
	return cfg, nil
}

func (a *FixedFiatRuntimeHTTPAdmission) checkTelegramProjectAccessWriteStock(ctx context.Context, tx *sql.Tx) error {
	digest, writer, err := fixedFiatRuntimeSelectedCatalogInTx(ctx, tx, a.pin, a.commonLedger)
	if err != nil {
		return err
	}
	state, err := qualifyFixedFiatRuntimeSnapshot(a.pin, digest, writer)
	if err != nil || state != a.state {
		return errFixedFiatRuntimeUnattested
	}
	return nil
}
