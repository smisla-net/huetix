package owner

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	tonaddress "github.com/xssnick/tonutils-go/address"
)

// TONSourceMode is the startup topology of the stock single-client TON
// scanner, not a provider/credential health check or issuance decision.
type TONSourceMode string

const (
	TONSourceNotConfigured        TONSourceMode = "not_configured"
	TONSourceConfigurationRefused TONSourceMode = "configuration_refused"
	TONSourcePrimaryOnly          TONSourceMode = "primary_only"
)

type tonSourceModeContextKey struct{}

// TONSourceDiagnostics snapshots a finite startup result for the two
// existing owner reads. Their own authorization remains mandatory and only
// their successful project responses can serialize this diagnostic.
func TONSourceDiagnostics(mode TONSourceMode) gin.HandlerFunc {
	switch mode {
	case TONSourceConfigurationRefused, TONSourcePrimaryOnly:
	default:
		mode = TONSourceNotConfigured
	}
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet {
			switch c.FullPath() {
			case "/api/admin/projects/:project_id/ton-address", "/api/admin/projects/:project_id/ton-usdt":
				c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), tonSourceModeContextKey{}, mode))
			}
		}
		c.Next()
	}
}

func (s *Service) tonSource(c *gin.Context, enabled bool) (TONSourceMode, bool) {
	if live := s.config.Sources; live != nil {
		if !live.TONConfigured() {
			return TONSourceNotConfigured, false
		}
		return TONSourcePrimaryOnly, enabled
	}
	return tonSourceMode(c), enabled
}

func tonSourceMode(c *gin.Context) TONSourceMode {
	mode, _ := c.Request.Context().Value(tonSourceModeContextKey{}).(TONSourceMode)
	if mode == "" {
		return TONSourceNotConfigured
	}
	return mode
}

// No stock TON configuration currently admits a second scanner client.
const tonReserveStatus = "not_configured"

// TONAddressCloseBinding is a trusted, explicitly armed owner configuration;
// it is never derived from an HTTP request or discovered during a PUT.
type TONAddressCloseBinding interface {
	TONAddressCloseScope() (project, current string)
	StageTONAddressClose(context.Context, *sql.Tx, string) (int16, error)
}
type tonAddressClose struct {
	project, current string
	stage            func(context.Context, *sql.Tx, string) (int16, error)
}

var tonRawAddress = regexp.MustCompile(`^0:[0-9a-fA-F]{64}$`)
var tonFriendlyAddress = regexp.MustCompile(`^[A-Za-z0-9_-]{48}$`)
var tonFriendlyStandard = regexp.MustCompile(`^[A-Za-z0-9+/]{48}$`)

func normalizeTONAddress(input string) (raw, friendly string, ok bool) {
	var a *tonaddress.Address
	var err error
	switch {
	case tonRawAddress.MatchString(input):
		a, err = tonaddress.ParseRawAddr(input)
	case tonFriendlyAddress.MatchString(input), tonFriendlyStandard.MatchString(input):
		a, err = tonaddress.ParseAddr(strings.NewReplacer("+", "-", "/", "_").Replace(input))
	default:
		return "", "", false
	}
	if err != nil || a == nil || a.Workchain() != 0 || a.Anycast() != nil || len(a.Data()) != 32 || a.IsTestnetOnly() || bytes.Equal(a.Data(), make([]byte, 32)) {
		return "", "", false
	}
	return a.StringRaw(), a.Bounce(false).String(), true
}

func (s *Service) currentTONAddress(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	var a, f, state string
	var receiveReady, callbackReady bool
	err := s.db.QueryRowContext(c.Request.Context(), `SELECT coalesce(r.owner_raw,''),coalesce(r.friendly,''),
	   coalesce(w.source_state,'verifying'),coalesce(w.receive_ready AND w.source_state='ready' AND NOT w.incident
	     AND w.checked_at>=clock_timestamp()-interval '60 seconds'
	     AND NOT EXISTS(SELECT 1 FROM huetix_m0.ton_backfill b WHERE b.network=w.network AND b.account_raw=w.account_raw),false),
         coalesce(v.ton_profile='epusdt-ton-memo-v1',false)
	  FROM huetix_m0.projects p LEFT JOIN huetix_m0.ton_owners r ON (r.project_id,r.owner_raw)=(p.id,p.current_ton_owner_raw)
	  LEFT JOIN huetix_m0.ton_watch w ON w.network='ton-mainnet' AND w.account_raw=r.owner_raw
 LEFT JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
	  WHERE p.id=$1`, c.Param("project_id")).Scan(&a, &f, &state, &receiveReady, &callbackReady)
	if err != nil {
		unavailable(c)
		return
	}
	observed := s.config.TONObserved != nil && s.config.TONObserved(a)
	if state == "ready" && !observed {
		state = "verifying"
	}
	mode, enabled := s.tonSource(c, s.config.EnableTONIssuance)
	success(c, http.StatusOK, gin.H{"address": f, "address_raw": a, "network": "ton-mainnet", "receiving_ready": receiveReady && observed, "source_state": state, "issuance_enabled": enabled, "callback_ton_compatible": callbackReady,
		"ton_source_mode": mode, "reserve_status": tonReserveStatus})
}

func (s *Service) setTONAddress(c *gin.Context) {
	var req struct {
		Address string `json:"address"`
	}
	if !decode(c, &req) {
		invalid(c)
		return
	}
	raw, friendly, valid := normalizeTONAddress(req.Address)
	if !valid {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	ctx, id := c.Request.Context(), c.Param("project_id")
	_, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly)
	  VALUES($1,$2,$3) ON CONFLICT(owner_raw) DO NOTHING`, raw, id, friendly)
	if err != nil {
		unavailable(c)
		return
	}
	var owner, saved string
	err = tx.QueryRowContext(ctx, `SELECT project_id,friendly FROM huetix_m0.ton_owners WHERE owner_raw=$1`, raw).Scan(&owner, &saved)
	if err != nil {
		unavailable(c)
		return
	}
	if owner != id {
		failure(c, http.StatusConflict, "address_already_assigned")
		return
	}
	if saved != friendly {
		unavailable(c)
		return
	}
	changePointer := true
	if binding := s.tonAddressClose; binding != nil && binding.project == id {
		// Same transaction as normal ownership and FOR UPDATE. A refused or
		// unknown result never falls through or disarms this generation.
		status, e := binding.stage(ctx, tx, raw)
		changePointer = raw != binding.current
		if e != nil || (!changePointer && status != 1) || (changePointer && status != 2) {
			unavailable(c)
			return
		}
	}
	if changePointer {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET current_ton_owner_raw=$2 WHERE id=$1`, id, raw); err != nil {
			unavailable(c)
			return
		}
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusOK, gin.H{"address": friendly, "address_raw": raw, "network": "ton-mainnet"})
}
