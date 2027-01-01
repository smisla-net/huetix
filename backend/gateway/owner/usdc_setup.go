package owner

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// The existing project settings and secrets are never exposed by this endpoint.
// Only an explicit, session-bound project write can create a USDC watch.
func (s *Service) currentUSDC(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	project := c.Param("project_id")
	var address string
	var active, enrolled, held, checked bool
	var height, stamp uint64
	var hash string
	err := s.db.QueryRowContext(c.Request.Context(), `SELECT coalesce(p.current_address,''),coalesce(v.bsc_usdc_profile=$2,false),
	  coalesce(w.recipient IS NOT NULL,false),coalesce(w.incident,false),
	  coalesce(w.height,0),coalesce(w.block_hash,''),coalesce(w.block_time,0),coalesce(w.checked,false)
	  FROM huetix_m0.projects p LEFT JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
	  LEFT JOIN huetix_m0.usdc_scan_cursors w ON (w.project_id,w.recipient)=(p.id,p.current_address)
	  WHERE p.id=$1`, project, usdcstore.CallbackProfile).Scan(&address, &active, &enrolled, &held, &height, &hash, &stamp, &checked)
	if err != nil {
		unavailable(c)
		return
	}
	if b := s.config.WorkspaceBSC; b != nil {
		enabled, e := b.USDCEnabled(c.Request.Context(), project)
		if e != nil {
			unavailable(c)
			return
		}
		active = active && enabled
	}
	ready := false
	if active && enrolled && !held && s.config.USDCReady != nil {
		ready, _ = s.config.USDCReady(c.Request.Context(), address)
	}
	out := gin.H{"enabled": active, "address": address, "enrolled": enrolled, "held": held, "receiving_ready": ready, "issuance_enabled": s.config.USDCIssuance}
	if recovery := s.config.USDCRecovery; recovery != nil && !s.config.USDCIssuance && !ready {
		out["recovery"] = "verifying"
		if enrolled && !held {
			out["recovery"] = recovery(address, height, hash, stamp, checked)
		}
	}
	success(c, 200, out)
}

func (s *Service) setUSDC(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	var req struct {
		Revision         *int64 `json:"revision"`
		Enabled          *bool  `json:"enabled"`
		CallbackContract string `json:"callback_contract"`
	}
	if !decode(c, &req) || req.Enabled == nil || (req.Revision != nil) != (s.config.WorkspaceBSC != nil) || (*req.Enabled && req.CallbackContract != usdcstore.CallbackProfile) || (!*req.Enabled && req.CallbackContract != "") {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	project := c.Param("project_id")
	var number uint64
	var hash string
	var stamp uint64
	var wanted string
	if *req.Enabled && s.config.WorkspaceBSC == nil {
		if s.config.USDCAnchor == nil {
			failure(c, 503, "payment_not_ready")
			return
		}
		if err := s.db.QueryRowContext(ctx, `SELECT coalesce(current_address,'') FROM huetix_m0.projects WHERE id=$1`, project).Scan(&wanted); err != nil {
			unavailable(c)
			return
		}
		if !usdcRecipient(wanted) {
			invalid(c)
			return
		}
		var err error
		number, hash, stamp, err = s.config.USDCAnchor(ctx)
		if err != nil {
			failure(c, 503, "payment_not_ready")
			return
		}
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	var version int64
	var addr, dest, key, tonProfile, profile string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(p.current_address,''),coalesce(v.version,0),
	  coalesce(v.destination,''),coalesce(v.signing_key,''),coalesce(v.ton_profile,''),coalesce(v.bsc_usdc_profile,'')
	  FROM huetix_m0.projects p LEFT JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
	  WHERE p.id=$1`, project).Scan(&addr, &version, &dest, &key, &tonProfile, &profile)
	if err != nil {
		unavailable(c)
		return
	}
	if b := s.config.WorkspaceBSC; b != nil {
		if *req.Enabled && (!usdcRecipient(addr) || version <= 0 || profile != usdcstore.CallbackProfile || !validDestination(dest) || !validSigningKey(key)) {
			failure(c, 409, "usdc_project_not_configured")
			return
		}
		if err := b.SetUSDC(ctx, tx, project, *req.Enabled, *req.Revision); err == bscsettings.ErrConflict {
			failure(c, 409, "bsc_settings_conflict")
			return
		} else if err != nil {
			unavailable(c)
			return
		}
		if s.commitSetupWrite(c, tx) {
			b.Notify()
			success(c, http.StatusOK, gin.H{"enabled": *req.Enabled, "version": version})
		}
		return
	}
	if *req.Enabled && (addr != wanted || !usdcRecipient(addr) || version <= 0 || !validDestination(dest) || !validSigningKey(key)) {
		failure(c, 409, "usdc_project_not_configured")
		return
	}
	if *req.Enabled && (s.config.USDCReceiverQualified == nil || !s.config.USDCReceiverQualified(project, dest, key)) {
		failure(c, 409, "usdc_receiver_not_qualified")
		return
	}
	selected := ""
	if *req.Enabled {
		selected = usdcstore.CallbackProfile
	}
	if selected != profile {
		// A separately enrolled payment rail may already own one or more
		// version numbers beyond the shared callback pointer. The project
		// row is already locked; allocate from the shared immutable history.
		if err = tx.QueryRowContext(c.Request.Context(), `SELECT coalesce(max(version),0)+1 FROM huetix_m0.callback_versions WHERE project_id=$1`, project).Scan(&version); err != nil {
			unavailable(c)
			return
		}
		// Explicit USDC opt-in/out clones only the current callback, preserving
		// both the exact destination/key and existing independent TON contract.
		_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_versions
		  (project_id,version,destination,signing_key,ton_profile,bsc_usdc_profile)
		  VALUES($1,$2,$3,$4,nullif($5,''),nullif($6,''))`, project, version, dest, key, tonProfile, selected)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE huetix_m0.projects SET callback_version=$2 WHERE id=$1", project, version)
		}
		if err != nil {
			unavailable(c)
			return
		}
	}
	if *req.Enabled {
		_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.usdc_scan_cursors(recipient,project_id,start_height,height,block_hash,block_time)
		  VALUES($1,$2,$3::bigint+1,$3,$4,$5) ON CONFLICT(recipient) DO NOTHING`, addr, project, number, hash, stamp)
		if err != nil {
			unavailable(c)
			return
		}
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusOK, gin.H{"enabled": *req.Enabled, "version": version})
}

func usdcRecipient(s string) bool {
	return addressPattern.MatchString(s) && s == strings.ToLower(s) && s != scanner.USDT && s != scanner.USDC &&
		s != "0x0000000000000000000000000000000000000000"
}
