package owner

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
)

// Only the single configured installation owner can change a shared RPC.
// No merchant credential or delegated project session grants that authority.
func (s *Service) bscOwner(c *gin.Context) bool {
	session, ok := s.session(c.Request, true)
	if !ok || s.generation != nil || session.Admin != s.config.Username {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return false
	}
	return s.ownsProject(c)
}
func (s *Service) bscSettings(c *gin.Context) {
	if !s.bscOwner(c) {
		return
	}
	ctx := c.Request.Context()
	v, err := s.config.WorkspaceBSC.Read(ctx, c.Param("project_id"), s.config.Username)
	if err != nil {
		unavailable(c)
		return
	}
	if v.BNB && v.Available && s.config.BNBReady != nil {
		v.Ready = s.config.BNBReady(ctx, v.Project)
	}
	if s.checkSetupSession(c) {
		success(c, 200, v)
	}
}
func (s *Service) saveBSCSettings(c *gin.Context) {
	if !s.bscOwner(c) {
		return
	}
	var req bscsettings.Change
	if !decode(c, &req) || !req.Valid() {
		invalid(c)
		return
	}
	ctx, id := c.Request.Context(), c.Param("project_id")
	if req.URL != nil {
		if s.config.PauseBSC == nil {
			unavailable(c)
			return
		}
		resume, err := s.config.PauseBSC(ctx)
		if err != nil {
			unavailable(c)
			return
		}
		defer resume()
		if s.config.WorkspaceBSC.VerifyReplacement(ctx, *req.URL) != nil {
			failure(c, 503, "payment_not_ready")
			return
		}
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	switch s.config.WorkspaceBSC.Save(ctx, tx, id, req) {
	case nil:
	case bscsettings.ErrConflict:
		failure(c, 409, "bsc_settings_conflict")
		return
	case bscsettings.ErrInvalid:
		invalid(c)
		return
	default:
		unavailable(c)
		return
	}
	if s.commitSetupWrite(c, tx) {
		s.config.WorkspaceBSC.Notify()
		success(c, 200, gin.H{"project_id": id, "saved": true})
	}
}
