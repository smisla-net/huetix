package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// TelegramProjectAPI is optional and is mounted only when a compatible
// project-scoped backend is provided. It must never call Telegram under a
// project write lock. Return only the supplied safe DTO, never credential data.
type TelegramProjectAPI struct {
	SupportAvailable func(context.Context, string) bool
	Verification     *TelegramProjectVerification
	DeliveryRead     TelegramProjectDeliveryRead
	Read             func(context.Context, string, string) (TelegramProjectView, error)
	Replace          func(context.Context, *sql.Tx, string, TelegramProjectUpdate) (TelegramProjectView, error)
}

var ErrTelegramProjectConflict = errors.New("telegram project settings revision conflict")
var ErrTelegramProjectInvalid = errors.New("invalid telegram project settings")

type TelegramProjectView struct {
	Revision      int64                     `json:"revision"`
	BotMode       string                    `json:"bot_mode"`
	BotConfigured bool                      `json:"bot_configured"`
	Destinations  []TelegramDestinationView `json:"destinations"`
}

// TelegramDestinationFields is the read wire shape, without the input-only JSON decoder.
type TelegramDestinationFields TelegramDestinationInput

type TelegramDestinationView struct {
	TelegramDestinationFields
	Active bool `json:"active"`
}
type TelegramDestinationInput struct {
	ID               string `json:"id"`
	ChatID           string `json:"chat_id"`
	TopicID          string `json:"topic_id"`
	Locale           string `json:"locale"`
	InvoiceCreated   bool   `json:"invoice_created"`
	PaymentConfirmed bool   `json:"payment_confirmed"`
	SupportMessage   bool   `json:"support_message,omitempty"`
}
type TelegramProjectUpdate struct {
	Revision     *int64                     `json:"expected_revision"`
	BotMode      string                     `json:"bot_mode"`
	BotToken     *string                    `json:"bot_token,omitempty"`
	Destinations []TelegramDestinationInput `json:"destinations"`
}

// Decode the nested object strictly as well: Go's default decoding would
// accept conflicting duplicate route fields and client-supplied casing.
func (v *TelegramDestinationInput) UnmarshalJSON(raw []byte) error {
	type plain TelegramDestinationInput
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return ErrTelegramProjectInvalid
	}
	seen := map[string]bool{}
	for d.More() {
		k, e := d.Token()
		name, ok := k.(string)
		if e != nil || !ok || seen[name] {
			return ErrTelegramProjectInvalid
		}
		switch name {
		case "id", "chat_id", "topic_id", "locale", "invoice_created", "payment_confirmed", "support_message":
		default:
			return ErrTelegramProjectInvalid
		}
		seen[name] = true
		var val json.RawMessage
		if d.Decode(&val) != nil || bytes.Equal(val, []byte("null")) {
			return ErrTelegramProjectInvalid
		}
	}
	if tok, err = d.Token(); err != nil || tok != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return ErrTelegramProjectInvalid
	}
	return json.Unmarshal(raw, (*plain)(v))
}

var telegramTokenPattern = regexp.MustCompile(`^[1-9][0-9]{0,15}:[A-Za-z0-9_-]{20,128}$`)

func telegramProjectUpdateValid(in TelegramProjectUpdate) bool {
	if in.Revision == nil || *in.Revision < 0 || (in.BotMode != "global" && in.BotMode != "project") || in.Destinations == nil || len(in.Destinations) > 16 {
		return false
	}
	if in.BotToken == nil {
		return true
	}
	if in.BotMode != "project" || !telegramTokenPattern.MatchString(*in.BotToken) {
		return false
	}
	id, _, _ := strings.Cut(*in.BotToken, ":")
	n, e := strconv.ParseInt(id, 10, 64)
	return e == nil && n > 0 && n < 1<<52
}

// TelegramSettingsState is the optional stock startup result when no
// project-notification backend was mounted. Zero keeps existing optional
// compositions wholly absent. It is never supplied from an HTTP request.
type TelegramSettingsState string

const (
	TelegramSettingsDisabled    TelegramSettingsState = "disabled"
	TelegramSettingsUnavailable TelegramSettingsState = "unavailable"
)

