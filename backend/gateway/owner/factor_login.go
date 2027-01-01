package owner

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
	"golang.org/x/crypto/bcrypt"
)

const factorCookie = "__Host-huetix-owner-factor"

type factorChallenge struct {
	epoch   int64
	expires time.Time
	claimed bool
}

type factorChallenges struct {
	mu      sync.Mutex
	pending map[[32]byte]factorChallenge
}

func (f *factorChallenges) create(epoch int64, now time.Time) (string, time.Time, error) {
	token, err := randomID("", 32)
	if err != nil {
		return "", time.Time{}, err
	}
	id := sha256.Sum256([]byte(token))
	expires := now.Add(factorValidity)
	f.mu.Lock()
	defer f.mu.Unlock()
	for old, state := range f.pending {
		if !now.Before(state.expires) {
			delete(f.pending, old)
		}
	}
	if len(f.pending) >= 160 {
		return "", time.Time{}, errors.New("owner factor challenge capacity")
	}
	if f.pending == nil {
		f.pending = make(map[[32]byte]factorChallenge)
	}
	f.pending[id] = factorChallenge{epoch: epoch, expires: expires}
	return token, expires, nil
}

func (f *factorChallenges) claim(token string, now time.Time) (int64, func(bool), bool) {
	id := sha256.Sum256([]byte(token))
	f.mu.Lock()
	defer f.mu.Unlock()
	state, ok := f.pending[id]
	if !ok || state.claimed || !now.Before(state.expires) {
		return 0, nil, false
	}
	state.claimed = true
	f.pending[id] = state
	return state.epoch, func(keep bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if keep {
			if previous, ok := f.pending[id]; ok {
				previous.claimed = false
				f.pending[id] = previous
			}
			return
		}
		delete(f.pending, id)
	}, true
}

func (s *Service) allowFactorAttempt(c *gin.Context) bool {
	if !s.allowLogin(time.Now()) {
		failure(c, http.StatusTooManyRequests, "auth.rate_limited")
		return false
	}
	return true
}

func (s *Service) factorPasswordHash(row ownerFactor) string {
	if row.passwordHash != "" {
		return row.passwordHash
	}
	return s.config.PasswordHash
}

// A successful password check is bound to the revision of the row read
// before bcrypt. Mutations must compare that revision again under SQL.
func (s *Service) confirmFactorPassword(c *gin.Context, password string) (ownerFactor, bool) {
	if len(password) == 0 || len(password) > 72 {
		invalid(c)
		return ownerFactor{}, false
	}
	if !s.allowFactorAttempt(c) {
		return ownerFactor{}, false
	}
	row, err := s.readFactor(c.Request.Context(), s.db, false)
	if err != nil {
		unavailable(c)
		return ownerFactor{}, false
	}
	if bcrypt.CompareHashAndPassword([]byte(s.factorPasswordHash(row)), []byte(password)) != nil {
		failure(c, http.StatusForbidden, "auth.invalid_credentials")
		return ownerFactor{}, false
	}
	if !s.factorSessionMatches(c.Request, row.revision) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return ownerFactor{}, false
	}
	return row, true
}

func (s *Service) factorSessionMatches(r *http.Request, revision int64) bool {
	session, epoch, reason := s.lookupFactorSession(sessionToken(r))
	return reason == "valid_token" && session.Admin == s.config.Username && epoch == revision
}

func (s *Service) startFactorLogin(c *gin.Context, epoch int64) {
	token, expires, err := s.factorChallenges.create(epoch, time.Now())
	if err != nil {
		unavailable(c)
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: factorCookie, Value: token, Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expires})
	c.Header("X-Huetix-Auth", "factor-required")
	failure(c, http.StatusForbidden, "auth.factor_required")
}

func (s *Service) finishFactorLogin(c *gin.Context, code string) {
	cookies := c.Request.CookiesNamed(factorCookie)
	expired := func() {
		http.SetCookie(c.Writer, &http.Cookie{Name: factorCookie, Path: "/", Secure: true, HttpOnly: true,
			SameSite: http.SameSiteStrictMode, MaxAge: -1})
		c.Header("X-Huetix-Auth", "factor-expired")
		failure(c, http.StatusForbidden, "auth.factor_expired")
	}
	if s.factor == nil || len(cookies) != 1 || len(cookies[0].Value) != 64 {
		expired()
		return
	}
	epoch, release, ok := s.factorChallenges.claim(cookies[0].Value, time.Now())
	if !ok {
		expired()
		return
	}
	retry := true
	defer func() { release(retry) }()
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
	if epoch != row.revision || len(row.secret) == 0 {
		retry = false
		expired()
		return
	}
	if err = s.verifyFactor(ctx, tx, row, code); err != nil {
		if errors.Is(err, errFactorDenied) {
			failure(c, http.StatusForbidden, "auth.factor_invalid")
		} else {
			unavailable(c)
		}
		return
	}
	token, err := s.sessions.MintAtOwnerGeneration(s.config.Username, epoch)
	if err != nil {
		unavailable(c)
		return
	}
	session, _, reason := s.sessions.LookupOwnerGeneration(token)
	if reason != "valid_token" {
		s.sessions.Revoke(token)
		unavailable(c)
		return
	}
	if err = tx.Commit(); err != nil {
		// A lost commit can have consumed the submitted code.
		s.sessions.Revoke(token)
		unavailable(c)
		return
	}
	retry = false
	s.sessions.Revoke(sessionToken(c.Request))
	http.SetCookie(c.Writer, &http.Cookie{Name: factorCookie, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
	s.writeLogin(c, token, session)
}

func (s *Service) lookupFactorSession(token string) (authsession.Session, int64, string) {
	if session, epoch, reason := s.sessions.LookupOwnerGeneration(token); reason == "valid_token" {
		return session, epoch, reason
	}
	session, reason := s.sessions.Lookup(token)
	return session, 0, reason
}

func (s *Service) loginStock(c *gin.Context, username, password string) {
	var row ownerFactor
	var err error
	if s.factor != nil {
		row, err = s.readFactor(c.Request.Context(), s.db, false)
		if err != nil {
			unavailable(c)
			return
		}
	}
	err = bcrypt.CompareHashAndPassword([]byte(s.factorPasswordHash(row)), []byte(password))
	if subtle.ConstantTimeCompare([]byte(username), []byte(s.config.Username)) != 1 || err != nil {
		failure(c, http.StatusForbidden, "auth.invalid_credentials")
		return
	}
	epoch := row.revision
	if len(row.secret) != 0 {
		s.startFactorLogin(c, epoch)
		return
	}
	s.sessions.Revoke(sessionToken(c.Request))
	var token string
	if epoch > 0 {
		token, err = s.sessions.MintAtOwnerGeneration(s.config.Username, epoch)
	} else {
		token, err = s.sessions.Mint(s.config.Username)
	}
	if err != nil {
		unavailable(c)
		return
	}
	if s.factor != nil {
		current, err := s.readFactorRevision(c.Request.Context(), s.db)
		if err != nil || current != epoch {
			s.sessions.Revoke(token)
			unavailable(c)
			return
		}
	}
	session, _, _ := s.lookupFactorSession(token)
	s.writeLogin(c, token, session)
}
