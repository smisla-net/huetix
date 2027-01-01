package owner

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

func (s *Service) mountFactors(group *gin.RouterGroup) {
	group.POST("/diagnostics", s.lookupFailure)
	group.GET("/sessions", s.ownerSessions)
	group.POST("/sessions", s.ownerSessions)
	group.GET("/factor", s.factorStatus)
	group.POST("/factor/setup", s.factorSetup)
	group.POST("/factor/enable", s.factorEnable)
	group.POST("/factor/disable", s.factorDisable)
	group.POST("/factor/reissue", s.factorReissue)
	group.GET("/setup-owner", s.ownerSetupStatus)
	group.POST("/setup-owner", s.ownerSetupPassword)
}

func (s *Service) factorStatus(c *gin.Context) {
	if s.factor == nil {
		success(c, http.StatusOK, gin.H{"available": false})
		return
	}
	row, err := s.readFactor(c.Request.Context(), s.db, false)
	if err != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, gin.H{"available": true, "enabled": len(row.secret) != 0, "recovery_remaining": len(row.recovery)})
}

func (s *Service) factorSetupPurpose(r *http.Request) string {
	return "owner-factor-setup-v1\n" + s.config.Origin + "\n" + s.config.Username + "\n" + sessionToken(r)
}

func (s *Service) factorSetup(c *gin.Context) {
	var req struct {
		Password string `json:"password"`
	}
	if s.factor == nil || !decode(c, &req) {
		invalid(c)
		return
	}
	row, ok := s.confirmFactorPassword(c, req.Password)
	if !ok {
		return
	}
	if len(row.secret) != 0 {
		failure(c, http.StatusConflict, "auth.factor_changed")
		return
	}
	var payload [16 + factorSeedSize]byte
	binary.BigEndian.PutUint64(payload[:8], uint64(time.Now().Add(factorValidity).Unix()))
	binary.BigEndian.PutUint64(payload[8:16], uint64(row.revision))
	if _, err := rand.Read(payload[16:]); err != nil {
		unavailable(c)
		return
	}
	sealed, err := sealFactor(s.factor, payload[:], s.factorSetupPurpose(c.Request))
	if err != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, gin.H{"secret": factorBase32.EncodeToString(payload[16:]),
		"ticket": base64.RawURLEncoding.EncodeToString(sealed)})
}

func (s *Service) factorEnable(c *gin.Context) {
	var req struct {
		Ticket string `json:"ticket"`
		Code   string `json:"code"`
	}
	if s.factor == nil || !decode(c, &req) || len(req.Ticket) > 128 || len(req.Code) != 6 {
		invalid(c)
		return
	}
	if !s.allowFactorAttempt(c) {
		return
	}
	sealed, err := base64.RawURLEncoding.DecodeString(req.Ticket)
	if err != nil {
		invalid(c)
		return
	}
	payload, err := openFactor(s.factor, sealed, s.factorSetupPurpose(c.Request))
	if err != nil || len(payload) != 16+factorSeedSize || time.Now().Unix() >= int64(binary.BigEndian.Uint64(payload[:8])) {
		failure(c, http.StatusConflict, "auth.factor_changed")
		return
	}
	revision := int64(binary.BigEndian.Uint64(payload[8:16]))
	if !s.factorSessionMatches(c.Request, revision) {
		failure(c, http.StatusConflict, "auth.factor_changed")
		return
	}
	seed := payload[16:]
	step, ok := factorStep(seed, req.Code, time.Now(), -1)
	if !ok {
		failure(c, http.StatusForbidden, "auth.factor_invalid")
		return
	}
	secret, err := sealFactor(s.factor, seed, s.factorPurpose())
	if err != nil {
		unavailable(c)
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
	var next int64
	err = s.db.QueryRowContext(c.Request.Context(), `
		INSERT INTO huetix_coss.owner_factor AS f (username,revision,secret,last_step,recovery_hashes)
		SELECT $1,1,$2,$3,$4::jsonb WHERE $5::bigint=0
		ON CONFLICT (username) DO NOTHING RETURNING revision
	`, s.config.Username, secret, step, string(encoded), revision).Scan(&next)
	if revision > 0 && errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRowContext(c.Request.Context(), `
			UPDATE huetix_coss.owner_factor SET revision=revision+1, secret=$2, last_step=$3, recovery_hashes=$4::jsonb
			WHERE username=$1 AND revision=$5 AND secret IS NULL RETURNING revision
		`, s.config.Username, secret, step, string(encoded), revision).Scan(&next)
	}
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, http.StatusConflict, "auth.factor_changed")
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	s.successFactorChange(c, gin.H{"enabled": true, "recovery_codes": codes})
}

func (s *Service) factorDisable(c *gin.Context) {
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
	if _, err := tx.ExecContext(ctx, `
		UPDATE huetix_coss.owner_factor SET revision=revision+1, secret=NULL, last_step=-1, recovery_hashes='[]'::jsonb
		WHERE username=$1
	`, s.config.Username); err != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	s.successFactorChange(c, gin.H{"enabled": false})
}

func (s *Service) successFactorChange(c *gin.Context, data gin.H) {
	s.sessions.Revoke(sessionToken(c.Request))
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
	success(c, http.StatusOK, data)
}
