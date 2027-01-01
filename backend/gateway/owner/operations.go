package owner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

func (s *Service) mountOperations(g *gin.RouterGroup) {
	g.POST("/archive-preview", s.archive)
	g.GET("/backup", s.backup)
	g.POST("/backup", s.backup)
	g.GET("/projects/:project_id/sdk-check", s.sdkCredentials)
	g.POST("/projects/:project_id/sdk-check", s.sdkCheck)
	g.POST("/projects/:project_id/sdk-read", s.sdkRead)
	g.POST("/projects/:project_id/sdk-create", s.sdkCreate)
	g.GET("/projects/:project_id/sdk-manual/:fiat", s.sdkManual)
	g.POST("/projects/:project_id/sdk-manual/:fiat", s.sdkManual)
}

type sdkProbe struct {
	Version     string `json:"version,omitempty"`
	DemoTrade   string `json:"demo_trade_id,omitempty"`
	ID          string `json:"id"`
	Token       string `json:"token"`
	ExternalRef string `json:"external_order_id,omitempty"`
}

// SetWorkspaceMerchantProbe binds the completed HTTP composition before serving.
func (s *Service) SetWorkspaceMerchantProbe(handler http.Handler) {
	s.workspaceMerchantProbe = handler
}

func (s *Service) sdkCredentials(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Second)
	defer cancel()
	const query = `
 SELECT p.callback_version,k.id,k.label,k.revoked_at IS NULL,k.can_create,k.can_read
 FROM huetix_m0.projects p LEFT JOIN huetix_m0.merchant_credentials k ON k.project_id=p.id
 WHERE p.id=$1 AND p.owner_username=$2 ORDER BY k.id COLLATE "C" LIMIT 1001`
	rows, err := s.db.QueryContext(ctx, query, c.Param("project_id"), s.config.Username)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	items := []credentialInfo{}
	var version sql.NullInt64
	for rows.Next() {
		var id, label sql.NullString
		var active bool
		var create, read sql.NullBool
		if rows.Scan(&version, &id, &label, &active, &create, &read) != nil || len(items) >= 1000 {
			unavailable(c)
			return
		}
		if !id.Valid {
			continue
		}
		item := credentialInfo{ID: id.String, Label: label.String, State: "revoked", Scopes: []string{}}
		if active {
			item.State = "active"
		}
		if create.Bool {
			item.Scopes = append(item.Scopes, "orders:create")
		}
		if read.Bool {
			item.Scopes = append(item.Scopes, "orders:read")
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, http.StatusOK, gin.H{"items": items, "signing_version": version.Int64, "checkout_origin": s.config.CheckoutOrigin})
	}
}

func (s *Service) sdkCheck(c *gin.Context) {
	s.sdkRequest(c, false)
}
func (s *Service) sdkRead(c *gin.Context) {
	s.sdkRequest(c, true)
}

