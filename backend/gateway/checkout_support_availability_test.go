package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestCheckoutSupportAvailabilityDoesNotAdvertiseAcrossIngress(t *testing.T) {
	const target = "/pay/checkout/Abc123Abc123Abc123/support/availability"
	web := &checkoutSupportHTTP{
		buyerHost:        "buyer.example.test",
		buyerOrigin:      "https://buyer.example.test",
		availabilitySlot: make(chan struct{}, 1),
	}
	// Saturate the independent availability lane. A mounted probe must remain
	// dark without making any order or support database call.
	web.availabilitySlot <- struct{}{}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Request = web.withAdmittedIngress(c.Request) })
	web.mount(router)
	for _, tt := range []struct {
		name, host, path, site, origin string
	}{
		{"busy", web.buyerHost, target, "same-origin", ""},
		{"wrong-host", "owner.example.test", target, "same-origin", ""},
		{"wrong-site", web.buyerHost, target, "same-site", ""},
		{"wrong-origin", web.buyerHost, target, "same-origin", "https://owner.example.test"},
		{"query", web.buyerHost, target + "?untrusted=1", "same-origin", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodHead, tt.path, nil)
			req.Host = tt.host
			req.Header.Set("Sec-Fetch-Site", tt.site)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 ||
				rec.Header().Get("Cache-Control") != "no-store" ||
				rec.Header().Get("Set-Cookie") != "" ||
				rec.Header().Get("X-Huetix-Checkout-Support") != "" ||
				rec.Header().Get("X-Huetix-Checkout-Support-Lifecycle") != "" {
				t.Fatal("ineligible requests must stay indistinguishable")
			}
		})
	}

	off := gin.New()
	var disabled *checkoutSupportHTTP
	disabled.mount(off)
	req := httptest.NewRequest(http.MethodHead, target, nil)
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || rec.Header().Get("X-Huetix-Checkout-Support") != "" {
		t.Fatal("default startup should not mount checkout support")
	}
}

func TestCheckoutSupportAvailableDialectWire(t *testing.T) {
	for _, mode := range []struct {
		lifecycle bool
		dialect   string
	}{{false, ""}, {true, "v3"}} {
		w := httptest.NewRecorder()
		writeCheckoutSupportAvailable(w, mode.lifecycle)
		if w.Code != http.StatusNoContent || w.Body.Len() != 0 ||
			w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("Set-Cookie") != "" ||
			w.Header().Get("X-Huetix-Checkout-Support") != "web-v1" ||
			w.Header().Get("X-Huetix-Checkout-Support-Lifecycle") != mode.dialect {
			t.Fatal("availability dialect must only be a no-store advisory")
		}
	}
}
