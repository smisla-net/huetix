package orderhttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func TestMerchantConnectionConfirmsOnlyExpectedActiveReadProject(t *testing.T) {
	grants := map[string]string{token('a'): projectA, token('b'): projectB, token('r'): projectA}
	reads := 0
	h := &Handler{config: Config{CheckoutOrigin: checkoutOrigin, MerchantReadProject: func(_ context.Context, key string) (string, error) {
		reads++
		if project, ok := grants[key]; ok {
			return project, nil
		}
		return "", owner.ErrUnauthorized
	}}}
	// Ordinary merchant routing; none of the order/writer dependencies are
	// installed. The positive proof must work without touching them.
	e := gin.New()
	e.RedirectTrailingSlash = false
	h.MountMerchant(e)

	get := func(t *testing.T, origin, key, body string, expected ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, origin+merchantConnectionPath, strings.NewReader(body))
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		for _, p := range expected {
			r.Header.Add(merchantExpectedProjectHeader, p)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Vary") != "" {
			t.Fatal("unexpected connection-proof cache contract")
		}
		return w
	}

	for _, pair := range []struct{ key, project string }{
		{token('a'), projectA}, {token('b'), projectB}, {token('r'), projectA},
	} {
		before := reads
		w := get(t, checkoutOrigin, pair.key, "", pair.project)
		if w.Code != http.StatusOK || w.Body.String() != `{"same_project":true}` || reads != before+1 {
			t.Fatal("correct active project read was not confirmed exactly once")
		}
	}
	delete(grants, token('r'))
	for _, tc := range []struct {
		name, origin, key, body string
		expected                []string
		reads                   int
	}{
		{"A expects B", checkoutOrigin, token('a'), "", []string{projectB}, 1},
		{"B expects A", checkoutOrigin, token('b'), "", []string{projectA}, 1},
		{"revoked after success", checkoutOrigin, token('r'), "", []string{projectA}, 1},
		{"unknown or no read scope", checkoutOrigin, token('c'), "", []string{projectA}, 1},
		{"unknown expected project", checkoutOrigin, token('a'), "", []string{"prj_00000000000000000000000000000000"}, 1},
		{"wrong origin", ownerOrigin, token('a'), "", []string{projectA}, 0},
		{"ambiguous assertion", checkoutOrigin, token('a'), "", []string{projectA, projectA}, 0},
		{"invalid assertion", checkoutOrigin, token('a'), "", []string{"other-project"}, 0},
		{"unexpected body", checkoutOrigin, token('a'), "ignored", []string{projectA}, 0},
		{"invalid bearer", checkoutOrigin, "invalid", "", []string{projectA}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reads
			w := get(t, tc.origin, tc.key, tc.body, tc.expected...)
			if w.Code != http.StatusNotFound || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" || reads != before+tc.reads {
				t.Fatal("connection refusal leaked a result or used the wrong read path")
			}
		})
	}
}
