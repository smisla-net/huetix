package checkoutsupport

import (
	"context"
	"net/http"
	"time"
)

// AdmitOperatorReadReceipts selects the existing operator authority only.
// Do not issue a guest handler or request a checkout credential here.
func (s *PostgresStore) AdmitOperatorReadReceipts(parent context.Context, enabled bool, origin string,
	base http.Handler) (http.Handler, error) {
	if !enabled {
		return nil, nil
	}
	o, ok := base.(*operatorInboxHTTP)
	if !ok || o == nil || o.service == nil || s == nil || o.service.store != s || parent == nil ||
		parent.Err() != nil || !validReceiptOrigin(origin) || origin != o.origin {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if s.checkReceiptV2(ctx) != nil || ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	return NewReadReceiptHTTP(o)
}
