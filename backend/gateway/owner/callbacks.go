package owner

import (
	"github.com/smisla-net/huetix/backend/paymentcontract"

	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validDestination(destination string) bool {
	if len(destination) > 2048 || strings.TrimSpace(destination) != destination || strings.ContainsAny(destination, "#?\\") {
		return false
	}
	u, err := url.Parse(destination)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host != u.Hostname() {
		return false
	}
	// Public DNS names only. Delivery also resolves and checks addresses on
	// every attempt, binds the selected address to the TLS hostname and
	// refuses redirects. This field validation is not an egress decision.
	host := u.Hostname()
	if len(host) > 253 || host != strings.ToLower(host) || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	switch labels[len(labels)-1] {
	case "localhost", "local", "internal", "invalid", "test":
		return false
	}
	return true
}

func validSigningKey(key string) bool {
	if len(key) < 16 || len(key) > 256 {
		return false
	}
	for i := range len(key) {
		if key[i] < '!' || key[i] > '~' {
			return false
		}
	}
	return true
}

func (s *Service) currentCallback(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	var destination, tonProfile string
	var version int64
	extra := ""
	cols := []any{&destination, &version}
	if s.config.TONCatalog {
		extra = ",COALESCE(v.ton_profile,'')"
		cols = append(cols, &tonProfile)
	}
	err := s.db.QueryRowContext(c.Request.Context(), `
        SELECT COALESCE(v.destination,''), COALESCE(v.version,0)`+extra+`
        FROM huetix_m0.projects p LEFT JOIN huetix_m0.callback_versions v
            ON (v.project_id,v.version)=(p.id,p.callback_version)
        WHERE p.id=$1
    `, c.Param("project_id")).Scan(cols...)
	if err != nil {
		unavailable(c)
		return
	}
	out := gin.H{"destination": destination, "version": version}
	if tonProfile == "epusdt-ton-memo-v1" {
		out["ton_contract"] = tonProfile
	}
	success(c, http.StatusOK, out)
}

func (s *Service) setCallback(c *gin.Context) {
	var req struct {
		Destination       string `json:"destination"`
		Key               string `json:"signing_key"`
		TONContract       string `json:"ton_contract"`
		LocalConfirmation bool   `json:"local_confirmation"`
	}
	if !decode(c, &req) {
		invalid(c)
		return
	}
	if req.LocalConfirmation {
		if req.Destination != "" || req.Key != "" || req.TONContract != "" || s.config.Sources == nil || s.config.CheckoutOrigin == "" {
			invalid(c)
			return
		}
		s.enableLocalCallback(c)
		return
	}
	if !validDestination(req.Destination) || paymentcontract.ReservedLocalCallback(req.Destination, c.Param("project_id")) || !validSigningKey(req.Key) || (req.TONContract != "" && (!s.config.TONCatalog || req.TONContract != "epusdt-ton-memo-v1")) {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	ctx := c.Request.Context()
	id := c.Param("project_id")
	var version int64
	var same bool
	err := tx.QueryRowContext(ctx, `
        SELECT COALESCE(p.callback_version,0), COALESCE(v.destination=$2 AND v.signing_key=$3,false)
        FROM huetix_m0.projects p LEFT JOIN huetix_m0.callback_versions v
            ON (v.project_id,v.version)=(p.id,p.callback_version)
        WHERE p.id=$1
    `, id, req.Destination, req.Key).Scan(&version, &same)
	if err != nil {
		unavailable(c)
		return
	}
	if same && req.TONContract != "" {
		err = tx.QueryRowContext(ctx, `SELECT coalesce(ton_profile=$3,false) FROM huetix_m0.callback_versions WHERE project_id=$1 AND version=$2`, id, version, req.TONContract).Scan(&same)
		if err != nil {
			unavailable(c)
			return
		}
	}
	if !same {
		// A separately enrolled payment rail may already own one or more
		// version numbers beyond the shared callback pointer. The project
		// row is already locked; allocate from the shared immutable history.
		if err = tx.QueryRowContext(c.Request.Context(), `SELECT coalesce(max(version),0)+1 FROM huetix_m0.callback_versions WHERE project_id=$1`, id).Scan(&version); err != nil {
			unavailable(c)
			return
		}
		if s.config.WorkspaceBSC != nil {
			// This marks the supported wire format only. A separate, address-
			// and version-bound owner switch controls actual USDC issuance.
			_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_versions
    (project_id,version,destination,signing_key,ton_profile,bsc_usdc_profile)
    VALUES($1,$2,$3,$4,nullif($5,''),$6)`, id, version, req.Destination, req.Key, req.TONContract, usdcstore.CallbackProfile)
		} else if req.TONContract != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile) VALUES($1,$2,$3,$4,$5)`, id, version, req.Destination, req.Key, req.TONContract)
		} else {
			_, err = tx.ExecContext(ctx, `
            INSERT INTO huetix_m0.callback_versions (project_id,version,destination,signing_key) VALUES ($1,$2,$3,$4)
        `, id, version, req.Destination, req.Key)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET callback_version=$2 WHERE id=$1`, id, version)
		}
		if err == nil && s.config.WorkspaceBSC != nil {
			err = bscsettings.ChangedTarget(ctx, tx, id)
		}
	}
	if err != nil {
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusOK, gin.H{"destination": req.Destination, "version": version})
}

// Allow a previously unconfigured Workspace project to opt into local receipts.
// The row is locked, and existing callback history must never be replaced.
func (s *Service) enableLocalCallback(c *gin.Context) {
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	id := c.Param("project_id")
	ctx := c.Request.Context()
	var version int64
	var history bool
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(callback_version,0), EXISTS(SELECT FROM huetix_m0.callback_versions WHERE project_id=$1) FROM huetix_m0.projects WHERE id=$1`, id).Scan(&version, &history); err != nil {
		unavailable(c)
		return
	}
	if version != 0 || history {
		failure(c, 409, "callback_already_configured")
		return
	}
	if s.initLocalProject(ctx, tx, id) != nil {
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusOK, gin.H{"destination": s.config.CheckoutOrigin + paymentcontract.LocalCallbackPath(id), "version": 1, "ton_contract": "epusdt-ton-memo-v1"})
}
