package paymentcontract

import (
	"errors"
	"net/url"
	"testing"
)

func TestAdmitTrustedCheckoutOriginCanonicalHTTPS(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"https://checkout.merchant.example", "https://checkout.merchant.example"},
		{"https://Checkout.Merchant.Example/", "https://checkout.merchant.example"},
		{"https://pay.example:8443/", "https://pay.example:8443"},
		{"https://pay.example:443", "https://pay.example:443"},
		{"https://checkout2.example", "https://checkout2.example"},
		{"https://checkout2.example2", "https://checkout2.example2"},
		{"https://123.checkout.example", "https://123.checkout.example"},
		{"https://localhost.checkout.example", "https://localhost.checkout.example"},
		{"https://local.checkout.example", "https://local.checkout.example"},
		{"https://internal.checkout.example", "https://internal.checkout.example"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			origin, err := AdmitTrustedCheckoutOrigin(tc.raw)
			if err != nil || origin.Base() != tc.want {
				t.Fatalf("trusted origin: got %q %v, want %q", origin.Base(), err, tc.want)
			}
			id := "synthetic/one?x=#receipt"
			expected := tc.want + "/pay/checkout/" + url.PathEscape(id)
			if got := origin.CheckoutURL(id); got != expected {
				t.Fatalf("escaped checkout route: got %q, want %q", got, expected)
			}
			if got := origin.AdminNotifyURL(); got != tc.want+"/api/v1/pay/notify" {
				t.Fatalf("internal callback must use same fixed origin: %q", got)
			}
		})
	}
}

func TestAdmitTrustedCheckoutOriginRejectsUntrustedAndAmbiguous(t *testing.T) {
	for _, raw := range []string{
		"",
		" ",
		"http://checkout.example",
		"//checkout.example",
		"/pay/checkout/123",
		"javascript:alert(1)",
		"https://user:secret@checkout.example",
		"https://checkout.example/other/path",
		"https://checkout.example/%2Fother",
		"https://checkout.example?next=evil",
		"https://checkout.example#fragment",
		"https://checkout.example?",
		"https://checkout.example#",
		"https://checkout.example\\@attacker.example",
		"https://checkout.example\nhijacked",
		"https://checkout.example/\u0085",
		"https://checkout.example/\u009b",
		"https://checkout.example/\u202e",
		"https://checkout.example:0",
		"https://checkout.example:65536",
		"https://checkout.example:",
		"https://checkout.example:bad",
		"https://checkout..example",
		"https://-bad.example",
		"https://bad-.example",
		"https://bad_name.example",
		"https://checkout.example.",
		"https://localhost:443",
		"https://checkout.localhost",
		"https://checkout.LOCALHOST",
		"https://checkout.local",
		"https://checkout.internal",
		"https://checkout.home.arpa",
		"https://home.arpa",
		"https://127.0.0.1",
		"https://[::1]",
		"https://999.999.999.999",
		"https://0x7f.0.0.1",
		"https://0X7F.0X0.0X0.0X1",
		"https://0x7f.0.0x0.0x1",
		"https://0177.0.0.1",
		"https://127.1",
		"https://0x7f000001",
		"https://0x7f.0.0.1:443",
	} {
		t.Run(raw, func(t *testing.T) {
			origin, err := AdmitTrustedCheckoutOrigin(raw)
			if !errors.Is(err, ErrCheckoutOriginUnavailable) ||
				origin.Base() != "" || origin.CheckoutURL("synthetic") != "" ||
				origin.AdminNotifyURL() != "" {
				t.Fatalf("unsafe configured public origin was admitted")
			}
		})
	}
}

func TestTrustedCheckoutOriginZeroValueDoesNotProduceRelativeLink(t *testing.T) {
	var empty TrustedCheckoutOrigin
	if empty.Base() != "" || empty.CheckoutURL("synthetic") != "" ||
		empty.AdminNotifyURL() != "" {
		t.Fatal("an unadmitted origin must never generate a checkout or callback URL")
	}
	valid, err := AdmitTrustedCheckoutOrigin("https://checkout.example")
	if err != nil || valid.CheckoutURL("") != "" {
		t.Fatal("empty trade identity must not generate a shareable checkout link")
	}
}
