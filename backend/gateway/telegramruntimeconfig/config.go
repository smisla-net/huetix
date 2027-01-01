// Package telegramruntimeconfig loads explicitly enabled project Telegram
// credentials. It never selects a destination or inherits the operator alert
// channel.
package telegramruntimeconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

// ErrConfig intentionally omits all paths, secret bytes and underlying errors.
var ErrConfig = errors.New("project Telegram runtime credentials unavailable")

// Config has only paths, never bearer/key bytes. A disabled configuration
// ignores all credential fields without probing the file system.
type Config struct {
	Enabled             bool   `json:"enabled"`
	VaultKeyPath        string `json:"-"`
	SharedBotTokenPath  string `json:"-"`
	SharedBotGeneration int64  `json:"-"`
}

func (Config) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, "[redacted Telegram runtime config]")
}

// Loaded contains a vault for project bots and, only when configured, a
// nominal identity and opaque token for the shared bot. Syntax doesn't prove
// bot ownership or a reachable chat; destinations are independently verified.
type Loaded struct {
	Enabled     bool                   `json:"enabled"`
	Vault       telegramsettings.Vault `json:"-"`
	SharedBot   telegramsettings.Bot   `json:"-"`
	SharedToken telegramdelivery.Token `json:"-"`
}

func (Loaded) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, "[redacted Telegram runtime credentials]")
}

type fileID struct{ dev, ino uint64 }

// A raw 32-byte key normally cannot be confused with a Telegram credential,
// but a short token (or token + recipient) can happen to be exactly 32 bytes.
// Match the shape directly on bytes to avoid making a string copy of the key.
var vaultBearer = regexp.MustCompile(`^[1-9][0-9]*:[A-Za-z0-9_-]{20,}$`)

func looksLikeTelegramCredential(key []byte) bool {
	first, _, _ := bytes.Cut(key, []byte{'\n'})
	return vaultBearer.Match(bytes.TrimSuffix(first, []byte{'\r'}))
}

func secretPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

const (
	vaultKeyBytes = 32
	// 16-digit bot ID, colon, 128-character bearer and one optional final LF.
	maxTokenFile = 16 + 1 + 128 + 1
)

// Load checks credentials without issuing network calls. Startup/configuration
// fails closed on an invalid enabled configuration and returns no partial data.
func Load(c Config) (Loaded, error) {
	if !c.Enabled {
		return Loaded{}, nil
	}
	hasShared := c.SharedBotTokenPath != ""
	if !secretPath(c.VaultKeyPath) ||
		(hasShared && (!secretPath(c.SharedBotTokenPath) || c.SharedBotGeneration <= 0)) ||
		(!hasShared && c.SharedBotGeneration != 0) {
		return Loaded{}, ErrConfig
	}
	key, kid, ok := readPrivate(c.VaultKeyPath, vaultKeyBytes)
	if !ok {
		return Loaded{}, ErrConfig
	}
	defer clear(key)
	if looksLikeTelegramCredential(key) {
		return Loaded{}, ErrConfig
	}
	vault, err := telegramsettings.NewVault(key)
	if err != nil {
		return Loaded{}, ErrConfig
	}
	out := Loaded{Enabled: true, Vault: vault}
	if !hasShared {
		return out, nil
	}
	raw, tid, ok := readPrivate(c.SharedBotTokenPath, maxTokenFile)
	if !ok {
		return Loaded{}, ErrConfig
	}
	defer clear(raw)
	bearer := bytes.TrimSuffix(raw, []byte("\n"))
	if kid == tid || bytes.Equal(key, bearer) {
		return Loaded{}, ErrConfig
	}
	token, err := telegramdelivery.NewToken(string(bearer))
	if err != nil {
		return Loaded{}, ErrConfig
	}
	// NewToken validated the full syntax and its positive canonical numeric ID.
	prefix, _, _ := bytes.Cut(bearer, []byte(":"))
	id, err := strconv.ParseInt(string(prefix), 10, 64)
	if err != nil || id <= 0 || id >= 1<<52 {
		return Loaded{}, ErrConfig
	}
	out.SharedBot = telegramsettings.Bot{Mode: telegramsettings.Global, ID: id, Generation: c.SharedBotGeneration}
	out.SharedToken = token
	return out, nil
}
