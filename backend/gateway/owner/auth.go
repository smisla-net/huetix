package owner

import (
	"context"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrUnauthorized   = errors.New("simple m0: authentication failed")
	ErrNotFound       = errors.New("simple m0: project not found")
	projectPattern    = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)
	credentialPattern = regexp.MustCompile(`^key_[0-9a-f]{32}$`)
)

const sessionCookie = "__Host-huetix-owner-v1"
const merchantPrefix = "hxp1_"

func validMerchantToken(token string) bool {
	raw, ok := strings.CutPrefix(token, merchantPrefix)
	if !ok || len(raw) != 43 {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	return err == nil && len(decoded) == 32 && base64.RawURLEncoding.EncodeToString(decoded) == raw
}

func newMerchantToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return merchantPrefix + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

type Config struct {
	DemoOrigin                string
	InvoiceOnlyCheckout       bool // The public checkout host only serves issued invoices.
	Bitcoin, Litecoin         *utxo.Rail
	Telegram                  *TelegramProjectAPI
	TelegramSettingsState     TelegramSettingsState
	Origin                    string
	CheckoutOrigin            string
	Username                  string
	PasswordHash              string
	EnablePayments            bool
	BSCUSDTObservation        func(context.Context, string) BSCUSDTObservation
	TRON                      *TRONProjectConfig
	Ethereum                  *EthereumProjectConfig
	TONCatalog                bool
	EnableTONIssuance         bool
	EnableTONUSDTIssuance     bool
	TONObserved               func(string) bool
	TONAddressClose           TONAddressCloseBinding // explicit injection only; nil is deliberately OFF
	TONReceiptRead            TONReceiptReadSource   // explicit owner lookup injection only
	WorkspaceBSC              *bscsettings.Store
	Sources                   *NetworkSources
	PauseBSC                  func(context.Context) (func(), error)
	BNBReady                  func(context.Context, string) bool
	USDCCatalog, USDCIssuance bool
	USDCReady                 func(context.Context, string) (bool, error)
	USDCRecovery              func(string, uint64, string, uint64, bool) string
	USDCAnchor                func(context.Context) (uint64, string, uint64, error)
	USDCReceiverQualified     func(project, destination, key string) bool
	// TrustProxyTLS requires a listener reachable exclusively through an
	// ingress that overwrites X-Forwarded-Proto.
	TrustProxyTLS bool
}

// ownerGenerationAdmission is the dormant compatibility seam. A nil
// Service.generation keeps stock env-based login. If the private seam is
// explicitly selected, missing callbacks deny; no HTTP, env or Config option
// selects it. Verify must check the actual password and any required factor
// for the returned epoch; Current must consult the same trusted authority.
type ownerGenerationAdmission struct {
	verify  func(context.Context, string, string) (int64, error)
	current func(context.Context, string) (int64, error)
	// Only the private auth-only constructor enables a DB-chosen first owner.
	selected bool
}

type Service struct {
	failures               failureJournal
	alertProbe             alertProbeGate
	ltcOverview            ltcBalanceCursor
	db                     *sql.DB
	config                 Config
	host                   string
	sessions               *authsession.Registry
	generation             *ownerGenerationAdmission // Immutable once mounted; nil is stock legacy.
	factor                 cipher.AEAD
	factorChallenges       factorChallenges
	csrfKey                [32]byte
	loginMu                sync.Mutex
	loginAvailableAt       time.Time
	tonAddressClose        *tonAddressClose
	tonReceiptRead         *tonReceiptRead
	workspaceMerchantProbe http.Handler
}

func New(db *sql.DB, config Config) (*Service, error) {
	if config.TelegramSettingsState != "" && (config.Telegram != nil || !config.TelegramSettingsState.valid()) {
		return nil, errors.New("invalid Telegram settings startup state")
	}
	if config.Telegram != nil && (config.Telegram.Read == nil || config.Telegram.Replace == nil) {
		return nil, errors.New("incomplete Telegram project settings configuration")
	}
	if config.Telegram != nil && config.Telegram.Verification != nil &&
		(config.Telegram.Verification.Prepare == nil || config.Telegram.Verification.Confirm == nil) {
		return nil, errors.New("incomplete Telegram project verification configuration")
	}
	host, ok := originHost(config.Origin)
	if db == nil || !ok || !displayText(config.Username, 128) {
		return nil, errors.New("simple m0: invalid owner configuration")
	}
	cost, err := bcrypt.Cost([]byte(config.PasswordHash))
	if err != nil || cost < bcrypt.DefaultCost || cost > 16 {
		return nil, errors.New("simple m0: invalid owner password hash")
	}
	if config.EnablePayments {
		checkoutHost, valid := originHost(config.CheckoutOrigin)
		if !valid || checkoutHost == host {
			return nil, errors.New("simple m0: invalid checkout origin")
		}
	}
	s := &Service{db: db, config: config, host: host, sessions: authsession.New()}
	if config.Sources != nil {
		s.factor, err = factorCipher(config.Sources.Key)
		if err != nil {
			return nil, err
		}
	}
	closeBinding := config.TONAddressClose
	if read := config.TONReceiptRead; read != nil {
		// The receipt lease and its rotation closure are one trusted object.
		// Do not accept a separately injected closer, even for the same project.
		if closeBinding != nil {
			return nil, errors.New("TON receipt lookup requires one paired owner binding")
		}
		closeBinding = read
	}
	if b := closeBinding; b != nil {
		project, current := b.TONAddressCloseScope()
		raw, _, valid := normalizeTONAddress(current)
		if !config.TONCatalog || !projectPattern.MatchString(project) || !valid || raw != current {
			return nil, errors.New("invalid scoped TON address closure binding")
		}
		s.tonAddressClose = &tonAddressClose{project, current, b.StageTONAddressClose}
	}

	if b := config.TONReceiptRead; b != nil {
		s.tonReceiptRead = &tonReceiptRead{s.tonAddressClose.project, b.LookupTONReceipt}
	}
	if _, err := rand.Read(s.csrfKey[:]); err != nil {
		return nil, errors.New("simple m0: cannot initialize owner sessions")
	}
	return s, nil
}

func originHost(origin string) (string, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.Scheme != "https" || u.User != nil ||
		origin != "https://"+u.Host || strings.ToLower(u.Host) != u.Host {
		return "", false
	}
	return u.Host, true
}

func (s *Service) admitted(r *http.Request) bool {
	if r == nil || r.Host != s.host {
		return false
	}
	proxy := s.config.TrustProxyTLS && exactHeader(r.Header, "X-Forwarded-Proto", "https")
	if r.TLS == nil && !proxy {
		return false
	}
	if r.Method == http.MethodGet && len(r.Header.Values("Origin")) == 0 {
		return true
	}
	return exactHeader(r.Header, "Origin", s.config.Origin)
}

func exactHeader(headers http.Header, key, want string) bool {
	values := headers.Values(key)
	return len(values) == 1 && values[0] == want
}

func sessionToken(r *http.Request) string {
	cookies := r.CookiesNamed(sessionCookie)
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}

func (s *Service) csrf(token string) string {
	mac := hmac.New(sha256.New, s.csrfKey[:])
	_, _ = mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Service) session(r *http.Request, verifyCSRF bool) (authsession.Session, bool) {
	return s.sessionWith(r, verifyCSRF, s.db)
}

func (s *Service) sessionWith(r *http.Request, verifyCSRF bool, query ownerProjectQuery) (authsession.Session, bool) {
	if !s.admitted(r) {
		return authsession.Session{}, false
	}
	token := sessionToken(r)
	var session authsession.Session
	var epoch int64
	var reason string
	if s.generation == nil && s.factor == nil {
		session, reason = s.sessions.Lookup(token)
	} else if s.generation == nil {
		session, epoch, reason = s.lookupFactorSession(token)
	} else {
		session, epoch, reason = s.sessions.LookupOwnerGeneration(token)
	}
	if reason != "valid_token" || ((!s.adoptedFirstOwner()) && session.Admin != s.config.Username) {
		return authsession.Session{}, false
	}
	if verifyCSRF {
		values := r.Header.Values("X-Huetix-CSRF")
		if len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), []byte(s.csrf(token))) != 1 {
			return authsession.Session{}, false
		}
	}
	if s.factor != nil && s.generation == nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		current, err := s.readFactorRevision(ctx, query)
		if err != nil || ctx.Err() != nil {
			return authsession.Session{}, false
		}
		if current != epoch {
			s.sessions.Revoke(token)
			return authsession.Session{}, false
		}
		latest, stored, why := s.lookupFactorSession(token)
		if why != "valid_token" || stored != epoch || latest != session {
			return authsession.Session{}, false
		}
	}
	if s.generation != nil {
		if !s.currentGeneration(r.Context(), session.Admin, epoch) {
			// A selected profile can lose a nonwaiting local lease temporarily.
			// The request is denied, but that does not invalidate a known token.
			if !s.adoptedFirstOwner() {
				s.sessions.Revoke(token)
			}
			return authsession.Session{}, false
		}
		// Do not keep a local token that was revoked while the read was
		// in progress. This still does not fence an already admitted write.
		latest, stored, why := s.sessions.LookupOwnerGeneration(token)
		if why != "valid_token" || stored != epoch || latest != session {
			return authsession.Session{}, false
		}
	}
	return session, true
}

