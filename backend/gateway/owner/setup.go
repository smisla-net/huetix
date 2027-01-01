package owner

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func (s *Service) ownerSetupStatus(c *gin.Context) {
	if s.factor == nil || s.generation != nil {
		failure(c, http.StatusNotFound, "auth.setup_unavailable")
		return
	}
	row, err := s.readFactor(c.Request.Context(), s.db, false)
	if err != nil {
		unavailable(c)
		return
	}
	if !s.factorSessionMatches(c.Request, row.revision) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	success(c, http.StatusOK, gin.H{"configured": row.passwordHash != "", "factor_enabled": len(row.secret) != 0})
}

func (s *Service) ownerSetupPassword(c *gin.Context) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
		Code            string `json:"code"`
	}
	if s.factor == nil || s.generation != nil {
		failure(c, http.StatusNotFound, "auth.setup_unavailable")
		return
	}
	if !decode(c, &req) || utf8.RuneCountInString(req.NewPassword) < 12 || len(req.NewPassword) > 72 ||
		strings.ContainsRune(req.NewPassword, 0) || len(req.Code) > 64 {
		invalid(c)
		return
	}
	confirmed, ok := s.confirmFactorPassword(c, req.CurrentPassword)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.NewPassword), []byte(req.CurrentPassword)) == 1 ||
		(confirmed.passwordHash != "" && bcrypt.CompareHashAndPassword([]byte(s.config.PasswordHash), []byte(req.NewPassword)) == nil) {
		failure(c, http.StatusBadRequest, "auth.password_reused")
		return
	}
	replacement, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		unavailable(c)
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
	if row.revision != confirmed.revision || !s.factorSessionMatches(c.Request, row.revision) {
		failure(c, http.StatusConflict, "auth.credentials_changed")
		return
	}
	if len(row.secret) != 0 {
		if err := s.verifyFactor(ctx, tx, row, req.Code); err != nil {
			if errors.Is(err, errFactorDenied) {
				failure(c, http.StatusForbidden, "auth.factor_invalid")
			} else {
				unavailable(c)
			}
			return
		}
	}
	var next int64
	if row.revision == 0 {
		err = tx.QueryRowContext(ctx, `
			INSERT INTO huetix_coss.owner_factor (username,revision,password_hash,last_step,recovery_hashes)
			VALUES ($1,1,$2,-1,'[]'::jsonb) ON CONFLICT (username) DO NOTHING RETURNING revision
		`, s.config.Username, string(replacement)).Scan(&next)
	} else {
		err = tx.QueryRowContext(ctx, `
			UPDATE huetix_coss.owner_factor SET revision=revision+1,password_hash=$2
			WHERE username=$1 AND revision=$3 RETURNING revision
		`, s.config.Username, string(replacement), row.revision).Scan(&next)
	}
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, http.StatusConflict, "auth.credentials_changed")
		return
	}
	if err != nil || tx.Commit() != nil {
		// An unknown commit never mints a session or falls back to the
		// installation password. Subsequent admission reads PostgreSQL.
		unavailable(c)
		return
	}
	s.successFactorChange(c, gin.H{"configured": true})
}
