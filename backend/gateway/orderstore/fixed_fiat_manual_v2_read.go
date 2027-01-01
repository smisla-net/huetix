package orderstore

import (
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

// projectSavedCommonManualFiat binds the stored common terms to this order's
// project, immutable quote columns and exact buyer payment. Source provenance
// is internal; mutable rate settings and current callback pointers are absent.
func projectSavedCommonManualFiat(row fiatorder.CheckoutRowV2, project, raw, sourceRevision string,
	observed time.Time, base, adjustment sql.NullString) (fiatorder.CheckoutV2, error) {
	var zero fiatorder.CheckoutV2
	terms, err := fiatorder.DecodeManualTermsV2(raw)
	if err != nil {
		return zero, ErrUnavailable
	}
	if terms.Rule.ProjectID != project || terms.Rule.ProjectRevision != sourceRevision ||
		!terms.Rule.StartsAt.Equal(observed) || !equalFixedFiatSavedDecimal(base, terms.Allocation.BaseAsset) ||
		!equalFixedFiatSavedDecimal(adjustment, terms.Allocation.Adjustment) {
		return zero, ErrUnavailable
	}
	return fiatorder.ProjectManualCheckoutV3(row, terms)
}
