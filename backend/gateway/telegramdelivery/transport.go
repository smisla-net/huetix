package telegramdelivery

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"
)

var botToken = regexp.MustCompile("^([1-9][0-9]{0,15}):[A-Za-z0-9_-]{20,128}$")

// Token is deliberately opaque even under common formatting and JSON.
// Never persist its bearer or use a credential-bearing URL in diagnostics.
type Token struct {
	raw string
	id  int64
}

func (Token) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "[REDACTED]") }
func NewToken(raw string) (Token, error) {
	parts := botToken.FindStringSubmatch(raw)
	if len(parts) != 2 {
		return Token{}, ErrCredential
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id >= 1<<52 {
		return Token{}, ErrCredential
	}
	return Token{raw: raw, id: id}, nil
}
func (t Token) matches(id int64) bool { return t.raw != "" && id == t.id }

const deliveryHTTPBudget = 8 * time.Second

type Transport struct{ client *http.Client }

func NewTransport() *Transport {
	// No outbound endpoint override, proxy inheritance, redirects, auth retry,
	// cookie jar, cross-origin credential propagation, or expansion of remote errors.
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: 4 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second, IdleConnTimeout: 60 * time.Second, MaxIdleConnsPerHost: 2, MaxConnsPerHost: 4}
	return &Transport{client: &http.Client{Transport: tr, Timeout: deliveryHTTPBudget, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func challengeOK(code string) bool {
	if len(code) == 32 {
		b, err := hex.DecodeString(code)
		return err == nil && hex.EncodeToString(b) == code
	}
	if len(code) != 22 {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(code)
	return err == nil && len(b) == 16 && base64.RawURLEncoding.EncodeToString(b) == code
}

// Test is for an explicitly initiated route proof, never an event or a credit.
// The only dynamic text is the high-entropy, short-lived verification code.
func (t *Transport) test(ctx context.Context, r Route, token Token, code string) Outcome {
	if !validRoute(r) || !token.matches(r.BotID) || !challengeOK(code) {
		return Outcome{State: Failed, Code: "binding_invalid"}
	}
	const en = "🔎 Huetix · Verify Telegram destination\n\nEnter this code in the project’s Telegram notification settings to confirm this destination."
	const ru = "🔎 Huetix · Проверка получателя в Telegram\n\nВведите код в настройках уведомлений проекта, чтобы подтвердить этого получателя."
	const zh = "🔎 Huetix · 验证 Telegram 接收位置\n\n请在项目的 Telegram 通知设置中输入此验证码。"
	text := map[string]string{"ru": ru, "en": en, "zh-CN": zh}[r.Locale]
	return t.send(ctx, r, token, text+"\n\n"+code)
}

func (t *Transport) send(ctx context.Context, r Route, token Token, plain string) Outcome {
	return t.sendAdmitted(ctx, r, token, plain, nil, nil)
}

func (t *Transport) sendAdmitted(ctx context.Context, r Route, token Token, plain string, admit func() bool, observeFinal func(int) bool) Outcome {
	return t.postAdmitted(ctx, r, token, plain, 0, admit, observeFinal)
}

func (t *Transport) postAdmitted(ctx context.Context, r Route, token Token, plain string, editID int64, admit func() bool, observeFinal func(int) bool) Outcome {
	if t == nil || t.client == nil || !token.matches(r.BotID) || editID < 0 {
		return Outcome{State: Failed, Code: "binding_invalid"}
	}
	payload := struct {
		Chat      int64  `json:"chat_id"`
		Thread    int64  `json:"message_thread_id,omitempty"`
		Text      string `json:"text"`
		MessageID int64  `json:"message_id,omitempty"`
	}{r.ChatID, r.ThreadID, plain, editID}
	method := "/sendMessage"
	if editID > 0 {
		method = "/editMessageText"
		// editMessageText addresses an existing message, not a topic.
		// Its acknowledgement must still match the exact original topic.
		payload.Thread = 0
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Outcome{State: Failed, Code: "event_invalid"}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.telegram.org/bot"+token.raw+method, bytes.NewReader(body))
	if err != nil {
		return Outcome{State: Failed, Code: "binding_invalid"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.GetBody = nil
	// This is the delivery application's POST admission boundary. A stopped
	// job must not become a new Client.Do merely because it already leased
	// the row or a watcher has yet to run.
	if admit != nil && !admit() {
		return Outcome{State: Unknown, Code: "ack_unknown"}
	}
	res, err := t.client.Do(req)
	if err != nil {
		return Outcome{State: Unknown, Code: "ack_unknown"}
	}
	defer res.Body.Close()
	unknown := func() Outcome {
		if res.StatusCode == 429 {
			return Outcome{State: Unknown, Code: "rate_limit_unknown"}
		}
		return Outcome{State: Unknown, Code: "ack_unknown"}
	}
	// Client.Do has returned the final response headers for this exact
	// request. A trace peek, an interim 1xx, or a partially read header
	// block never reaches this admission check.
	if observeFinal != nil && !observeFinal(res.StatusCode) {
		return unknown()
	}
	const max = 32 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil || len(raw) > max {
		return unknown()
	}
	var a struct {
		OK        *bool `json:"ok"`
		ErrorCode int   `json:"error_code"`
		Params    struct {
			RetryAfter int64 `json:"retry_after"`
			Migration  int64 `json:"migrate_to_chat_id"`
		} `json:"parameters"`
		Result *struct {
			MessageID int64           `json:"message_id"`
			Text      string          `json:"text"`
			Thread    json.RawMessage `json:"message_thread_id"`
			Chat      struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
		} `json:"result"`
	}
	if !uniqueObject(raw) || json.Unmarshal(raw, &a) != nil || a.OK == nil {
		return unknown()
	}
	if *a.OK {
		if res.StatusCode == 429 {
			return unknown()
		}
		if res.StatusCode == 200 && a.ErrorCode == 0 && a.Result != nil && a.Result.MessageID > 0 && (editID == 0 || a.Result.MessageID == editID) && a.Result.Chat.ID == r.ChatID && a.Result.Text == plain &&
			((r.ChatID > 0 && a.Result.Chat.Type == "private") || (r.ChatID < 0 && (a.Result.Chat.Type == "supergroup" || a.Result.Chat.Type == "group" || a.Result.Chat.Type == "channel"))) &&
			((len(a.Result.Thread) == 0 && r.ThreadID == 0) || (r.ThreadID > 0 && string(a.Result.Thread) == strconv.FormatInt(r.ThreadID, 10))) {
			return Outcome{State: Delivered, Code: "telegram_ack", MessageID: a.Result.MessageID}
		}
		return Outcome{State: Unknown, Code: "ack_mismatch"}
	}
	if res.StatusCode != a.ErrorCode || a.Result != nil {
		return unknown()
	}
	if a.Params.Migration != 0 {
		if res.StatusCode == 429 {
			return unknown()
		}
		return Outcome{State: Failed, Code: "destination_changed"}
	}
	switch res.StatusCode {
	case 429:
		// Do not clamp a longer provider pause down and retry early. No worker sleeps.
		if a.Params.RetryAfter < 1 || a.Params.RetryAfter > 86400 {
			return Outcome{State: Failed, Code: "rate_limit_unusable"}
		}
		return Outcome{State: Retry, Code: "rate_limited", RetryAfter: time.Duration(a.Params.RetryAfter) * time.Second}
	case 400, 401, 403, 404:
		return Outcome{State: Failed, Code: "telegram_rejected"}
	}
	return unknown()
}

// JSON's permissive object handling would accept duplicate/case-folded proof
// fields (e.g. two chat IDs); Telegram replies use lowercase ASCII field names.
func uniqueObject(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func(int) bool
	walk = func(depth int) bool {
		if depth > 32 {
			return false
		}
		t, e := d.Token()
		if e != nil {
			return false
		}
		switch t {
		case json.Delim('{'):
			keys := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				ks, ok := k.(string)
				if e != nil || !ok || ks == "" || keys[ks] {
					return false
				}
				for _, c := range ks {
					if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
						return false
					}
				}
				keys[ks] = true
				if !walk(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return end == json.Delim('}') && e == nil
		case json.Delim('['):
			for d.More() {
				if !walk(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return end == json.Delim(']') && e == nil
		default:
			return true
		}
	}
	return walk(0)
}
