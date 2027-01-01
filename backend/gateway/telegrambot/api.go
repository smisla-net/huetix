// Package telegrambot owns the optional installation command receiver.
// Merchant notices and on-call alerts keep their own destinations and credentials.
package telegrambot

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalid      = errors.New("invalid bot configuration")
	ErrConflict     = errors.New("bot state changed")
	ErrUnavailable  = errors.New("bot unavailable")
	ErrForeign      = errors.New("webhook already registered")
	ErrApproval     = errors.New("preview required")
	ErrUnauthorized = errors.New("owner session ended")
)

const maxUpdate = 65536

type callError struct{ status, retry int }

func (*callError) Error() string { return "bot API request failed" }

type api struct{ client *http.Client }

func newAPI() api {
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: 3 * time.Second,
		ResponseHeaderTimeout: 7 * time.Second, MaxConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}
	return api{client: &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// No endpoint overrides, proxy credentials, remote error text or URL-bearing
// network errors leave the transport. A successful HTTP status is insufficient.
func (a api) call(ctx context.Context, token, method string, body any, result any) error {
	switch method {
	case "getMe", "getWebhookInfo", "deleteWebhook", "setWebhook", "getUpdates", "setMyCommands", "sendMessage", "sendRichMessage", "deleteMessage", "editMessageText", "answerCallbackQuery", "answerInlineQuery":
	default:
		return ErrInvalid
	}
	b, err := json.Marshal(body)
	if err != nil {
		return ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/"+method, bytes.NewReader(b))
	if err != nil {
		return ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer resp.Body.Close()
	var out struct {
		OK         bool            `json:"ok"`
		Code       int             `json:"error_code"`
		Result     json.RawMessage `json:"result"`
		Parameters struct {
			Retry int `json:"retry_after"`
		} `json:"parameters"`
	}
	limit := int64(96 << 10)
	if method == "getUpdates" {
		limit = 1 << 20
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	valid := err == nil && int64(len(data)) <= limit && uniqueJSON(data) && json.Unmarshal(data, &out) == nil
	if resp.StatusCode == 429 {
		var exact struct {
			OK *bool `json:"ok"`
		}
		if valid && json.Unmarshal(data, &exact) == nil && exact.OK != nil && !*exact.OK && out.Code == 429 && len(out.Result) == 0 {
			return &callError{429, out.Parameters.Retry}
		}
		return &callError{status: 429}
	}
	if !valid {
		return ErrUnavailable
	}
	if resp.StatusCode != http.StatusOK || !out.OK {
		if out.Code == 429 || out.Code == 401 && resp.StatusCode != 401 {
			return ErrUnavailable
		}
		if out.Code == 0 {
			out.Code = resp.StatusCode
		}
		return &callError{out.Code, out.Parameters.Retry}
	}
	if len(out.Result) == 0 || bytes.Equal(out.Result, []byte("null")) {
		return ErrUnavailable
	}
	if result != nil && json.Unmarshal(out.Result, result) != nil {
		return ErrUnavailable
	}
	return nil
}

// Reject duplicate fields at any depth before routing an untrusted update.
func uniqueJSON(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var read func(int) bool
	read = func(depth int) bool {
		if depth > 32 {
			return false
		}
		t, e := d.Token()
		if e != nil {
			return false
		}
		switch t {
		case json.Delim('{'):
			names := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				s, ok := k.(string)
				if e != nil || !ok || names[s] || !read(depth+1) {
					return false
				}
				names[s] = true
			}
		case json.Delim('['):
			for d.More() {
				if !read(depth + 1) {
					return false
				}
			}
		default:
			return true
		}
		_, e = d.Token()
		return e == nil
	}
	if !read(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

type tgUser struct {
	ID     int64  `json:"id"`
	IsBot  bool   `json:"is_bot"`
	Name   string `json:"username"`
	Inline bool   `json:"supports_inline_queries"`
}

func (a api) identity(ctx context.Context, token string, id int64) (tgUser, error) {
	var u tgUser
	if err := a.call(ctx, token, "getMe", struct{}{}, &u); err != nil {
		return u, err
	}
	if !u.IsBot || id != u.ID || !username.MatchString(u.Name) {
		return tgUser{}, ErrInvalid
	}
	return u, nil
}
func (a api) hook(ctx context.Context, t string) (string, error) {
	var info struct {
		URL *string `json:"url"`
	}
	if err := a.call(ctx, t, "getWebhookInfo", struct{}{}, &info); err != nil {
		return "", err
	}
	if info.URL == nil {
		return "", ErrUnavailable
	}
	return *info.URL, nil
}
func (a api) yes(ctx context.Context, t, method string, data any) error {
	var yes bool
	if err := a.call(ctx, t, method, data, &yes); err != nil {
		return err
	}
	if !yes {
		return ErrUnavailable
	}
	return nil
}
func (a api) commands(ctx context.Context, t string) error {
	type command struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	menus := []struct {
		language string
		commands []command
	}{
		{"", []command{
			{"start", "🏠 Open Huetix"}, {"projects", "🏪 Choose a project"}, {"orders", "🧾 Recent orders"},
			{"search", "🔎 Search"}, {"metrics", "📊 Statistics"}, {"last", "🕘 Last link"},
			{"id", "👤 My Telegram ID"}, {"help", "💡 Help"}, {"language", "🌐 Language"},
		}},
		{"ru", []command{
			{"start", "🏠 Открыть Huetix"}, {"projects", "🏪 Выбрать проект"}, {"orders", "🧾 Последние заказы"},
			{"search", "🔎 Поиск"}, {"metrics", "📊 Статистика"}, {"last", "🕘 Последняя ссылка"},
			{"id", "👤 Мой Telegram ID"}, {"help", "💡 Помощь"}, {"language", "🌐 Язык"},
		}},
		{"zh", []command{
			{"start", "🏠 打开 Huetix"}, {"projects", "🏪 选择项目"}, {"orders", "🧾 最近订单"},
			{"search", "🔎 搜索"}, {"metrics", "📊 统计"}, {"last", "🕘 最近的链接"},
			{"id", "👤 我的 Telegram ID"}, {"help", "💡 帮助"}, {"language", "🌐 语言"},
		}},
	}
	for _, menu := range menus {
		args := map[string]any{"scope": map[string]string{"type": "all_private_chats"}, "commands": menu.commands}
		if menu.language != "" {
			args["language_code"] = menu.language
		}
		if err := a.yes(ctx, t, "setMyCommands", args); err != nil {
			return err
		}
	}
	return nil
}
func idText(id int64) string { return strconv.FormatInt(id, 10) }
