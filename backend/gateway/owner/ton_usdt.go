package owner

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// Separate from the existing native readiness payload; it never sends the
// provider account, derived wallet, credential, or an unverifiable quote.
func (s *Service) currentTONUSDT(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	var account, readyState string
	var receiving, callback bool
	err := s.db.QueryRowContext(c.Request.Context(), `SELECT coalesce(w.account_raw,''),coalesce(w.source_state,'verifying'),
 coalesce(w.receive_ready AND w.source_state='ready' AND NOT w.incident
   AND w.checked_at>=clock_timestamp()-interval '60 seconds'
   AND NOT EXISTS(SELECT FROM huetix_m0.ton_backfill b WHERE (b.network,b.account_raw)=(w.network,w.account_raw)),false),
 coalesce(v.ton_profile='epusdt-ton-memo-v1',false)
 FROM huetix_m0.projects p
 LEFT JOIN huetix_m0.ton_usdt_bindings j ON j.network='ton-mainnet' AND j.owner_raw=p.current_ton_owner_raw
 LEFT JOIN huetix_m0.ton_watch w ON (w.network,w.account_raw,w.jetton_owner_raw)=(j.network,j.wallet_raw,j.owner_raw) AND w.method='usdt.ton'
 LEFT JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
 WHERE p.id=$1`, c.Param("project_id")).Scan(&account, &readyState, &receiving, &callback)
	if err != nil {
		unavailable(c)
		return
	}
	known := s.config.TONObserved != nil && s.config.TONObserved(account)
	if readyState == "ready" && !known {
		readyState = "verifying"
	}
	mode, enabled := s.tonSource(c, s.config.EnableTONUSDTIssuance)
	success(c, http.StatusOK, gin.H{"trade_type": "usdt.ton", "network": "ton-mainnet", "receiving_ready": receiving && known,
		"source_state": readyState, "issuance_enabled": enabled, "callback_ton_compatible": callback,
		"ton_source_mode": mode, "reserve_status": tonReserveStatus})
}
