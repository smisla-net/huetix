package owner

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const factorSeedSize = 20
const factorValidity = 5 * time.Minute
const recoveryCodeCount = 10

var factorBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)
var errFactorDenied = errors.New("owner factor denied")

func factorCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("owner factor requires a 32-byte installation key")
	}
	// Derive an independent key from the installation key, which is shared
	// with encrypted network settings.
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("Huetix owner factor key v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealFactor(aead cipher.AEAD, plain []byte, purpose string) ([]byte, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plain, []byte(purpose)), nil
}

func openFactor(aead cipher.AEAD, sealed []byte, purpose string) ([]byte, error) {
	size := aead.NonceSize()
	if len(sealed) < size+aead.Overhead() {
		return nil, errFactorDenied
	}
	return aead.Open(nil, sealed[:size], sealed[size:], []byte(purpose))
}

func factorValue(seed []byte, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, seed)
	mac.Write(counter[:])
	value := mac.Sum(nil)
	offset := value[len(value)-1] & 15
	code := binary.BigEndian.Uint32(value[offset:]) & 0x7fffffff
	return fmt.Sprintf("%06d", code%1_000_000)
}

func factorStep(seed []byte, code string, now time.Time, last int64) (int64, bool) {
	if len(seed) != factorSeedSize || len(code) != 6 {
		return 0, false
	}
	step := now.Unix() / 30
	for current := step + 1; current >= step-1; current-- {
		if current > last && subtle.ConstantTimeCompare([]byte(code), []byte(factorValue(seed, current))) == 1 {
			return current, true
		}
	}
	return 0, false
}

func recoveryDigest(code string) string {
	code = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	raw, err := factorBase32.DecodeString(code)
	if err != nil || len(raw) != 12 || factorBase32.EncodeToString(raw) != code {
		return ""
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func newRecoveryCodes() ([]string, []string, error) {
	codes := make([]string, recoveryCodeCount)
	digests := make([]string, recoveryCodeCount)
	for i := range codes {
		var raw [12]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, nil, err
		}
		code := factorBase32.EncodeToString(raw[:])
		codes[i] = code[:5] + "-" + code[5:10] + "-" + code[10:15] + "-" + code[15:]
		digests[i] = recoveryDigest(code)
	}
	return codes, digests, nil
}
