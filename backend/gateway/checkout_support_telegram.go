package gateway

import (
	"database/sql"

	"github.com/smisla-net/huetix/backend/gateway/checkoutsupport"
)

// NotificationStore is only available to the matching admitted installation.
// Telegram has no ingress into the transcript. The notification projection
// exposes a short reference, timestamps and receipts, never message bodies.
func (s *CheckoutSupportInstallation) NotificationStore(payment *sql.DB) *checkoutsupport.PostgresStore {
	if s == nil || s.closed.Load() || s.pool == nil || s.admission == nil || payment == nil || s.admission.paymentDB != payment {
		return nil
	}
	return s.admission.store
}
