package delivery

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// No raw URL, body, remote status text or secret is carried in error messages.
var ErrDestination = errors.New("callback_destination_denied")

func destination(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "#?\\") {
		return nil, ErrDestination
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrDestination
	}
	host := u.Hostname()
	if len(host) > 253 || !strings.Contains(host, ".") || strings.HasSuffix(host, ".") {
		return nil, ErrDestination
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, ErrDestination
	}
	for _, p := range strings.Split(host, ".") {
		if len(p) < 1 || len(p) > 63 || p[0] == '-' || p[len(p)-1] == '-' {
			return nil, ErrDestination
		}
		for _, c := range p {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return nil, ErrDestination
			}
		}
	}
	if u.Host != host && u.Host != net.JoinHostPort(host, "443") {
		return nil, ErrDestination
	}
	return u, nil
}

// Reject all mixed unsafe DNS answers and dial only the checked numeric IP,
// retaining the original hostname for certificate verification. No proxy,
// redirect, credentials in URL, alternate port or second DNS lookup.
var deniedPrefixes = func() []netip.Prefix {
	ss := strings.Fields("0.0.0.0/8 100.64.0.0/10 168.63.129.16/32 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 240.0.0.0/4 2001::/23 2001:db8::/32 2002::/16 3fff::/20")
	r := make([]netip.Prefix, 0, len(ss))
	for _, s := range ss {
		r = append(r, netip.MustParsePrefix(s))
	}
	return r
}()
var global6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" || ip.Is4In6() || !ip.IsGlobalUnicast() || ip.IsPrivate() || (ip.Is6() && !global6.Contains(ip)) {
		return false
	}
	for _, p := range deniedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

type Result string

const (
	ACK              Result = "acked"
	Rejected         Result = "http_rejected"
	TransportFailure Result = "transport_error"
	PolicyFailure    Result = "destination_denied"
)

func post(ctx context.Context, m Message, t *http.Transport) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Destination, bytes.NewReader(m.Body))
	if err != nil {
		return PolicyFailure
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	c := http.Client{Transport: t, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return TransportFailure
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Rejected
	}
	return ACK
}

type HTTPS struct{}

func (HTTPS) Send(ctx context.Context, m Message) Result {
	u, err := destination(m.Destination)
	if err != nil || len(m.Body) == 0 || len(m.Body) > 4096 {
		return PolicyFailure
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil || len(ips) == 0 {
		return TransportFailure
	}
	pins, ok := checkedIPs(ips)
	if !ok {
		return PolicyFailure
	}
	authority := net.JoinHostPort(u.Hostname(), "443")
	dialer := &net.Dialer{}
	t := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16384,
		DialContext: pinnedDial(authority, pins, dialer.DialContext)}
	defer t.CloseIdleConnections()
	return post(ctx, m, t)
}

func checkedIPs(ips []netip.Addr) ([]netip.Addr, bool) {
	if len(ips) == 0 || len(ips) > 16 {
		return nil, false
	}
	pins := make([]netip.Addr, 0, len(ips))
	seen := make(map[netip.Addr]bool, len(ips))
	for _, ip := range ips {
		ip = ip.Unmap() // Go may return IPv4 A answers in mapped form.
		if !publicIP(ip) {
			return nil, false
		} // fail the entire mixed result
		if !seen[ip] {
			seen[ip] = true
			pins = append(pins, ip)
		}
	}
	return pins, true
}

type dialFn func(context.Context, string, string) (net.Conn, error)

// Try other prevalidated numeric endpoints only while establishing TCP, before
// TLS or an HTTP request. Once connected any failure goes to the durable queue.
func pinnedDial(authority string, pins []netip.Addr, dial dialFn) dialFn {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != authority || len(pins) == 0 {
			return nil, ErrDestination
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		deadline, _ := ctx.Deadline()
		for i, ip := range pins {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(pins)-i))
			family := "tcp6"
			if ip.Is4() {
				family = "tcp4"
			}
			c, err := dial(attempt, family, netip.AddrPortFrom(ip, 443).String())
			stop()
			if err == nil {
				return c, nil
			}
		}
		return nil, errors.New("callback_connect_failed")
	}
}
