package gateway

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"time"
)

// CheckoutSupportInstallation owns the optional support-only pool. It does
// not install schema, grant privileges, enable a project or provide routes.
type CheckoutSupportInstallation struct {
	pool      *sql.DB
	admission *CheckoutSupportWebAdmission
	closed    atomic.Bool
}

// OpenCheckoutSupportInstallation accepts only an explicit process opt-in.
// A connector is supplied by trusted process configuration for the dedicated
// PostgreSQL login, never by the request path. OFF does not inspect or invoke
// it. Failed admission closes the new pool and never touches paymentDB.
func OpenCheckoutSupportInstallation(ctx context.Context, paymentDB *sql.DB, cfg HTTPConfig,
	enabled bool, connector driver.Connector) (*CheckoutSupportInstallation, error) {
	return openCheckoutSupportInstallation(ctx, paymentDB, cfg, enabled, false, connector)
}

func openCheckoutSupportInstallation(ctx context.Context, paymentDB *sql.DB, cfg HTTPConfig,
	enabled, lifecycleV1 bool, connector driver.Connector) (*CheckoutSupportInstallation, error) {
	if !enabled {
		return nil, nil
	}
	if ctx == nil || ctx.Err() != nil || paymentDB == nil || connector == nil || cfg.CheckoutSupport != nil {
		return nil, errCheckoutSupportWebAdmission
	}
	pool := sql.OpenDB(connector)
	pool.SetMaxOpenConns(3)
	pool.SetMaxIdleConns(2)
	pool.SetConnMaxIdleTime(2 * time.Minute)
	pool.SetConnMaxLifetime(20 * time.Minute)
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	admission, err := admitCheckoutSupportWeb(bounded, paymentDB, pool, cfg.OwnerOrigin, cfg.CheckoutOrigin, lifecycleV1)
	if err != nil || admission == nil || bounded.Err() != nil {
		_ = pool.Close()
		return nil, errCheckoutSupportWebAdmission
	}
	return &CheckoutSupportInstallation{pool: pool, admission: admission}, nil
}

// Select applies only this sealed optional authority. Calling it on a nil
// installation explicitly clears any stale setting, so refusal cannot leave
// a prior support route selected. A closed or mismatched install stays OFF.
func (s *CheckoutSupportInstallation) Select(paymentDB *sql.DB, cfg HTTPConfig) (HTTPConfig, error) {
	cfg.CheckoutSupport = nil
	if s == nil {
		return cfg, nil
	}
	if s.closed.Load() || s.admission == nil || s.pool == nil || paymentDB == nil || s.pool == paymentDB ||
		s.admission.paymentDB != paymentDB || cfg.OwnerOrigin != s.admission.ownerOrigin ||
		cfg.CheckoutOrigin != s.admission.checkoutOrigin {
		return cfg, errCheckoutSupportWebAdmission
	}
	cfg.CheckoutSupport = s.admission
	return cfg, nil
}

// Close closes only the dedicated pool and suppresses raw driver errors.
func (s *CheckoutSupportInstallation) Close() error {
	if s == nil || s.pool == nil || s.closed.Swap(true) {
		return nil
	}
	if err := s.pool.Close(); err != nil {
		return errCheckoutSupportWebAdmission
	}
	return nil
}
