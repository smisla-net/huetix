package owner

import (
	"context"
	"database/sql"
	"errors"
	"regexp"

	"github.com/gin-gonic/gin"
)

const ethCallbackProfile = "epusdt-ethereum-v1"

var (
	ErrEthereumAddressInvalid = errors.New("invalid Ethereum recipient")
	ErrEthereumAddressTaken   = errors.New("Ethereum recipient assigned to another project")
	ErrEthereumNotReady       = errors.New("Ethereum setup not ready")
	ethShape                  = regexp.MustCompile("^0x[0-9a-fA-F]{40}$")
	ethHex                    = regexp.MustCompile("^0x[0-9a-f]{40}$")
)

// EthereumTokenSourceMode is the startup configuration of the ordinary
// ERC-20 scanner only. primary_only means a local source client exists, not
// that credentials, watch readiness, a reserve or native ETH were qualified.
type EthereumTokenSourceMode string

const (
	EthereumTokenSourceNotConfigured        EthereumTokenSourceMode = "not_configured"
	EthereumTokenSourceConfigurationRefused EthereumTokenSourceMode = "configuration_refused"
	EthereumTokenSourcePrimaryOnly          EthereumTokenSourceMode = "primary_only"
)

type EthereumMethodState struct {
	ReceivingReady  bool `json:"receiving_ready"`
	IssuanceEnabled bool `json:"issuance_enabled"`
	QuoteReady      bool `json:"quote_ready"`
}

type EthereumProjectState struct {
	ProjectID          string                  `json:"project_id"`
	Address            string                  `json:"address"`
	AddressHex         string                  `json:"address_hex"`
	CallbackCompatible bool                    `json:"callback_compatible"`
	TokenSourceMode    EthereumTokenSourceMode `json:"ethereum_token_source_mode,omitempty"`
	USDT               EthereumMethodState     `json:"usdt"`
	USDC               *EthereumMethodState    `json:"usdc,omitempty"`
	ETH                *EthereumMethodState    `json:"eth,omitempty"`
}

// Set runs under an authorized project row lock, before a final cookie-session
// recheck and commit. The store validates Base58Check or canonicalizes hex,
// enforces permanent exclusive ownership and registers a watch without resets.
// The bool selects the original project's Ethereum callback capability explicitly.
type EthereumProjectConfig struct {
	Get func(context.Context, string) (EthereumProjectState, error)
	Set func(context.Context, *sql.Tx, string, string, bool) error
}

func (s *Service) currentEthereum(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	cfg := s.config.Ethereum
	if cfg == nil || cfg.Get == nil {
		unavailable(c)
		return
	}
	id := c.Param("project_id")
	state, err := cfg.Get(c.Request.Context(), id)
	if err != nil || state.ProjectID != id ||
		((state.Address == "") != (state.AddressHex == "")) ||
		(state.Address != "" && (len(state.Address) != 42 || !ethShape.MatchString(state.Address) || !ethHex.MatchString(state.AddressHex))) ||
		(state.Address == "" && (state.USDT.ReceivingReady)) {
		unavailable(c)
		return
	}
	if !s.checkSetupSession(c) {
		return
	}
	switch state.TokenSourceMode {
	case EthereumTokenSourceNotConfigured, EthereumTokenSourceConfigurationRefused, EthereumTokenSourcePrimaryOnly:
	default:
		state.TokenSourceMode = "" // An unreported startup result is not a verified status.
	}
	success(c, 200, state)
}

func (s *Service) setEthereum(c *gin.Context) {
	var req struct {
		Address          string  `json:"address"`
		CallbackContract *string `json:"callback_contract"`
	}
	if !decode(c, &req) || !ethShape.MatchString(req.Address) || req.CallbackContract == nil ||
		(*req.CallbackContract != "" && *req.CallbackContract != ethCallbackProfile) {
		invalid(c)
		return
	}
	cfg := s.config.Ethereum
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
	err := cfg.Set(c.Request.Context(), tx, id, req.Address, *req.CallbackContract == ethCallbackProfile)
	switch {
	case errors.Is(err, ErrEthereumAddressInvalid):
		invalid(c)
		return
	case errors.Is(err, ErrEthereumAddressTaken):
		failure(c, 409, "address_already_assigned")
		return
	case errors.Is(err, ErrEthereumNotReady):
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
