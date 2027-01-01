package bscrpc

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
)

func TestValidURL(t *testing.T) {
	for _, raw := range []string{
		"https://rpc.example.org/token",
		"https://Rpc.Example.org:443/path%2Ftoken?key=secret",
	} {
		if !ValidURL(raw) {
			t.Errorf("expected public HTTPS URL to pass syntax check")
		}
	}
	for _, raw := range []string{
		"",
		"http://rpc.example.org",
		"https://127.0.0.1/",
		"https://[::1]/",
		"https://gateway/",
		"https://rpc.svc.internal/",
		"https://router.home.arpa/",
		"https://rpc.example.org:444/",
		"https://rpc.example.org:/",
		"https://rpc.example.org./",
		"https://user:token@rpc.example.org/",
		"https://rpc.example.org/#fragment",
		"https://rpc.example.org/token path",
		"https://rpc.example.org/" + strings.Repeat("a", maxURLLength),
	} {
		if ValidURL(raw) {
			t.Error("unexpected acceptance of invalid RPC URL")
		}
	}
}

func TestPublicDialRechecksDNSAndDialsOnlyNumericAddresses(t *testing.T) {
	resolutions := 0
	dials := 0
	ctx := context.Background()
	connect := publicDial("rpc.example.org", func(_ context.Context, network, name string) ([]netip.Addr, error) {
		resolutions++
		if network != "ip" || name != "rpc.example.org." {
			t.Fatal("expected an absolute DNS lookup for the configured hostname")
		}
		result := []netip.Addr{netip.MustParseAddr("::ffff:8.8.8.8")}
		if resolutions == 2 {
			result = append(result, netip.MustParseAddr("::ffff:10.0.0.2"))
		}
		return result, nil
	}, func(_ context.Context, network, addr string) (net.Conn, error) {
		dials++
		if network != "tcp4" || addr != "8.8.8.8:443" {
			t.Fatal("expected a numeric, validated IPv4 dial")
		}
		client, server := net.Pipe()
		t.Cleanup(func() { client.Close(); server.Close() })
		return client, nil
	})
	if conn, err := connect(ctx, "tcp", "RPC.example.org:443"); err != nil || conn == nil {
		t.Fatal("valid address should connect")
	}
	if conn, err := connect(ctx, "tcp", "rpc.example.org:443"); err == nil || conn != nil {
		t.Fatal("mixed private DNS answer must fail before any dial")
	}
	for _, addr := range []string{"rpc.example.org:8080", "other.example.org:443"} {
		if conn, err := connect(ctx, "tcp", addr); err == nil || conn != nil {
			t.Fatal("unexpected authority must fail before DNS lookup")
		}
	}
	if resolutions != 2 || dials != 1 {
		t.Fatalf("got %d DNS lookups and %d dials, want 2 and 1", resolutions, dials)
	}
}

func TestPublicIPDeniesSpecialUseRanges(t *testing.T) {
	for _, raw := range []string{
		"0.0.0.0", "10.0.0.1", "100.64.0.3", "127.0.0.1", "168.63.129.16",
		"169.254.169.254", "192.0.2.1", "198.18.0.5", "224.0.0.3", "255.255.255.255",
		"::1", "fc00::1", "fe80::1%eth0", "2001:db8::1", "2002::1", "64:ff9b::a00:2",
	} {
		if publicIP(netip.MustParseAddr(raw)) {
			t.Errorf("accepted special-use address %s", raw)
		}
	}
	if !publicIP(netip.MustParseAddr("2606:4700:4700::1111")) {
		t.Error("rejected public IPv6")
	}
}
