package gateway

import (
	"context"

	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// BindTelegramProjectAccessRead explicitly qualifies the current schema read
// profile and separate grant-list capability for the owner router. It does
// not select a fiat policy or grant write rights. Ordinary startup calls it
// only when the operator selects project access read on an admitted issuance disabled.
func (a *FixedFiatRuntimeHTTPAdmission) BindTelegramProjectAccessRead(ctx context.Context, cfg HTTPConfig) (HTTPConfig, error) {
	if a == nil || !a.matchesCommon(a.db) || cfg.telegramProjectAccessRead != nil {
		return cfg, errFixedFiatRuntimeUnattested
	}
	if cfg.telegramProjectAccessWrite != nil {
		return cfg, nil
	}
	read, err := owner.AdmitTelegramProjectAccessRead(ctx, a.db, cfg.OwnerOrigin, a.checkCommonReadSnapshot)
	if err != nil {
		return cfg, err
	}
	cfg.telegramProjectAccessRead = read
	return cfg, nil
}
