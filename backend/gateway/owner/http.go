package owner

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

var addressPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

func (s *Service) Mount(engine *gin.Engine) {
	admitReview := newPaymentReviewAdmission()
	auth := engine.Group("/api/auth", noStore)
	auth.POST("/login", noQuery, s.login)
	auth.GET("/info", noQuery, s.info)
	auth.POST("/logout", noQuery, s.logout)
	auth.GET("/workspace", s.RequireOwner, noQuery, s.workspace)
	if s.config.Sources != nil {
		auth.POST("/recover", noQuery, s.ownerRecover)
		workspace := engine.Group("/api/admin/workspace", noStore, s.RequireOwner, noQuery)
		s.mountFactors(workspace)
		workspace.POST("/overview", s.workspaceOverview)
		workspace.POST("/projects/:project_id/transfer", s.workspaceTransfer)
		workspace.POST("/projects/:project_id/case-journal", admitReview, s.caseJournal)
		workspace.GET("/projects/:project_id/notifications/:trade", s.workspaceNotifications)
		s.mountWorkspace(workspace, engine)
		if s.config.DemoOrigin != "" {
			workspace.GET("/demo", s.demoSettings)
			workspace.POST("/demo", s.demoSettings)
		}
		workspace.POST("/issuance", s.workspaceIssuance)
		sources := engine.Group("/api/admin/network-sources", noStore, s.RequireOwner, noQuery)
		sources.GET("", s.readSources)
		sources.PUT("/:network", s.saveSource)
		sources.POST("/:network/check", s.checkSource)
		if s.config.Sources.Core != nil {
			sources.GET("/:network/core", s.readCoreSource)
			sources.POST("/:network/core/check", s.checkCoreSource)
			sources.PUT("/:network/core", s.saveCoreSource)
		}
	}
	projects := engine.Group("/api/admin/projects", noStore, s.RequireOwner)
	s.mountReceiver(projects, "/:project_id/bitcoin-address", s.config.Bitcoin)
	s.mountReceiver(projects, "/:project_id/litecoin-address", s.config.Litecoin)
	s.mountTelegramProjectRead(engine)
	if s.config.Telegram != nil {
		projects.PUT("/:project_id/telegram", noQuery, s.replaceTelegramProject)
		if s.config.Telegram.Verification != nil {
			projects.POST("/:project_id/telegram/test", noQuery, s.prepareTelegramProjectTest)
			projects.POST("/:project_id/telegram/confirm", noQuery, s.confirmTelegramProjectTest)
		}
	}
	projects.GET("", noQuery, s.projects)
	projects.POST("", noQuery, s.createProject)
	projects.GET("/:project_id/dashboard", noQuery, s.dashboard)
	projects.GET("/:project_id/report", s.merchantReport)
	projects.GET("/:project_id/checkout-analytics", s.checkoutAnalytics)
	if s.config.Telegram != nil && s.config.Telegram.DeliveryRead != nil {
		projects.GET("/:project_id/telegram-delivery/:trade_id/:event_kind", noQuery, admitReview, s.readTelegramProjectDelivery)
	}
	projects.GET("/:project_id/payment-review", admitReview, s.readTONPaymentReview)
	projects.GET("/:project_id/payment-review/bsc-usdt", validateBSCUSDTReviewQuery, admitReview, s.readBSCUSDTPaymentReview)
	projects.GET("/:project_id/payment-review/bsc-usdt-unassigned", admitReview, s.readBSCUSDTUnassignedReview)
	if s.config.USDCCatalog {
		projects.GET("/:project_id/payment-review/bsc-usdc", admitReview, s.readBSCUSDCPaymentReview)
	}
	if s.tonReceiptRead != nil {
		projects.GET("/:project_id/payment-review/ton-receipt/:tx_hash", noQuery, admitReview, s.readTONReceiptByHash)
	}
	projects.GET("/:project_id/payment-review/tron", admitReview, s.readTRONPaymentReview)
	projects.GET("/:project_id/payment-review/ethereum-tokens", admitReview, s.readEthereumTokenReview)
	projects.GET("/:project_id/payment-review/ethereum-native", admitReview, s.readEthereumNativeReview)
	if s.config.BSCUSDTObservation != nil {
		projects.GET("/:project_id/bsc-usdt-observation", noQuery, s.bscUSDTObservation)
	}
	if s.config.WorkspaceBSC != nil {
		projects.GET("/:project_id/bsc-settings", noQuery, s.bscSettings)
		projects.PUT("/:project_id/bsc-settings", noQuery, s.saveBSCSettings)
	}
	projects.GET("/:project_id/address", noQuery, s.currentAddress)
	projects.PUT("/:project_id/address", noQuery, s.setAddress)
	if s.config.Ethereum != nil {
		projects.GET("/:project_id/ethereum-address", noQuery, s.currentEthereum)
		projects.PUT("/:project_id/ethereum-address", noQuery, s.setEthereum)
	}
	if s.config.TRON != nil {
		projects.GET("/:project_id/tron-address", noQuery, s.currentTRON)
		projects.PUT("/:project_id/tron-address", noQuery, s.setTRON)
	}
	if s.config.TONCatalog {
		projects.GET("/:project_id/ton-address", noQuery, s.currentTONAddress)
		projects.GET("/:project_id/ton-usdt", noQuery, s.currentTONUSDT)
		projects.PUT("/:project_id/ton-address", noQuery, s.setTONAddress)
	}
	if s.config.USDCCatalog {
		projects.GET("/:project_id/usdc", noQuery, s.currentUSDC)
		projects.POST("/:project_id/usdc", noQuery, s.setUSDC)
	}
	projects.GET("/:project_id/wallets", s.wallets)
	projects.GET("/:project_id/callback", noQuery, s.currentCallback)
	projects.POST("/:project_id/callback", noQuery, s.setCallback)
	projects.POST("/:project_id/credentials", noQuery, s.issueCredential)
	projects.GET("/:project_id/credentials", noQuery, s.listCredentials)
	projects.DELETE("/:project_id/credentials/:credential_id", noQuery, s.revokeCredential)
}

func noStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Next()
}

func noQuery(c *gin.Context) {
	if c.Request.URL.RawQuery != "" || c.Request.URL.ForceQuery {
		c.Abort()
		invalid(c)
		return
	}
	c.Next()
}

func success(c *gin.Context, status int, data any) {
	c.JSON(status, gin.H{"code": status, "data": data})
}
func failure(c *gin.Context, status int, code string) {
	c.JSON(status, gin.H{"code": status, "error": gin.H{"code": code}})
}
func invalid(c *gin.Context)     { failure(c, http.StatusBadRequest, "invalid_request") }
func unavailable(c *gin.Context) { failure(c, http.StatusServiceUnavailable, "owner_unavailable") }
func missing(c *gin.Context)     { failure(c, http.StatusNotFound, "project_not_found") }

func decode(c *gin.Context, dst any) bool {
	return decodeBounded(c, dst, 4096)
}

func decodeBounded(c *gin.Context, dst any, limit int64) bool {
	types := c.Request.Header.Values("Content-Type")
	if len(types) != 1 {
		return false
	}
	typ, params, err := mime.ParseMediaType(types[0])
	if err != nil || typ != "application/json" || (len(params) != 0 &&
		(len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) {
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	object := json.NewDecoder(bytes.NewReader(raw))
	token, err := object.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for object.More() {
		field, err := object.Token()
		key, ok := field.(string)
		if err != nil || !ok || key != strings.ToLower(key) || seen[key] {
			return false
		}
		seen[key] = true
		var v json.RawMessage
		if object.Decode(&v) != nil || bytes.Equal(v, []byte("null")) {
			return false
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil && errors.Is(d.Decode(new(any)), io.EOF)
}

func displayText(value string, maxRunes int) bool {
	if !utf8.ValidString(value) || strings.TrimSpace(value) != value || value == "" || utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	for _, r := range value {
		if r == utf8.RuneError || unicode.IsOneOf([]*unicode.RangeTable{unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp}, r) {
			return false
		}
	}
	return true
}

func randomID(prefix string, size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

func normalizeAddress(value string) (string, bool) {
	if !addressPattern.MatchString(value) || value == "0x0000000000000000000000000000000000000000" || strings.EqualFold(value, orderstore.TokenContract) {
		return "", false
	}
	return strings.ToLower(value), true
}
