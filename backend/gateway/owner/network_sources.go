package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/coresources"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
)

// Installation-only configuration. Credentials never enter project read
// models, URLs, error text or the public checkout.
type NetworkSources struct {
	OfferMethods        func(context.Context, []string) ([]string, error)
	IssuanceObservation func(string) IssuanceObservation
	Core                *coresources.Store
	Connection          func(context.Context, string) (string, error)
	Key                 []byte
	Market              func(context.Context) map[string]MarketRate
	InvoiceMarket       func(ctx context.Context, method, currency string) map[string]MarketRate
	Read                func(context.Context) (map[string]networksettings.State, error)
	Check               func(context.Context, string) (string, error)
	CheckReserve        func(context.Context, string, string) error
	Prepare             func(context.Context, string, string, int64) (PreparedNetworkSource, error)
	// TRONBalance returns confirmed base-unit digits. An empty asset is unavailable.
	TRONBalance   func(context.Context, string) (trx, usdt string, err error)
	TONConfigured func() bool
}

// PreparedNetworkSource binds a source validation to the exact write the
// owner requested. Resume releases the observer after commit or rollback.
type PreparedNetworkSource struct {
	Save   func(context.Context, *sql.Tx) error
	Resume func()
}

func (s *Service) installationOwner(c *gin.Context) bool {
	session, ok := s.session(c.Request, true)
	if !ok || s.generation != nil || session.Admin != s.config.Username {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return false
	}
	return true
}

func (s *Service) readSources(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	rows, err := s.config.Sources.Read(c.Request.Context())
	if err != nil {
		unavailable(c)
		return
	}
	if s.installationOwner(c) {
		success(c, http.StatusOK, rows)
	}
}

func (s *Service) checkSource(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	name := c.Param("network")
	if !decode(c, &struct{}{}) {
		invalid(c)
		return
	}
	state, err := s.config.Sources.Check(c.Request.Context(), name)
	if err != nil {
		sourceError(c, err)
		return
	}
	if s.installationOwner(c) {
		success(c, http.StatusOK, gin.H{"network": name, "state": state})
	}
}

func sourceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, networksettings.ErrConflict):
		failure(c, http.StatusConflict, "source_conflict")
	case errors.Is(err, networksettings.ErrInvalid):
		invalid(c)
	default:
		failure(c, http.StatusServiceUnavailable, "payment_not_ready")
	}
}

func (s *Service) saveSource(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	name := c.Param("network")
	var req struct {
		Revision *int64 `json:"revision"`
		Value    string `json:"value"`
	}
	if !decode(c, &req) || req.Revision == nil || *req.Revision < 0 || *req.Revision >= 9007199254740991 || !networksettings.Valid(name, req.Value) {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	// Quiesce only this network. Never hold SQL locks over provider I/O.
	prepared, err := s.config.Sources.Prepare(ctx, name, req.Value, *req.Revision)
	if err != nil {
		sourceError(c, err)
		return
	}
	defer prepared.Resume()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if err = prepared.Save(ctx, tx); err != nil {
		sourceError(c, err)
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, http.StatusOK, gin.H{"network": name, "saved": true})
	}
}
