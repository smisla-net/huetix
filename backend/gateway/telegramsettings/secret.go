package telegramsettings

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"strconv"
)

var ErrSecret = errors.New("project Telegram credential unavailable")

// Vault uses a separately provisioned, 32-byte encryption key, never the global
// bot token or webhook signing key. Keep ciphertext+generation in server-only
// storage; do not return it in owner API responses. Only project bot mode uses
// this vault. Global bot resolution is a separate operator-managed secret.
type Vault struct{ aead func() cipher.AEAD }

func (Vault) String() string   { return "[redacted vault]" }
func (Vault) GoString() string { return "[redacted vault]" }

func NewVault(key []byte) (Vault, error) {
	if len(key) != 32 {
		return Vault{}, ErrSecret
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return Vault{}, ErrSecret
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return Vault{}, ErrSecret
	}
	return Vault{func() cipher.AEAD { return aead }}, nil
}

func tokenID(token []byte) (int64, bool) {
	if len(token) < 22 || len(token) > 145 {
		return 0, false
	}
	id, body, ok := bytes.Cut(token, []byte{':'})
	if !ok || len(id) == 0 || len(id) > 16 || id[0] < '1' || id[0] > '9' || len(body) < 20 || len(body) > 128 {
		return 0, false
	}
	for _, v := range id[1:] {
		if v < '0' || v > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(string(id), 10, 64)
	if err != nil || !validBotID(n) {
		return 0, false
	}
	for _, v := range body {
		if !(v >= 'a' && v <= 'z' || v >= 'A' && v <= 'Z' || v >= '0' && v <= '9' || v == '_' || v == '-') {
			return 0, false
		}
	}
	return n, true
}

func aad(projectID string, b Bot) []byte {
	prefix := []byte("huetix/telegram/project-bot/v1\x00" + projectID + "\x00")
	prefix = binary.BigEndian.AppendUint64(prefix, uint64(b.ID))
	return binary.BigEndian.AppendUint64(prefix, uint64(b.Generation))
}

// Seal accepts a write-only token, validating its nominal numeric identity.
// Syntax alone does not verify that the bot exists or owns any chat. The caller
// owns token bytes and must not log them. Fresh nonce on every call.
func (v Vault) Seal(projectID string, generation int64, token []byte) (Bot, []byte, error) {
	id, ok := tokenID(token)
	if v.aead == nil || !ok || !projectPattern.MatchString(projectID) || generation <= 0 {
		return Bot{}, nil, ErrSecret
	}
	b := Bot{Project, id, generation}
	return b, v.aead().Seal(nil, nil, token, aad(projectID, b)), nil
}

// Open is for the scoped sender only. The caller owns the returned bytes and
// must clear them when finished; never serialize them or place them in a URL
// error/log. Wrong tenant, generation, bot ID, key or tampering all fail closed.
func (v Vault) Open(projectID string, b Bot, sealed []byte) ([]byte, error) {
	if v.aead == nil || !projectPattern.MatchString(projectID) || !b.valid() || b.Mode != Project {
		return nil, ErrSecret
	}
	a := v.aead()
	if !validCiphertextSize(sealed) {
		return nil, ErrSecret
	}
	token, err := a.Open(nil, nil, sealed, aad(projectID, b))
	if err != nil {
		return nil, ErrSecret
	}
	if id, ok := tokenID(token); !ok || id != b.ID {
		clear(token)
		return nil, ErrSecret
	}
	return token, nil
}

// SealedCredential is write-only binding material produced by SealForStore.
// Its contents are never serialized or displayed; it is not a read DTO.
type SealedCredential struct{ scope func() credentialBytes }
type credentialBytes struct {
	projectID string
	bot       Bot
	data      []byte
}

func (SealedCredential) String() string               { return "[redacted project credential]" }
func (SealedCredential) GoString() string             { return "[redacted project credential]" }
func (SealedCredential) MarshalJSON() ([]byte, error) { return []byte("null"), nil }
func (s *SealedCredential) validFor(projectID string, b Bot) bool {
	if s == nil || s.scope == nil {
		return false
	}
	d := s.scope()
	return d.projectID == projectID && d.bot == b && validCiphertextSize(d.data)
}

func (v Vault) SealForStore(projectID string, generation int64, token []byte) (Bot, *SealedCredential, error) {
	b, data, err := v.Seal(projectID, generation, token)
	if err != nil {
		return Bot{}, nil, err
	}
	return b, &SealedCredential{func() credentialBytes { return credentialBytes{projectID, b, data} }}, nil
}
func validCiphertextSize(sealed []byte) bool { return len(sealed) >= 50 && len(sealed) <= 173 }

func validBotID(id int64) bool { return id > 0 && id < 1<<52 }