func (s *Service) sdkRequest(c *gin.Context, read bool) {
	if !s.workspaceAccess(c) {
		return
	}
	var req sdkProbe
	ok := decodeBounded(c, &req, 2048)
	path, versionOK := sdkOrderPath(req.Version)
	if !ok || !versionOK || !credentialPattern.MatchString(req.ID) || !validMerchantToken(req.Token) ||
		(read && !displayText(req.ExternalRef, 128)) || (!read && (req.ExternalRef != "" || req.DemoTrade != "")) ||
		(req.DemoTrade != "" && !contactTrade.MatchString(req.DemoTrade)) {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 11*time.Second)
	defer cancel()
	project := c.Param("project_id")
	canCreate, canRead, err := s.sdkGrant(ctx, project, req)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !canRead {
		missing(c)
		return
	}
	if err != nil || s.workspaceMerchantProbe == nil {
		unavailable(c)
		return
	}
	if status, result := s.sdkMerchantGET(ctx, project, req.Token, "/api/merchant/v1/connection"); status != http.StatusOK || !result.SameProject {
		if status == http.StatusNotFound || status == http.StatusUnauthorized {
			missing(c)
		} else {
			unavailable(c)
		}
		return
	}
	data := gin.H{"same_project": true, "project_id": project, "can_create": canCreate, "can_read": canRead}
	if read {
		readPath := path + "?" + url.Values{"external_order_id": {req.ExternalRef}}.Encode()
		status, result := s.sdkMerchantGET(ctx, project, req.Token, readPath)
		switch {
		case status == http.StatusBadRequest:
			invalid(c)
			return
		case status == http.StatusNotFound || status == http.StatusUnauthorized:
			missing(c)
			return
		case status != http.StatusOK || result.Code != http.StatusOK || result.Data.ExternalRef != req.ExternalRef || !contactTrade.MatchString(result.Data.Trade) || path == sdkV2Path && !validSDKManualOrder(result):
			unavailable(c)
			return
		}
		data["trade_id"], data["external_order_id"] = result.Data.Trade, result.Data.ExternalRef
		data["money"], data["fiat"], data["trade_type"] = result.Data.Money, result.Data.Fiat, result.Data.Method
		comparable := result.Data.Method == "usdt.bep20" && (path == sdkV1Path || result.Data.CallbackProfile == "huetix-paid-v3")
		if req.DemoTrade != "" && (req.DemoTrade != result.Data.Trade || !comparable) {
			missing(c)
			return
		}
		if comparable {
			fingerprint, err := sdkOrderFingerprint(project, path, result)
			if err != nil {
				unavailable(c)
				return
			}
			data["order_fingerprint"] = fingerprint
			if req.DemoTrade != "" {
				demo, err := verifySDKTestEvent(path)
				if err != nil {
					unavailable(c)
					return
				}
				data["demo_fingerprint"] = fingerprint
				data["test_event"] = demo
			}
		}
		if path == sdkV2Path {
			data["callback_profile"] = result.Data.CallbackProfile
			data["rate"] = result.Data.Rate
		}
	}
	// Recheck the exact selected grant after the read. A revoked token or an
	// expired owner session cannot disclose the result.
	if create, read, err := s.sdkGrant(ctx, project, req); err != nil || !read || create != canCreate {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, http.StatusOK, data)
	}
}