func (s *Service) adoptedFirstOwner() bool {
	return s.generation != nil && s.generation.selected
}

func (s *Service) currentGeneration(parent context.Context, admin string, expected int64) bool {
	if s.generation == nil || s.generation.verify == nil || s.generation.current == nil || expected <= 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return false
	}
	current, err := s.generation.current(ctx, admin)
	return err == nil && ctx.Err() == nil && current == expected
}

func (s *Service) RequireOwner(c *gin.Context) {
	// No payment/project privileges for the prototype. Revalidation here
	// is only session admission, not a same-transaction write fence.
	if s.generation != nil && (c.Request.Method != http.MethodGet || c.FullPath() != "/api/auth/workspace") {
		c.Abort()
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if _, ok := s.session(c.Request, true); !ok {
		c.Abort()
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if s.config.Sources != nil {
		s.observeOwner(c.Request)
	}
	c.Next()
}

// AuthorizeOwner checks both the browser session and the selected project.
func (s *Service) AuthorizeOwner(r *http.Request, projectID string) error {
	if r == nil || s.generation != nil {
		return ErrUnauthorized
	}
	return s.authorizeProject(r.Context(), s.db, r, projectID)
}

// AuthorizeOwnerCreate rechecks authorization after fetching a quote and
// after the allocator locks the project. The caller supplies the transaction
// owning invoice issuance, so authentication requires no additional connection.
func (s *Service) AuthorizeOwnerCreate(ctx context.Context, tx *sql.Tx, r *http.Request, projectID string) error {
	if s.generation != nil || !s.config.EnablePayments || tx == nil || r == nil || r.Method != http.MethodPost {
		return ErrUnauthorized
	}
	return s.authorizeProject(ctx, tx, r, projectID)
}

type ownerProjectQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Service) authorizeProject(ctx context.Context, query ownerProjectQuery, r *http.Request, projectID string) error {
	session, ok := s.sessionWith(r, true, query)
	if !ok {
		return ErrUnauthorized
	}
	if !projectPattern.MatchString(projectID) {
		return ErrNotFound
	}
	var exists bool
	err := query.QueryRowContext(ctx, `
        SELECT EXISTS(SELECT 1 FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2)
    `, projectID, session.Admin).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

// MerchantProject resolves the project exclusively from the issued bearer.
// Tokens are never selected from the database or considered owner credentials.
func (s *Service) MerchantProject(ctx context.Context, token string) (string, error) {
	return s.merchantProject(ctx, token, true)
}

func (s *Service) MerchantReadProject(ctx context.Context, token string) (string, error) {
	return s.merchantProject(ctx, token, false)
}

func (s *Service) merchantProject(ctx context.Context, token string, create bool) (string, error) {
	if !validMerchantToken(token) {
		return "", ErrUnauthorized
	}
	digest := sha256.Sum256([]byte(token))
	var projectID string
	err := s.db.QueryRowContext(ctx, `
        SELECT project_id FROM huetix_m0.merchant_credentials
        WHERE token_hash=$1 AND revoked_at IS NULL
        AND CASE WHEN $2::boolean THEN can_create ELSE can_read END
    `, digest[:], create).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return projectID, err
}

// AuthorizeMerchantCreate rechecks the token inside the same transaction
// that holds the project row and serializes invoice creation.
func (s *Service) AuthorizeMerchantCreate(ctx context.Context, tx *sql.Tx, token, projectID string) error {
	if tx == nil || !validMerchantToken(token) || !projectPattern.MatchString(projectID) {
		return ErrUnauthorized
	}
	digest := sha256.Sum256([]byte(token))
	var id string
	err := tx.QueryRowContext(ctx, `
        SELECT id FROM huetix_m0.merchant_credentials
        WHERE token_hash=$1 AND project_id=$2 AND revoked_at IS NULL AND can_create
        FOR SHARE
    `, digest[:], projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}

type authData struct {
	State             string             `json:"state"`
	CSRF              string             `json:"csrf_token,omitempty"`
	ExpiresAt         string             `json:"expires_at,omitempty"`
	PaymentCapability *paymentCapability `json:"payment_capability,omitempty"`
}

type paymentCapability struct {
	Kind           string `json:"kind"`
	OwnerOrigin    string `json:"owner_origin"`
	CheckoutOrigin string `json:"checkout_origin"`
}

func (s *Service) authResult(token string, session authsession.Session) authData {
	data := authData{State: "authenticated", CSRF: s.csrf(token),
		ExpiresAt: session.Expires.UTC().Truncate(time.Second).Format(time.RFC3339)}
	if s.config.EnablePayments && s.generation == nil {
		data.PaymentCapability = &paymentCapability{
			Kind: "ordinary-pg-owner-payment-v1", OwnerOrigin: s.config.Origin, CheckoutOrigin: s.config.CheckoutOrigin}
	}
	return data
}

// The owner login is single-account. A shared burst bound caps concurrent
// bcrypt work without trusting request IP headers or building unbounded state.
func (s *Service) allowLogin(now time.Time) bool {
	const interval = 2 * time.Second
	const burst = 8
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if !now.Before(s.loginAvailableAt) {
		s.loginAvailableAt = now.Add(interval)
		return true
	}
	if s.loginAvailableAt.Sub(now) >= burst*interval {
		return false
	}
	s.loginAvailableAt = s.loginAvailableAt.Add(interval)
	return true
}

func (s *Service) login(c *gin.Context) {
	var req struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		FactorCode string `json:"factor_code"`
	}
	if !s.admitted(c.Request) || !decode(c, &req) {
		failure(c, http.StatusForbidden, "auth.invalid_credentials")
		return
	}
	if req.FactorCode != "" {
		if req.Username != "" || req.Password != "" || len(req.FactorCode) > 64 || s.generation != nil {
			failure(c, http.StatusForbidden, "auth.invalid_credentials")
			return
		}
		if s.allowFactorAttempt(c) {
			s.finishFactorLogin(c, req.FactorCode)
		}
		return
	}
	if req.Username == "" || len(req.Password) == 0 || len(req.Password) > 72 {
		failure(c, http.StatusForbidden, "auth.invalid_credentials")
		return
	}
	if !s.allowFactorAttempt(c) {
		return
	}
	if s.generation != nil {
		s.loginAtGeneration(c, req.Username, req.Password)
		return
	}
	s.loginStock(c, req.Username, req.Password)
}

func (s *Service) loginAtGeneration(c *gin.Context, username, password string) {
	deny := func() { failure(c, http.StatusForbidden, "auth.invalid_credentials") }
	if s.generation.verify == nil || s.generation.current == nil ||
		(!s.adoptedFirstOwner() && subtle.ConstantTimeCompare([]byte(username), []byte(s.config.Username)) != 1) {
		deny()
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		deny()
		return
	}
	account := s.config.Username
	if s.adoptedFirstOwner() {
		account = username // Bound to the actual same-row verifier and generation below.
	}
	epoch, err := s.generation.verify(ctx, account, password)
	if err != nil || ctx.Err() != nil || !s.currentGeneration(ctx, account, epoch) {
		deny()
		return
	}
	previous := sessionToken(c.Request)
	if !s.adoptedFirstOwner() {
		s.sessions.Revoke(previous) // Preserve the legacy prototype replacement order.
	}
	token, err := s.sessions.MintAtOwnerGeneration(account, epoch)
	if err != nil {
		unavailable(c)
		return
	}
	session, stored, reason := s.sessions.LookupOwnerGeneration(token)
	if reason != "valid_token" || stored != epoch || !s.currentGeneration(ctx, session.Admin, epoch) {
		s.sessions.Revoke(token)
		deny()
		return
	}
	if s.adoptedFirstOwner() {
		// A failed final authority read revokes only the new candidate above.
		// An already verified old cookie survives a temporary lease refusal.
		s.sessions.Revoke(previous)
	}
	// A later rotation cannot relabel this bearer: its original epoch is
	// checked again on every admitted prototype owner session request.
	s.writeLogin(c, token, session)
}

func (s *Service) writeLogin(c *gin.Context, token string, session authsession.Session) {
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: session.Expires})
	success(c, http.StatusOK, s.authResult(token, session))
}

func (s *Service) info(c *gin.Context) {
	session, ok := s.session(c.Request, false)
	if !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	success(c, http.StatusOK, s.authResult(sessionToken(c.Request), session))
}

// The signed-in shell reads account and payment-method labels separately
// from the session wire. Viewing settings does not depend on RPC readiness.
func (s *Service) workspace(c *gin.Context) {
	success(c, http.StatusOK, gin.H{
		"admin_username": s.config.Username,
		"runtime_mode":   "gateway",
		"trade_type":     gin.H{"usdt.bep20": "USDT (BSC)"},
		"trade_fiat":     []string{"USD"},
		"trade_crypto":   []string{"USDT"},
		"trade_network":  gin.H{"bsc": "BSC"},
	})
}

func (s *Service) logout(c *gin.Context) {
	if _, ok := s.session(c.Request, true); !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	s.sessions.Revoke(sessionToken(c.Request))
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
	success(c, http.StatusOK, authData{State: "anonymous"})
}
