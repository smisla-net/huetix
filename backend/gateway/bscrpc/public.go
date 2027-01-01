// Package bscrpc restricts connections to RPC URLs configured through Workspace.
package bscrpc

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const maxURLLength = 2048

var errPublicEndpoint = errors.New("public BSC RPC unavailable")

// ValidURL checks the syntax of a public HTTPS endpoint without resolving DNS.
func ValidURL(raw string) bool {
	_, ok := endpointHost(raw)
	return ok
}

func endpointHost(raw string) (string, bool) {
	if raw == "" || len(raw) > maxURLLength || strings.TrimSpace(raw) != raw ||
		strings.ContainsAny(raw, "#\\") || strings.IndexFunc(raw, func(c rune) bool { return c <= ' ' || c == 127 }) >= 0 {
		return "", false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	host := u.Hostname()
	if !publicHostname(host) || (u.Host != host && u.Host != net.JoinHostPort(host, "443")) {
		return "", false
	}
	return strings.ToLower(host), true
}

func publicHostname(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	labels := strings.Split(strings.ToLower(host), ".")
	for _, label := range labels {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	first := tld[0]
	if first < 'a' || first > 'z' {
		return false
	}
	switch tld {
	case "localhost", "local", "localdomain", "internal", "lan", "test", "invalid", "example", "onion":
		return false
	}
	return !strings.HasSuffix(strings.ToLower(host), ".home.arpa") && !strings.EqualFold(host, "home.arpa")
}

// IsGlobalUnicast also accepts some special-use and cloud-internal ranges.
// Keep those blocked, including IPv6 tunnel and translation destinations.
var specialUse = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, p := range specialUse {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

type dialFunc func(context.Context, string, string) (net.Conn, error)
type lookupFunc func(context.Context, string, string) ([]netip.Addr, error)

// DialContext binds an HTTP transport to one public HTTPS authority. Each new
// connection resolves the absolute hostname and dials only a checked IP. The
// transport still authenticates the hostname via TLS.
func DialContext(raw string) (func(context.Context, string, string) (net.Conn, error), error) {
	host, ok := endpointHost(raw)
	if !ok {
		return nil, errPublicEndpoint
	}
	dialer := &net.Dialer{}
	return publicDial(host, net.DefaultResolver.LookupNetIP, dialer.DialContext), nil
}

func publicDial(host string, resolve lookupFunc, dial dialFunc) dialFunc {
	authority := net.JoinHostPort(host, "443")
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || !strings.EqualFold(addr, authority) {
			return nil, errPublicEndpoint
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()

		ips, err := resolve(ctx, "ip", host+".")
		if err != nil || len(ips) == 0 || len(ips) > 16 {
			return nil, errPublicEndpoint
		}
		pins := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			pin := ip.Unmap()
			if !publicIP(pin) {
				return nil, errPublicEndpoint
			}
			pins = append(pins, pin)
		}

		deadline, _ := ctx.Deadline()
		for i, ip := range pins {
			if ctx.Err() != nil {
				break
			}
			attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(pins)-i))
			family := "tcp6"
			if ip.Is4() {
				family = "tcp4"
			}
			conn, err := dial(attempt, family, netip.AddrPortFrom(ip, 443).String())
			stop()
			if err == nil {
				return conn, nil
			}
		}
		return nil, errPublicEndpoint
	}
}
