package owner

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
)

// Replace backup codes after a fresh password and second-factor check. The
// generation advance revokes prior sessions just like enable and disable.
func (s *Service) factorReissue(c *gin.Context) {
	var req struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if s.factor == nil || !decode(c, &req) || len(req.Code) == 0 || len(req.Code) > 64 {
		invalid(c)
		return
	}
	confirmed, ok := s.confirmFactorPassword(c, req.Password)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	row, err := s.readFactor(ctx, tx, true)
	if err != nil {
		unavailable(c)
		return
	}
	if row.revision != confirmed.revision || !s.factorSessionMatches(c.Request, row.revision) || len(row.secret) == 0 {
		failure(c, http.StatusConflict, "auth.factor_changed")
		return
	}
	if err := s.verifyFactor(ctx, tx, row, req.Code); err != nil {
		if errors.Is(err, errFactorDenied) {
			failure(c, http.StatusForbidden, "auth.factor_invalid")
		} else {
			unavailable(c)
		}
		return
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		unavailable(c)
		return
	}
	encoded, err := json.Marshal(hashes)
	if err != nil {
		unavailable(c)
		return
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE huetix_coss.owner_factor SET revision=revision+1,recovery_hashes=$2::jsonb WHERE username=$1
	`, s.config.Username, string(encoded)); err != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	s.successFactorChange(c, gin.H{"enabled": true, "recovery_codes": codes})
}
