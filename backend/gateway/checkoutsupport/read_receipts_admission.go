package checkoutsupport

import (
	"context"
	"net/http"
	"time"
)

// A receipt-only installation is intentionally not a lifecycle installation.
// Refuse mixed profiles, even if another component later broadens its probe.
const pgReceiptOnlyV2 = `
SELECT (` + supportRuntimeScope + `) AND (` + pgReadReceiptScope + `) AND EXISTS (
 SELECT FROM pg_catalog.pg_namespace n WHERE n.nspname='huetix_checkout_support'
   AND pg_catalog.obj_description(n.oid,'pg_namespace')='huetix-checkout-support-storage-v2'
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_class c
                   WHERE c.relnamespace=n.oid AND c.relname='ticket_lifecycle')
)`

type guestReceiptStore interface {
	Store
	receiptStore
	checkReceiptV2(context.Context) error
}

func (s *PostgresStore) checkReceiptV2(ctx context.Context) error {
	var ok bool
	if s == nil || s.db == nil || s.db.QueryRowContext(ctx, pgReceiptOnlyV2).Scan(&ok) != nil || !ok {
		return ErrUnavailable
	}
	return nil
}

// GuestReadReceiptPair is sealed to one pre-existing, admitted guest service.
// The zero value has no handler. The legacy handler is never modified.
type GuestReadReceiptPair struct {
	base *guestHTTP
	read http.Handler
}

type receiptSnapshotKey struct{}

// AdmitGuestReadReceipts is an explicit trusted startup choice. Supply
// the installation's canonical configured checkout origin, not a header.
// OFF does not open a pool, query storage or issue any handler.
func (s *PostgresStore) AdmitGuestReadReceipts(ctx context.Context, enabled bool, origin string,
	base http.Handler) (*GuestReadReceiptPair, error) {
	return admitGuestReadReceipts(ctx, enabled, origin, base, s)
}

func admitGuestReadReceipts(parent context.Context, enabled bool, origin string, base http.Handler,
	store guestReceiptStore) (*GuestReadReceiptPair, error) {
	if !enabled {
		return nil, nil
	}
	g, ok := base.(*guestHTTP)
	if !ok || g == nil || g.s == nil || store == nil || g.s.store != store || parent == nil ||
		parent.Err() != nil || !validReceiptOrigin(origin) || origin != g.origin {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if store.checkReceiptV2(ctx) != nil || ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	read, err := newReadReceiptHTTP(g)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &GuestReadReceiptPair{base: g, read: read}, nil
}

// Handlers returns the paired GET /messages adapter and /read handler.
// Neither installs a route. Keep open and send on the legacy guest handler.
func (p *GuestReadReceiptPair) Handlers() (messages, read http.Handler) {
	if p == nil || p.base == nil || p.read == nil {
		return nil, nil
	}
	messages = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r == nil || r.Method != http.MethodGet {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if len(r.Header.Values(GuestReadProofHeader)) != 0 {
			r = r.WithContext(context.WithValue(r.Context(), receiptSnapshotKey{}, p))
		}
		p.base.ServeHTTP(w, r)
	})
	return messages, p.read
}
