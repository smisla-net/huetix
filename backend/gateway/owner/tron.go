package owner

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
)

const tronCallbackProfile = "epusdt-tron-amount-v1"

var (
	ErrTRONAddressInvalid = errors.New("invalid TRON recipient")
	ErrTRONAddressTaken   = errors.New("TRON recipient assigned to another project")
	ErrTRONNotReady       = errors.New("TRON setup not ready")
	tronShape             = regexp.MustCompile("^(T[1-9A-HJ-NP-Za-km-z]{33}|41[0-9a-fA-F]{40})$")
	tronHex               = regexp.MustCompile("^41[0-9a-f]{40}$")
)

// TRONScanStatus is operator evidence, not a statement that a payment exists
// or that this process can authorize an invoice.
type TRONScanStatus struct {
	Reason         string     `json:"reason"`
	RetryNotBefore *time.Time `json:"retry_not_before,omitempty"`
}

type TRONMethodState struct {
	ReceivingReady  bool            `json:"receiving_ready"`
	IssuanceEnabled bool            `json:"issuance_enabled"`
	QuoteReady      bool            `json:"quote_ready"`
	Scan            *TRONScanStatus `json:"scan,omitempty"`
}

func validTRONScanStatus(s TRONMethodState) bool {
	if s.Scan == nil {
		return true
	}
	if s.ReceivingReady {
		return false
	}
	reason, retry := s.Scan.Reason, s.Scan.RetryNotBefore
	switch reason {
	case "source_backoff":
		return retry != nil && !retry.IsZero() && retry.Year() >= 1 && retry.Year() <= 9999 && retry.Location() == time.UTC
	case "source_unavailable", "history_unavailable", "receipt_pending", "held", "verification_pending", "source_not_configured", "history_rechecking":
		return retry == nil
	default:
		return false
	}
}

type TRONProjectState struct {
	ProjectID          string          `json:"project_id"`
	Address            string          `json:"address"`
	AddressHex         string          `json:"address_hex"`
	CallbackCompatible bool            `json:"callback_compatible"`
	USDT               TRONMethodState `json:"usdt"`
	TRX                TRONMethodState `json:"trx"`
}

// Set runs under an authorized project row lock, before a final cookie-session
// recheck and commit. The store validates Base58Check or canonicalizes hex,
// enforces permanent exclusive ownership and registers a watch without resets.
// The bool selects the original project's TRON callback capability explicitly.
type TRONProjectConfig struct {
	Get func(context.Context, string) (TRONProjectState, error)
	Set func(context.Context, *sql.Tx, string, string, bool) error
}

func (s *Service) currentTRON(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	cfg := s.config.TRON
	if cfg == nil || cfg.Get == nil {
		unavailable(c)
		return
	}
	id := c.Param("project_id")
	state, err := cfg.Get(c.Request.Context(), id)
	if err != nil || state.ProjectID != id ||
		((state.Address == "") != (state.AddressHex == "")) ||
		(state.Address != "" && (len(state.Address) != 34 || !tronShape.MatchString(state.Address) || !tronHex.MatchString(state.AddressHex))) ||
		(state.Address == "" && (state.USDT.ReceivingReady || state.TRX.ReceivingReady || state.USDT.Scan != nil || state.TRX.Scan != nil)) ||
		!validTRONScanStatus(state.USDT) || !validTRONScanStatus(state.TRX) {
		unavailable(c)
		return
	}
	if !s.checkSetupSession(c) {
		return
	}
	success(c, 200, state)
}

func (s *Service) setTRON(c *gin.Context) {
	var req struct {
		Address          string  `json:"address"`
		CallbackContract *string `json:"callback_contract"`
	}
	if !decode(c, &req) || !tronShape.MatchString(req.Address) || req.CallbackContract == nil ||
		(*req.CallbackContract != "" && *req.CallbackContract != tronCallbackProfile) {
		invalid(c)
		return
	}
	cfg := s.config.TRON
	if cfg == nil || cfg.Set == nil {
		unavailable(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	id := c.Param("project_id")
	err := cfg.Set(c.Request.Context(), tx, id, req.Address, *req.CallbackContract == tronCallbackProfile)
	switch {
	case errors.Is(err, ErrTRONAddressInvalid):
		invalid(c)
		return
	case errors.Is(err, ErrTRONAddressTaken):
		failure(c, 409, "address_already_assigned")
		return
	case errors.Is(err, ErrTRONNotReady):
		failure(c, 503, "payment_not_ready")
		return
	case err != nil:
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	// A write acknowledgement is not evidence of chain/scanner readiness.
	success(c, 200, gin.H{"project_id": id, "saved": true})
}
