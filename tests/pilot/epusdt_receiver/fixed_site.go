package epusdtreceiver

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode"
)

var errInstallFixed = errors.New("isolated fixed receiver database refused")

// FixedSite is local test endpoint configuration. SigningMaterial belongs to
// this receiver's own synthetic key version; never obtain it from a callback.
type FixedSite struct {
	ID, KeyVersion, SigningMaterial string
}

func (FixedSite) String() string   { return "<fixed receiver site: redacted>" }
func (FixedSite) GoString() string { return "<fixed receiver site: redacted>" }

func fixedSiteValid(site FixedSite) bool {
	return fixedID(site.ID) && fixedID(site.KeyVersion) &&
		len(site.SigningMaterial) <= 4096 && strings.TrimSpace(site.SigningMaterial) != ""
}

func fixedID(s string) bool {
	return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, func(r rune) bool { return r == '&' || r == '=' || r == '\ufffd' || unicode.IsControl(r) }) == -1
}

func fixedTransactionHash(s string) ([32]byte, bool) {
	var out [32]byte
	if len(s) != 66 || s[:2] != "0x" || s != strings.ToLower(s) {
		return out, false
	}
	_, err := hex.Decode(out[:], []byte(s[2:]))
	return out, err == nil && out != ([32]byte{})
}
