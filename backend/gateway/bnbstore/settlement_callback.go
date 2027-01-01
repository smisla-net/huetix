package bnbstore

import (
	"math/big"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
)

var nativeDNSLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func qualifiedNativeCallback(dst, key string) bool {
	if dst == "" || len(dst) > 2048 || strings.TrimSpace(dst) != dst || strings.ContainsAny(dst, "#?\\") ||
		len(key) < 16 || len(key) > 256 {
		return false
	}
	for i := range len(key) {
		if key[i] < '!' || key[i] > '~' {
			return false
		}
	}
	u, err := url.ParseRequestURI(dst)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	if u.Host != host || len(host) > 253 || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	switch labels[len(labels)-1] {
	case "localhost", "local", "internal", "invalid", "test":
		return false
	}
	for _, l := range labels {
		if !nativeDNSLabel.MatchString(l) {
			return false
		}
	}
	return true
}

// Freeze only when a new event earns the effect. Delivery uses the saved
// signed bytes unchanged. No counterfeit token contract is included.
func freezeNativeCallback(ob nativeObservation, o nativePayable, id string) ([]byte, error) {
	usd, usdOK := positiveNativeDecimal(o.usd, 32, 2)
	if !usdOK || usd.Cmp(big.NewRat(1, 100)) < 0 || !validWei(ob.raw) || !validRecipient(ob.recipient) ||
		!validHex(ob.txHash, 64) || id != nativeEventID(ob.txHash) || o.version < 1 ||
		!callbackIdentifier(o.trade) || strings.ContainsAny(o.trade, "&=") || !callbackIdentifier(o.external) ||
		!qualifiedNativeCallback(o.destination, o.secret) {
		return nil, ErrInvalid
	}
	raw, _ := new(big.Int).SetString(ob.raw, 10)
	q, r := new(big.Int).QuoRem(raw, big.NewInt(NativeQuantumWei), new(big.Int))
	if r.Sign() != 0 {
		return nil, ErrInvalid
	}
	b, err := paidwire.BSCBNB(paidwire.Payment{
		TradeID: o.trade, OrderID: o.external, USD: o.usd, Actual: displayQuanta(q),
		Recipient: ob.recipient, TxID: ob.txHash,
	}, ob.raw, id, []byte(o.secret))
	if err != nil {
		return nil, ErrInvalid
	}
	return b, nil
}

func callbackIdentifier(s string) bool {
	return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}