func (s TelegramSettingsState) valid() bool {
	return s == TelegramSettingsDisabled || s == TelegramSettingsUnavailable
}

const (
	telegramSupportCapabilityHeader      = "X-Huetix-Telegram-Support"
	telegramVerificationCapabilityHeader = "X-Huetix-Telegram-Verification"
	telegramSettingsStateHeader          = "X-Huetix-Telegram-Settings-State"
	telegramProjectSettingsPath          = "/api/admin/projects/:project_id/telegram"
)

// Keep one settings GET on the ordinary route. For a non-mounted backend,
// the old 404 status remains, with only an owner-scoped, non-cacheable enum.
// There are no settings or Telegram reads and no write or verify routes here.
func (s *Service) mountTelegramProjectRead(r *gin.Engine) {
	if s.config.Telegram == nil && !s.config.TelegramSettingsState.valid() {
		return
	}
	chain := []gin.HandlerFunc{noStore}
	if s.config.Telegram != nil {
		chain = append(chain, s.RequireOwner, noQuery, s.currentTelegramProject)
	} else {
		chain = append(chain, s.telegramDormantSettingsRead())
	}
	r.GET(telegramProjectSettingsPath, chain...)
}

func (s *Service) telegramDormantSettingsRead() gin.HandlerFunc {
	state := s.config.TelegramSettingsState
	slots := make(chan struct{}, 2)
	return func(c *gin.Context) {
		defer c.Status(http.StatusNotFound)
		req, project := c.Request, c.Param("project_id")
		if s.generation != nil || !projectPattern.MatchString(project) || req.URL.EscapedPath() !=
			"/api/admin/projects/"+project+"/telegram" || req.URL.RawQuery != "" ||
			req.URL.ForceQuery || req.ContentLength != 0 || len(req.TransferEncoding) != 0 ||
			len(req.Header.Values("Authorization")) != 0 {
			return
		}
		if _, owner := s.session(req, true); !owner {
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 750*time.Millisecond)
		defer cancel()
		bound := req.WithContext(ctx)
		if s.AuthorizeOwner(bound, project) != nil || ctx.Err() != nil {
			return
		}
		if _, fresh := s.session(bound, true); fresh && ctx.Err() == nil {
			c.Header(telegramSettingsStateHeader, string(state))
		}
	}
}

func (s *Service) currentTelegramProject(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	v, e := s.config.Telegram.Read(c.Request.Context(), c.Param("project_id"), s.config.Username)
	if errors.Is(e, ErrNotFound) {
		missing(c)
		return
	}
	if e != nil {
		unavailable(c)
		return
	}
	// This read never contacts Telegram. Allow editing an existing
	// subscription even when the optional web store is offline.
	if available := s.config.Telegram.SupportAvailable; available != nil && available(c.Request.Context(), c.Param("project_id")) && c.Request.Context().Err() == nil {
		if _, live := s.session(c.Request, true); live {
			c.Header(telegramSupportCapabilityHeader, "available")
		}
	}
	// This only advertises the matching router’s verification endpoints.
	// It does not qualify a bot, destination, provider or send result.
	if s.config.Telegram.Verification != nil && c.Request.Context().Err() == nil {
		if _, live := s.session(c.Request, true); live {
			c.Header(telegramVerificationCapabilityHeader, "available")
		}
	}
	success(c, http.StatusOK, v)
}

func (s *Service) replaceTelegramProject(c *gin.Context) {
	var in TelegramProjectUpdate
	if !decode(c, &in) || !telegramProjectUpdateValid(in) {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	v, e := s.config.Telegram.Replace(c.Request.Context(), tx, c.Param("project_id"), in)
	switch {
	case errors.Is(e, ErrTelegramProjectInvalid):
		invalid(c)
	case errors.Is(e, ErrTelegramProjectConflict):
		failure(c, http.StatusConflict, "telegram_revision_conflict")
	case errors.Is(e, ErrNotFound):
		missing(c)
	case e != nil:
		unavailable(c)
	default:
		if s.commitSetupWrite(c, tx) {
			success(c, http.StatusOK, v)
		}
	}
}
