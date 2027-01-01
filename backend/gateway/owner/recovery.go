package owner

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

const ownerRecoveryLifetime = 10 * time.Minute
const ownerRecoveryPrefix = "hxowner_"

type ownerRecoveryGrant struct {
	revision int64
	expires  time.Time
	nonce    []byte
}

func ownerRecoveryMAC(key []byte, origin, username string, payload []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("Huetix owner recovery v1\n" + origin + "\n" + username + "\n"))
	mac.Write(payload)
	return mac.Sum(nil)
}

// IssueOwnerRecoveryCode is for the local installation CLI. Mounting an
// HTTP route to this function would defeat the local custody requirement.
func IssueOwnerRecoveryCode(ctx context.Context, db *sql.DB, key []byte, origin, username string) (string, error) {
	if _, ok := originHost(origin); !ok || db == nil || len(key) != 32 || strings.TrimSpace(username) == "" || strings.ContainsAny(username, "\r\n") {
		return "", errors.New("invalid local owner installation")
	}
	service := Service{config: Config{Username: username}}
	revision, err := service.readFactorRevision(ctx, db)
	if err != nil {
		return "", errors.New("owner installation database unavailable")
	}
	var payload [32]byte
	binary.BigEndian.PutUint64(payload[:8], uint64(revision))
	binary.BigEndian.PutUint64(payload[8:16], uint64(time.Now().Add(ownerRecoveryLifetime).Unix()))
	if _, err := rand.Read(payload[16:]); err != nil {
		return "", errors.New("owner recovery randomness unavailable")
	}
	wire := append(payload[:], ownerRecoveryMAC(key, origin, username, payload[:])...)
	return ownerRecoveryPrefix + base64.RawURLEncoding.EncodeToString(wire), nil
}

func parseOwnerRecoveryCode(key []byte, origin, username, code string) (ownerRecoveryGrant, bool) {
	if len(key) != 32 || len(code) != len(ownerRecoveryPrefix)+base64.RawURLEncoding.EncodedLen(64) || !strings.HasPrefix(code, ownerRecoveryPrefix) {
		return ownerRecoveryGrant{}, false
	}
	wire, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(code, ownerRecoveryPrefix))
	if err != nil || len(wire) != 64 ||
		!hmac.Equal(wire[32:], ownerRecoveryMAC(key, origin, username, wire[:32])) {
		return ownerRecoveryGrant{}, false
	}
	return ownerRecoveryGrant{
		revision: int64(binary.BigEndian.Uint64(wire[:8])),
		expires:  time.Unix(int64(binary.BigEndian.Uint64(wire[8:16])), 0),
		nonce:    wire[16:32],
	}, true
}

