package gateway

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

// FixedFiatRuntimeHTTPAdmission holds a successful read-only runtime check
// for exactly one stock database handle. An observed profile, exported
// FixedFiatRuntimeState or its fingerprint alone cannot select HTTP routes.
type FixedFiatRuntimeHTTPAdmission struct {
	db           *sql.DB
	state        FixedFiatRuntimeState
	pin          FixedFiatRuntimePin
	commonLedger string
}

// AdmitFixedFiatRuntimeHTTP checks the reviewed startup pin and the actual
// installed catalog before allowing typed HTTP composition. This does not
// install a profile, choose an operator rule or authorize any invoice.
func AdmitFixedFiatRuntimeHTTP(ctx context.Context, db *sql.DB, steps []database.Step, pin FixedFiatRuntimePin) (*FixedFiatRuntimeHTTPAdmission, error) {
	state, err := CheckFixedFiatRuntime(ctx, db, steps, pin)
	if err != nil {
		return nil, err
	}
	out := &FixedFiatRuntimeHTTPAdmission{db: db, state: state, pin: pin}
	if state.Profile == FixedFiatRuntimeManualCommon {
		ledger, ok := fixedFiatRuntimeLedger(state.Profile, steps)
		if !ok {
			return nil, errFixedFiatRuntimeUnattested
		}
		out.commonLedger = ledger
	}
	return out, nil
}

// State returns a description for startup's independent protected-policy
// choice. Changes to the returned copy do not affect HTTP admission.
func (a *FixedFiatRuntimeHTTPAdmission) State() FixedFiatRuntimeState {
	if a == nil {
		return FixedFiatRuntimeState{}
	}
	return a.state
}

// Bind selects typed reads on a freshly composed PaymentServices value. Nil
// policy keeps Create unmounted even when the installed SQL grant exists.
// NewHTTP still checks that the actual Store/checkout origin and the current
// restricted SQL capability match before it mounts the optional writer.
func (a *FixedFiatRuntimeHTTPAdmission) Bind(db *sql.DB, checkoutOrigin string, payments PaymentServices, manual *orderstore.ManualRUBPolicy) (PaymentServices, error) {
	if a == nil || a.db == nil || a.db != db || payments.fixedFiatRead ||
		payments.fixedFiatReadTarget != nil || payments.manualRUBCreate != nil || payments.commonManualFiat != nil {
		return PaymentServices{}, errFixedFiatRuntimeUnattested
	}
	state := a.state
	if (state.Profile != FixedFiatRuntimeReadDrain && state.Profile != FixedFiatRuntimeManual) ||
		(state.Profile != FixedFiatRuntimeManual && state.WriterCapability) {
		return PaymentServices{}, errFixedFiatRuntimeUnattested
	}
	origin, err := paymentcontract.AdmitTrustedCheckoutOrigin(checkoutOrigin)
	if err != nil || origin.Base() != checkoutOrigin {
		return PaymentServices{}, errFixedFiatRuntimeUnattested
	}
	if manual != nil {
		policy := *manual
		if !state.WriterCapability || policy == (orderstore.ManualRUBPolicy{}) || payments.Ready == nil {
			return PaymentServices{}, errFixedFiatRuntimeUnattested
		}
		payments.manualRUBCreate = &manualRUBHTTPSelection{db: db, checkoutOrigin: checkoutOrigin, policy: policy}
	}
	payments.fixedFiatRead = true
	payments.fixedFiatReadTarget = &fixedFiatHTTPReadTarget{db: db, checkoutOrigin: checkoutOrigin}
	return payments, nil
}

// fixedFiatHTTPReadTarget protects the final NewHTTP construction even if a
// caller accidentally reuses a bound PaymentServices value on another DB or
// with a different origin. This is not a second SQL grant or an HTTP input.
type fixedFiatHTTPReadTarget struct {
	db             *sql.DB
	checkoutOrigin string
}

func (t *fixedFiatHTTPReadTarget) matches(db *sql.DB, checkoutOrigin string) bool {
	return t != nil && t.db != nil && t.db == db && t.checkoutOrigin != "" && t.checkoutOrigin == checkoutOrigin
}

