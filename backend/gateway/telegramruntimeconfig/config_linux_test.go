package telegramruntimeconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
	"golang.org/x/sys/unix"
)

const (
	fixtureToken = "987654:abcdefghijklmnopqrstuvwxyz"
	projectID    = "prj_0123456789abcdef0123456789abcdef"
)

func fixture(t *testing.T, dir, name string, data []byte, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatal("write fixture failed")
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal("chmod fixture failed")
	}
	return p
}

func invalid(t *testing.T, cfg Config) {
	t.Helper()
	out, err := Load(cfg)
	if !errors.Is(err, ErrConfig) || err.Error() != "project Telegram runtime credentials unavailable" ||
		out.Enabled || out.SharedBot != (telegramsettings.Bot{}) || !reflect.DeepEqual(out.SharedToken, telegramdelivery.Token{}) {
		t.Fatal("invalid configuration did not fail closed/redact")
	}
}

func TestLoadIndependentVaultAndOptionalSharedBot(t *testing.T) {
	d := t.TempDir()
	key := fixture(t, d, "vault", bytes.Repeat([]byte{0xA5}, 32), 0400)
	c := Config{Enabled: true, VaultKeyPath: key}
	out, err := Load(c)
	if err != nil || !out.Enabled || out.SharedBot != (telegramsettings.Bot{}) {
		t.Fatal("vault-only configuration should work")
	}
	b, sealed, err := out.Vault.Seal(projectID, 2, []byte(fixtureToken))
	if err != nil {
		t.Fatal("vault refused valid project credential")
	}
	plain, err := out.Vault.Open(projectID, b, sealed)
	if err != nil || !bytes.Equal(plain, []byte(fixtureToken)) {
		t.Fatal("vault round-trip failed")
	}
	clear(plain)
	c.SharedBotTokenPath = fixture(t, d, "bot", []byte(fixtureToken+"\n"), 0600)
	c.SharedBotGeneration = 23
	out, err = Load(c)
	wantToken, _ := telegramdelivery.NewToken(fixtureToken)
	if err != nil || !out.Enabled || out.SharedBot != (telegramsettings.Bot{Mode: telegramsettings.Global, ID: 987654, Generation: 23}) ||
		!reflect.DeepEqual(out.SharedToken, wantToken) {
		t.Fatal("shared nominal bot binding incorrect")
	}
	j, err := json.Marshal(out)
	if err != nil || string(j) != `{"enabled":true}` {
		t.Fatal("loaded credentials serialized unrelated data")
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		if strings.Contains(fmt.Sprintf(format, out), fixtureToken) {
			t.Fatal("loaded credentials formatted bearer")
		}
	}
}

func TestMalformedCredentialOrGenerationFailsAtomically(t *testing.T) {
	d := t.TempDir()
	key := fixture(t, d, "vault", bytes.Repeat([]byte{0xCC}, 32), 0600)
	for _, s := range []string{
		fixtureToken + "\n12345678\n", fixtureToken + "\n\n", " " + fixtureToken,
		fixtureToken + "\r\n", fixtureToken + " ", "https://example.invalid/bot" + fixtureToken,
		"0" + fixtureToken, "4503599627370496:abcdefghijklmnopqrstuvwxyz",
		"10:" + strings.Repeat("a", 600), "", "\n",
	} {
		bad := fixture(t, d, "bad", []byte(s), 0600)
		invalid(t, Config{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: bad, SharedBotGeneration: 1})
	}
	good := fixture(t, d, "good", []byte(fixtureToken), 0600)
	if _, err := Load(Config{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: good, SharedBotGeneration: 1}); err != nil {
		t.Fatal("token-only file without LF was rejected")
	}
	for _, c := range []Config{
		{Enabled: true, VaultKeyPath: key, SharedBotGeneration: 1},
		{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: good},
		{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: good, SharedBotGeneration: -1},
		{Enabled: true, VaultKeyPath: "vault"},
	} {
		invalid(t, c)
	}
	for _, size := range []int{0, 31, 33, 64, 4096} {
		wrong := fixture(t, d, fmt.Sprintf("wrong-%d", size), bytes.Repeat([]byte("x"), size), 0400)
		invalid(t, Config{Enabled: true, VaultKeyPath: wrong, SharedBotTokenPath: good, SharedBotGeneration: 1})
	}
}

func TestRejectLeafSymlinkFIFOHardlinkAndInsecureMode(t *testing.T) {
	d := t.TempDir()
	key := fixture(t, d, "key", bytes.Repeat([]byte{0xE7}, 32), 0600)
	sl := filepath.Join(d, "symlink")
	fifo := filepath.Join(d, "fifo")
	if err := os.Symlink(key, sl); err != nil {
		t.Fatal("could not create symlink fixture")
	}
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal("could not create FIFO fixture")
	}
	for _, p := range []string{sl, fifo, d, filepath.Join(d, "missing")} {
		invalid(t, Config{Enabled: true, VaultKeyPath: p})
		invalid(t, Config{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: p, SharedBotGeneration: 1})
	}
	for _, mode := range []uint32{0440, 0644, 0700, 0000, 04600, 02600, 01600} {
		if err := unix.Chmod(key, mode); err != nil {
			t.Fatal("could not change fixture mode")
		}
		invalid(t, Config{Enabled: true, VaultKeyPath: key})
	}
	if err := unix.Chmod(key, 0600); err != nil {
		t.Fatal("could not restore private mode")
	}
	if err := os.Link(key, filepath.Join(d, "hardlink")); err != nil {
		t.Fatal("could not create hard link fixture")
	}
	invalid(t, Config{Enabled: true, VaultKeyPath: key})
	if private(unix.Stat_t{Uid: uint32(os.Geteuid()) ^ 1, Mode: unix.S_IFREG | 0600, Size: 32, Nlink: 1}, 32) {
		t.Fatal("foreign owner accepted")
	}
}

func TestDistinctVaultKeyAndSharedBotAreRequired(t *testing.T) {
	d := t.TempDir()
	// A syntactically valid token can be exactly 32 bytes; it is still not a key.
	token32 := []byte("1234567890:" + strings.Repeat("x", 21))
	key := fixture(t, d, "key", token32, 0600)
	same := fixture(t, d, "same", append(bytes.Clone(token32), '\n'), 0600)
	invalid(t, Config{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: key, SharedBotGeneration: 1})
	invalid(t, Config{Enabled: true, VaultKeyPath: key, SharedBotTokenPath: same, SharedBotGeneration: 1})
}

func TestVaultRejectsAdminCredentialShapeEvenWhenExactly32Bytes(t *testing.T) {
	d := t.TempDir()
	for i, raw := range []string{
		"1234567890:" + strings.Repeat("x", 21),
		"42:" + strings.Repeat("x", 20) + "\n1234567\n",
	} {
		if len(raw) != 32 {
			t.Fatal("invalid fixture length")
		}
		key := fixture(t, d, fmt.Sprintf("key-%d", i), []byte(raw), 0600)
		invalid(t, Config{Enabled: true, VaultKeyPath: key})
	}
}