func (s *Service) ownerRecover(c *gin.Context) {
	if s.factor == nil || s.generation != nil || s.config.Sources == nil || !s.admitted(c.Request) {
		c.Status(http.StatusNotFound)
		return
	}
	var req struct {
		Action   string `json:"action"`
		Token    string `json:"token"`
		Username string `json:"username"`
		Password string `json:"new_password"`
		Setup    bool   `json:"setup"`
	}
	if !decode(c, &req) {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	if req.Action == "setup_status" && req.Token == "" && req.Username == "" && req.Password == "" {
		row, err := s.readFactor(ctx, s.db, false)
		if err != nil {
			unavailable(c)
			return
		}
		success(c, http.StatusOK, gin.H{"state": "setup_status", "configured": row.passwordHash != "" || len(row.secret) != 0})
		return
	}
	grant, ok := parseOwnerRecoveryCode(s.config.Sources.Key, s.config.Origin, s.config.Username, req.Token)
	if !ok {
		failure(c, http.StatusForbidden, "auth.recovery_invalid")
		return
	}
	switch req.Action {
	case "verify":
		if req.Password != "" || req.Username != "" {
			invalid(c)
			return
		}
		row, err := s.readFactor(ctx, s.db, false)
		if err != nil {
			unavailable(c)
			return
		}
		if state := s.recoveryState(row, grant, req.Setup); state != "" {
			success(c, http.StatusOK, gin.H{"state": state})
			return
		}
		success(c, http.StatusOK, gin.H{"state": "ready", "username": s.config.Username, "factor_enabled": len(row.secret) != 0})
	case "apply":
		if utf8.RuneCountInString(req.Password) < 15 || len(req.Password) > 72 ||
			strings.ContainsRune(req.Password, 0) || req.Setup && subtle.ConstantTimeCompare([]byte(req.Username), []byte(s.config.Username)) != 1 ||
			!req.Setup && req.Username != "" {
			invalid(c)
			return
		}
		s.applyOwnerRecovery(c, grant, req.Password, req.Setup)
	default:
		invalid(c)
	}
}

func (s *Service) recoveryState(row ownerFactor, grant ownerRecoveryGrant, setup bool) string {
	// Readback is bounded by the code lifetime. The receipt represents only
	// this exact code and generation, including after an ambiguous commit.
	if !time.Now().Before(grant.expires) {
		return "expired"
	}
	if row.revision == grant.revision+1 && subtle.ConstantTimeCompare(row.recoveryReceipt, grant.nonce) == 1 {
		return "used"
	}
	if setup && (row.passwordHash != "" || len(row.secret) != 0) {
		return "configured"
	}
	if row.revision != grant.revision {
		return "stale"
	}
	return ""
}

func (s *Service) applyOwnerRecovery(c *gin.Context, grant ownerRecoveryGrant, password string, setup bool) {
	ctx := c.Request.Context()
	row, err := s.readFactor(ctx, s.db, false)
	if err != nil {
		unavailable(c)
		return
	}
	if state := s.recoveryState(row, grant, setup); state != "" {
		success(c, http.StatusOK, gin.H{"state": state})
		return
	}
	if !s.allowFactorAttempt(c) {
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(s.config.PasswordHash), []byte(password)) == nil ||
		row.passwordHash != "" && bcrypt.CompareHashAndPassword([]byte(row.passwordHash), []byte(password)) == nil {
		failure(c, http.StatusBadRequest, "auth.password_reused")
		return
	}
	replacement, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		unavailable(c)
		return
	}
	// Password replacement shares the generation CAS used by login and factor
	// mutations. The change and receipt are one SQL statement. Readback with
	// the same code safely resolves a lost response.
	var next int64
	if row.revision == 0 {
		err = s.db.QueryRowContext(ctx, `
			INSERT INTO huetix_coss.owner_factor(username,revision,password_hash,last_step,recovery_hashes,recovery_receipt)
			SELECT $1,1,$2,-1,'[]'::jsonb,$3 WHERE clock_timestamp() < $4
			ON CONFLICT(username) DO NOTHING RETURNING revision
		`, s.config.Username, string(replacement), grant.nonce, grant.expires).Scan(&next)
	} else {
		err = s.db.QueryRowContext(ctx, `
			UPDATE huetix_coss.owner_factor SET revision=revision+1,password_hash=$2,recovery_receipt=$3
			WHERE username=$1 AND revision=$5 AND clock_timestamp() < $4 RETURNING revision
		`, s.config.Username, string(replacement), grant.nonce, grant.expires, grant.revision).Scan(&next)
	}
	if errors.Is(err, sql.ErrNoRows) {
		row, err = s.readFactor(ctx, s.db, false)
		if err != nil {
			unavailable(c)
			return
		}
		if state := s.recoveryState(row, grant, setup); state != "" {
			success(c, http.StatusOK, gin.H{"state": state})
			return
		}
	}
	if err != nil || next != grant.revision+1 {
		unavailable(c)
		return
	}
	s.successFactorChange(c, gin.H{"state": "done", "factor_enabled": len(row.secret) != 0})
}