// sdkOrderFingerprint covers only immutable terms returned by the selected
// merchant API. It cannot be used as a payment receipt or a webhook signature.
func sdkOrderFingerprint(project, path string, order sdkMerchantResponse) (string, error) {
	// Both API versions supply immutable terms with different field names.
	// Status, received amounts and credentials are outside this projection.
	raw, err := json.Marshal([]any{"huetix-sdk-order-v1", project, path, order.Data})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func (s *Service) sdkGrant(ctx context.Context, project string, req sdkProbe) (bool, bool, error) {
	digest := sha256.Sum256([]byte(req.Token))
	const query = `
 SELECT k.can_create,k.can_read FROM huetix_m0.merchant_credentials k
 JOIN huetix_m0.projects p ON k.project_id=p.id
 WHERE p.id=$1 AND p.owner_username=$2 AND k.id=$3 AND k.token_hash=$4 AND k.revoked_at IS NULL`
	var create, read bool
	err := s.db.QueryRowContext(ctx, query, project, s.config.Username, req.ID, digest[:]).Scan(&create, &read)
	return create, read, err
}

type sdkMerchantResponse struct {
	SameProject bool `json:"same_project"`
	Code        int  `json:"code"`
	Data        struct {
		Trade           string `json:"trade_id"`
		ExternalRef     string `json:"external_order_id"`
		Money           string `json:"money"`
		Fiat            string `json:"fiat"`
		Method          string `json:"trade_type"`
		CallbackProfile string `json:"callback_profile"`
		Rate            string `json:"rate"`
		RateUnit        string `json:"rate_unit"`
		ChainID         uint64 `json:"chain_id"`
		Contract        string `json:"token_contract"`
		Address         string `json:"address"`
		Amount          string `json:"amount"`
		ExpiredAt       int64  `json:"expired_at"`
		Recipient       string `json:"recipient"`
		ActualAmount    string `json:"actual_amount"`
		ActualRaw       string `json:"actual_amount_raw"`
		ExpiredAtUTC    string `json:"expired_at_utc"`
	} `json:"data"`
}

func (s *Service) sdkMerchantGET(ctx context.Context, project, token, path string) (int, sdkMerchantResponse) {
	return s.sdkMerchantRequest(ctx, project, token, http.MethodGet, path, nil)
}

func (s *Service) sdkMerchantRequest(ctx context.Context, project, token, method, path string, body []byte) (int, sdkMerchantResponse) {
	var result sdkMerchantResponse
	request, err := http.NewRequestWithContext(ctx, method, s.config.CheckoutOrigin+path, bytes.NewReader(body))
	if err != nil {
		return http.StatusServiceUnavailable, result
	}
	// There is no dial. The configured HTTPS ingress and the real merchant
	// handlers are exercised by an internal request carrying only this bearer.
	request.TLS = &tls.ConnectionState{}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Huetix-Expected-Project", project)
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	s.workspaceMerchantProbe.ServeHTTP(response, request)
	if (response.Code == http.StatusOK || response.Code == http.StatusCreated) && (response.Body.Len() > 16<<10 || json.Unmarshal(response.Body.Bytes(), &result) != nil) {
		return http.StatusServiceUnavailable, sdkMerchantResponse{}
	}
	return response.Code, result
}

func (s *Service) sdkCreate(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var req struct {
		sdkProbe
		Amount  string `json:"amount"`
		Fiat    string `json:"fiat,omitempty"`
		Confirm bool   `json:"confirm"`
	}
	ok := decodeBounded(c, &req, 2048)
	path, versionOK := sdkOrderPath(req.Version)
	if !ok || !versionOK || req.DemoTrade != "" || !req.Confirm || !credentialPattern.MatchString(req.ID) || !validMerchantToken(req.Token) ||
		!displayText(req.ExternalRef, 128) || len(req.ExternalRef) > 128 {
		invalid(c)
		return
	}
	fiat, amount := "USD", req.Amount
	if path == sdkV2Path {
		parsed, err := fiatamount.ParseManualAmountV2(fiatamount.Currency(req.Fiat), req.Amount)
		if err != nil {
			invalid(c)
			return
		}
		fiat, amount = req.Fiat, parsed.Decimal()
	} else if req.Fiat != "" || !directUSD.MatchString(req.Amount) || req.Amount == "0.00" {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 21*time.Second)
	defer cancel()
	project := c.Param("project_id")
	create, read, err := s.sdkGrant(ctx, project, req.sdkProbe)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!create || !read) {
		missing(c)
		return
	}
	if err != nil || s.workspaceMerchantProbe == nil {
		unavailable(c)
		return
	}
	const method = "usdt.bep20"
	body, _ := json.Marshal(gin.H{"external_order_id": req.ExternalRef, "trade_type": method, "money": amount, "fiat": fiat})
	status, result := s.sdkMerchantRequest(ctx, project, req.Token, http.MethodPost, path, body)
	switch {
	case status == http.StatusBadRequest:
		invalid(c)
		return
	case status == http.StatusConflict:
		failure(c, status, "sdk.order_conflict")
		return
	case status != http.StatusCreated && status != http.StatusOK:
		unavailable(c)
		return
	case result.Code != status || result.Data.ExternalRef != req.ExternalRef || result.Data.Money != amount ||
		result.Data.Fiat != fiat || path == sdkV2Path && !validSDKManualOrder(result) || result.Data.Method != method || !contactTrade.MatchString(result.Data.Trade):
		unavailable(c)
		return
	}
	if create, read, err = s.sdkGrant(ctx, project, req.sdkProbe); err != nil || !read || !create {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		data := gin.H{"same_project": true, "project_id": project, "external_order_id": req.ExternalRef, "trade_id": result.Data.Trade, "created": status == http.StatusCreated}
		if path == sdkV2Path {
			data["callback_profile"] = result.Data.CallbackProfile
			data["rate"] = result.Data.Rate
			data["money"] = result.Data.Money
			data["fiat"] = result.Data.Fiat
		}
		success(c, http.StatusOK, data)
	}
}

const (
	workspaceBackupFormat = "huetix-project-appearance-v1"
	legacyBackupFormat    = "huetix-coss-project-appearance-v1"
)

type backupProject struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	publicBrand
	Audience bool `json:"audience"`
}
type settingsBackup struct {
	Format   string          `json:"format"`
	Projects []backupProject `json:"projects"`
}
type backupRequest struct {
	Action  string         `json:"action"`
	Backup  settingsBackup `json:"backup"`
	Receipt string         `json:"receipt,omitempty"`
}