// BindCommon selects the common saved-term read/drain surfaces for the same
// restricted pool and checkout origin. Neither a process flag alone nor an
// installed grant alone mounts Create. Rates and currency readiness are
// still checked against protected project revisions in the issuer's own Tx.
func (a *FixedFiatRuntimeHTTPAdmission) BindCommon(db *sql.DB, checkoutOrigin string, p PaymentServices, allowWrite bool) (PaymentServices, error) {
	if !a.matchesCommon(db) || p.fixedFiatRead || p.fixedFiatReadTarget != nil || p.manualRUBCreate != nil || p.commonManualFiat != nil {
		return PaymentServices{}, errFixedFiatRuntimeUnattested
	}
	origin, err := paymentcontract.AdmitTrustedCheckoutOrigin(checkoutOrigin)
	if err != nil || origin.Base() != checkoutOrigin {
		return PaymentServices{}, errFixedFiatRuntimeUnattested
	}
	target := &fixedFiatHTTPReadTarget{db: db, checkoutOrigin: checkoutOrigin}
	p.fixedFiatRead = true
	p.fixedFiatReadTarget = target
	p.commonManualFiat = &commonManualFiatHTTPSelection{target: target, admit: a, issue: allowWrite && a.state.WriterCapability}
	return p, nil
}

// SelectCommonOwnerPolicyRead is the optional startup gate for the owner rate
// view. It never changes issuance or admits a writer. OFF and malformed
// settings return the original bound services without touching PostgreSQL.
func (a *FixedFiatRuntimeHTTPAdmission) SelectCommonOwnerPolicyRead(ctx context.Context, p PaymentServices, setting string) (PaymentServices, error) {
	switch setting {
	case "", "0":
		return p, nil
	case "1":
		return a.BindCommonOwnerPolicyRead(ctx, p)
	default:
		return p, errFixedFiatRuntimeUnattested
	}
}

// BindCommonOwnerPolicyRead is a separate, opt-in qualification after BindCommon.
// No stock binding or NewHTTP call performs it automatically. Refusal returns
// the original payment services so the established routes remain available.
func (a *FixedFiatRuntimeHTTPAdmission) BindCommonOwnerPolicyRead(ctx context.Context, p PaymentServices) (PaymentServices, error) {
	selected := p.commonManualFiat
	if selected == nil || selected.admit != a || selected.target == nil || selected.target != p.fixedFiatReadTarget ||
		!p.fixedFiatRead || p.manualRUBCreate != nil || selected.ownerPolicyRead != nil ||
		!a.matchesCommon(selected.target.db) || selected.target.checkoutOrigin == "" {
		return p, errFixedFiatRuntimeUnattested
	}
	read, err := owner.AdmitManualFiatOwnerPolicyRead(ctx, selected.target.db, selected.target.checkoutOrigin, a.checkCommonReadSnapshot)
	if err != nil {
		return p, err
	}
	bound := *selected
	bound.ownerPolicyRead = read
	p.commonManualFiat = &bound
	return p, nil
}

func (a *FixedFiatRuntimeHTTPAdmission) matchesCommon(db *sql.DB) bool {
	return a != nil && db != nil && a.db == db && a.state.Profile == FixedFiatRuntimeManualCommon &&
		a.pin.Profile == FixedFiatRuntimeManualCommon && a.commonLedger != ""
}

// Report admission is scoped to the report's own authorized repeatable read
// snapshot. It is read-only and rejects catalog or grant drift rather than
// interpreting an unrecognized saved row as USD.
func (a *FixedFiatRuntimeHTTPAdmission) checkCommonReadSnapshot(ctx context.Context, tx *sql.Tx) error {
	if a == nil || a.state.Profile != FixedFiatRuntimeManualCommon || tx == nil {
		return errFixedFiatRuntimeUnattested
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	digest, writer, err := fixedFiatRuntimeSelectedCatalogInTx(bounded, tx, a.pin, a.commonLedger)
	if err != nil {
		return err
	}
	_, err = qualifyFixedFiatRuntimeSnapshot(a.pin, digest, writer)
	return err
}

type commonManualFiatHTTPSelection struct {
	target          *fixedFiatHTTPReadTarget
	admit           *FixedFiatRuntimeHTTPAdmission
	issue           bool
	ownerPolicyRead *owner.ManualFiatOwnerPolicyReadAdmission
}

func (m *commonManualFiatHTTPSelection) bind(store *orderstore.Store) *orderstore.ManualFiatIssuerV2 {
	if m == nil || !m.issue || store == nil || !m.target.matches(store.DB, store.CheckoutOrigin) || !m.admit.matchesCommon(store.DB) {
		return nil
	}
	i, err := orderstore.NewManualFiatIssuerV2(context.Background(), store)
	if err != nil {
		return nil
	}
	return i
}
