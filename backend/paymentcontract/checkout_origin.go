package paymentcontract

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// ErrCheckoutOriginUnavailable is intentionally generic: never return a
// configured host, proxy header, database error or other URL input to buyers.
var ErrCheckoutOriginUnavailable = errors.New("trusted checkout origin unavailable")

// TrustedCheckoutOrigin is an admitted, server-configured public HTTPS origin.
// The unexported field prevents handlers from constructing one from r.Host.
type TrustedCheckoutOrigin struct {
	base string
}

func (o TrustedCheckoutOrigin) Base() string {
	return o.base
}

func (o TrustedCheckoutOrigin) CheckoutURL(tradeID string) string {
	if o.base == "" || tradeID == "" {
		return ""
	}
	return o.base + "/pay/checkout/" + url.PathEscape(tradeID)
}

func (o TrustedCheckoutOrigin) AdminNotifyURL() string {
	if o.base == "" {
		return ""
	}
	return o.base + "/api/v1/pay/notify"
}

// AdmitTrustedCheckoutOrigin accepts only an explicit HTTPS origin controlled
// by server configuration, never an incoming Host or proxy header. This unit
// deliberately has no implicit local HTTP exception.
func AdmitTrustedCheckoutOrigin(raw string) (TrustedCheckoutOrigin, error) {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\?#") {
		return TrustedCheckoutOrigin{}, ErrCheckoutOriginUnavailable
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return TrustedCheckoutOrigin{}, ErrCheckoutOriginUnavailable
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Opaque != "" ||
		parsed.User != nil || parsed.Host == "" || parsed.RawPath != "" ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" ||
		parsed.ForceQuery || parsed.Fragment != "" || parsed.RawFragment != "" {
		return TrustedCheckoutOrigin{}, ErrCheckoutOriginUnavailable
	}
	host := parsed.Hostname()
	if !validTrustedCheckoutHost(host) {
		return TrustedCheckoutOrigin{}, ErrCheckoutOriginUnavailable
	}
	if strings.Contains(parsed.Host, ":") && parsed.Port() == "" {
		return TrustedCheckoutOrigin{}, ErrCheckoutOriginUnavailable
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return TrustedCheckoutOrigin{}, ErrCheckoutOriginUnavailable
		}
	}
	return TrustedCheckoutOrigin{base: "https://" + strings.ToLower(parsed.Host)}, nil
}

func validTrustedCheckoutHost(host string) bool {
	if len(host) == 0 || len(host) > 253 || net.ParseIP(host) != nil ||
		!strings.Contains(host, ".") || legacyNumericIPAlias(host) ||
		reservedLocalCheckoutHost(host) {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
				c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// legacyNumericIPAlias rejects old decimal/octal/hex spellings of IPv4
// addresses (for example 0x7f.0.0.1), which some libc resolvers treat as
// loopback even though net.ParseIP rejects them. This is syntax-only;
// DNS resolution would introduce network dependence and rebinding races.
func legacyNumericIPAlias(host string) bool {
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return false
		}
		hex := strings.HasPrefix(label, "0x") || strings.HasPrefix(label, "0X")
		if hex {
			label = label[2:]
		}
		if label == "" {
			return false
		}
		for _, ch := range label {
			if ch >= '0' && ch <= '9' {
				continue
			}
			if hex && (ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F') {
				continue
			}
			return false
		}
	}
	return true
}

// reservedLocalCheckoutHost rejects special-use local authority names.
// A public checkout URL or signed Admin callback must not target loopback,
// mDNS, private-use or home-network namespaces even when HTTPS is configured.
// This is not a replacement for outbound resolution/egress safeguards.
func reservedLocalCheckoutHost(host string) bool {
	host = strings.ToLower(host)
	for _, suffix := range []string{"localhost", "local", "internal", "home.arpa"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}