func (s *Service) backup(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var req backupRequest
	write := false
	if c.Request.Method == http.MethodPost {
		const maxBackupBytes = 8 << 20
		if !decodeBounded(c, &req, maxBackupBytes) || !oneOf(req.Action, "inspect", "restore") ||
			!oneOf(req.Backup.Format, workspaceBackupFormat, legacyBackupFormat) || len(req.Backup.Projects) > 128 ||
			(req.Action == "restore" && !archiveDigest.MatchString(req.Receipt)) {
			invalid(c)
			return
		}
		write = req.Action == "restore"
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: !write, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	projects, err := backupInventory(ctx, tx, s.config.Username)
	if err != nil {
		unavailable(c)
		return
	}
	if c.Request.Method == http.MethodGet {
		if tx.Commit() != nil {
			unavailable(c)
			return
		}
		if s.installationOwner(c) {
			success(c, 200, gin.H{"backup": settingsBackup{Format: workspaceBackupFormat, Projects: projects}, "created": time.Now().UTC()})
		}
		return
	}
	current := make(map[string]backupProject, len(projects))
	for _, p := range projects {
		current[p.ID] = p
	}
	var matched = []backupProject{}
	var skipped = []string{}
	var revisions []int64
	seen := make(map[string]bool, len(req.Backup.Projects))
	for _, entry := range req.Backup.Projects {
		if !projectPattern.MatchString(entry.ID) || seen[entry.ID] || !displayText(entry.Name, 128) ||
			entry.Revision < 0 || !entry.validLinks() || (entry.Title != "" && !displayText(entry.Title, 64)) ||
			!oneOf(entry.Accent, "", "blue", "green", "purple", "orange") ||
			!oneOf(entry.Language, "", "ru", "en", "zh") {
			invalid(c)
			return
		}
		seen[entry.ID] = true
		if entry.Logo != "" {
			if _, ok := cleanPhoto(entry.Logo, 192); !ok {
				invalid(c)
				return
			}
		}
		p, exists := current[entry.ID]
		if !exists {
			skipped = append(skipped, entry.ID)
			continue
		}
		entry.Name = p.Name
		matched = append(matched, entry)
		revisions = append(revisions, p.Revision)
	}
	receipt := digestJSON([]any{matched, skipped, revisions})
	if !write {
		if tx.Commit() != nil {
			unavailable(c)
			return
		}
		items := make([]gin.H, 0, len(matched))
		for _, item := range matched {
			items = append(items, gin.H{"project": item.Name, "id": item.ID})
		}
		if s.installationOwner(c) {
			success(c, 200, gin.H{"receipt": receipt, "projects": items, "missing": skipped})
		}
		return
	}
	if receipt != req.Receipt || len(matched) == 0 {
		failure(c, http.StatusConflict, "backup.preview_changed")
		return
	}
	for i, entry := range matched {
		next := struct {
			Revision int64 `json:"revision"`
			publicBrand
			Audience bool `json:"audience"`
		}{Revision: revisions[i] + 1, publicBrand: entry.publicBrand, Audience: entry.Audience}
		stored, _ := json.Marshal(next)
		var revision int64
		err := tx.QueryRowContext(ctx, `
 INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
 SELECT p.id,'profile',$1,$2::jsonb FROM huetix_m0.projects p WHERE p.id=$3 AND p.owner_username=$4
 ON CONFLICT(scope,section) DO UPDATE SET revision=excluded.revision,
 settings=(preferences.settings - 'help_url' - 'return_url' - 'previous') || excluded.settings,changed_at=clock_timestamp()
 WHERE preferences.revision=$5 RETURNING revision`, next.Revision, string(stored), entry.ID, s.config.Username, revisions[i]).Scan(&revision)
		if err != nil {
			unavailable(c)
			return
		}
	}
	if s.commitSetupWrite(c, tx) {
		success(c, 200, gin.H{"restored": len(matched), "missing": skipped})
	}
}

func backupInventory(ctx context.Context, tx *sql.Tx, username string) ([]backupProject, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.name,coalesce(s.revision,0),coalesce(s.settings,'{}'::jsonb)
 FROM huetix_m0.projects p LEFT JOIN huetix_coss.preferences s ON s.scope=p.id AND s.section='profile'
 WHERE p.owner_username=$1 ORDER BY p.id LIMIT 129`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []backupProject{}
	var total int
	for rows.Next() {
		var p backupProject
		var raw []byte
		if err := rows.Scan(&p.ID, &p.Name, &p.Revision, &raw); err != nil {
			return nil, err
		}
		var settings struct {
			publicBrand
			Audience bool `json:"audience"`
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			return nil, err
		}
		p.publicBrand, p.Audience = settings.publicBrand, settings.Audience
		total += len(p.Logo)
		if len(projects) >= 128 || total > 6<<20 || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("Workspace appearance backup exceeds limits")
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}
