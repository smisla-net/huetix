package telegramdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrCredentialCheckUnavailable reports an inconclusive getMe check. It never
// wraps HTTP errors, which can contain a credential-bearing request URL.
var ErrCredentialCheckUnavailable = errors.New("telegram_bot_credential_check_unavailable")

const (
	credentialCheckTimeout = 5 * time.Second
	maxCredentialReply     = 16 << 10
)

// ValidateCredential checks the exact supplied token, not a destination or
// command permission. On success it returns only the authenticated bot ID.
// Callers must use this result only for that token; it is not a save receipt.
func (t *Transport) ValidateCredential(ctx context.Context, token Token) (int64, error) {
	if !token.matches(token.id) || token.id <= 0 || token.id >= 1<<52 {
		return 0, ErrCredential
	}
	if t == nil || t.client == nil || ctx == nil || ctx.Err() != nil {
		return 0, ErrCredentialCheckUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, credentialCheckTimeout)
	defer cancel()

	// Telegram accepts POST for getMe. A non-replayable body and no retry
	// loop avoid retrying an uncertain attempt on a reused connection.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token.raw+"/getMe", strings.NewReader("{}"))
	if err != nil {
		return 0, ErrCredentialCheckUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.GetBody = nil
	res, err := t.client.Do(req)
	if err != nil {
		return 0, ErrCredentialCheckUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusUnauthorized {
		return 0, ErrCredentialCheckUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxCredentialReply+1))
	if err != nil || len(raw) > maxCredentialReply {
		return 0, ErrCredentialCheckUnavailable
	}
	id, err := matchCredentialReply(raw, res.StatusCode, token.id)
	if ctx.Err() != nil {
		return 0, ErrCredentialCheckUnavailable
	}
	return id, err
}

func matchCredentialReply(raw []byte, status int, nominalID int64) (int64, error) {
	var envelope struct {
		OK        *bool           `json:"ok"`
		ErrorCode json.RawMessage `json:"error_code"`
		Result    json.RawMessage `json:"result"`
	}
	if !uniqueObject(raw) || json.Unmarshal(raw, &envelope) != nil || envelope.OK == nil {
		return 0, ErrCredentialCheckUnavailable
	}
	if status == http.StatusUnauthorized && !*envelope.OK && len(envelope.Result) == 0 && string(envelope.ErrorCode) == "401" {
		return 0, ErrCredential
	}
	if status != http.StatusOK || !*envelope.OK || len(envelope.ErrorCode) != 0 {
		return 0, ErrCredentialCheckUnavailable
	}
	var bot struct {
		IsBot *bool `json:"is_bot"`
		ID    int64 `json:"id"`
	}
	if json.Unmarshal(envelope.Result, &bot) != nil || bot.IsBot == nil || !*bot.IsBot || bot.ID <= 0 || bot.ID >= 1<<52 {
		return 0, ErrCredentialCheckUnavailable
	}
	if bot.ID != nominalID {
		return 0, ErrCredential
	}
	return bot.ID, nil
}
