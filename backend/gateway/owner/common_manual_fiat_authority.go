package owner

import (
	"context"
	"database/sql"
	"net/http"
)

// CommonManualFiatOwnerAuthority only attaches the ordinary owner auth to
// the exact stock payment DB and origins. It grants no merchant key, rate,
// protected SQL right, issuer capability, or experimental owner profile.
type CommonManualFiatOwnerAuthority struct {
	service *Service
}

func (s *Service) BindCommonManualFiatOwnerAuthority(db *sql.DB, ownerOrigin, checkoutOrigin string) (*CommonManualFiatOwnerAuthority, error) {
	if s == nil || db == nil || s.db != db || s.generation != nil || !s.config.EnablePayments ||
		ownerOrigin == "" || ownerOrigin == checkoutOrigin || s.config.Origin != ownerOrigin || s.config.CheckoutOrigin != checkoutOrigin {
		return nil, ErrUnauthorized
	}
	return &CommonManualFiatOwnerAuthority{service: s}, nil
}

// Check uses the same concrete owner session and project, with the stock
// project verifier's own SQL path. A nil tx is only for the request/reply
// boundary; the caller's write authorizer must require the actual locked tx.
func (a *CommonManualFiatOwnerAuthority) Check(ctx context.Context, tx *sql.Tx, r *http.Request, project string) error {
	if a == nil || a.service == nil || ctx == nil ||
		r == nil || r.Method != http.MethodPost || a.service.generation != nil || !a.service.config.EnablePayments {
		return ErrUnauthorized
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s := a.service
	before, ok := s.session(r, true)
	if !ok {
		return ErrUnauthorized
	}
	var err error
	if tx == nil {
		err = s.AuthorizeOwner(r, project)
	} else {
		err = s.AuthorizeOwnerCreate(ctx, tx, r, project)
	}
	// Ownership I/O may race revocation. Both the allocator probe/final
	// Tx and response side must refuse the result of a now-revoked session.
	after, ok := s.session(r, true)
	if !ok || after != before {
		return ErrUnauthorized
	}
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	return err
}
