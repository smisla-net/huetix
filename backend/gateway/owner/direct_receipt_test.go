package owner

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestDirectReceiptUsesCheckoutOriginForExistingAndNewOrders(t *testing.T) {
	const buyer = "https://pay.example.org"
	const admin = "https://admin.example.org"
	const id = "prj_00000000000000000000000000000001"
	s := &Service{config: Config{Origin: admin, CheckoutOrigin: buyer, Sources: &NetworkSources{}}}
	engine := gin.New()
	s.Mount(engine)
	for _, prefix := range []string{"/api/portal/direct/", "/api/coss/direct/"} {
		for _, tc := range []struct {
			origin, suffix string
			want           int
		}{
			{buyer, id, http.StatusOK}, {admin, id, http.StatusNotFound},
			{buyer, "invalid", http.StatusNotFound}, {buyer, id + "?test", http.StatusBadRequest},
		} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.origin+prefix+tc.suffix, strings.NewReader("{}"))
			engine.ServeHTTP(w, req)
			if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s%s: got HTTP %d, cache %q", tc.origin, prefix, tc.suffix, w.Code, w.Header().Get("Cache-Control"))
			}
		}
	}
}
