package owner

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
)

func TestOwnerDiagnosticLookup(t *testing.T) {
	const origin = "https://owner.example.org"
	s := &Service{host: "owner.example.org", config: Config{Origin: origin, Username: "owner", Sources: &NetworkSources{}}, sessions: authsession.New()}
	token, err := s.sessions.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	const id = "123456789abcdeff123456789abcdeff"
	router := gin.New()
	s.mountFactors(router.Group("/api/admin/workspace", noStore, s.RequireOwner, noQuery))
	s.ObserveHTTPFailure(id, 503, 128*time.Millisecond)
	at := s.failures.items[0].At
	call := func(day, csrf string, status int, expected string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":%q,"day":%q}`, id, day)
		req := httptest.NewRequest(http.MethodPost, origin+"/api/admin/workspace/diagnostics", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Huetix-CSRF", csrf)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		value := w.Body.String()
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(value, expected) || strings.Contains(value, id) || strings.Contains(value, token) {
			t.Fatalf("unexpected diagnostic response, status %d", w.Code)
		}
	}
	day := at.Format(time.DateOnly)
	call(day, "", 403, "")
	call(day, s.csrf(token), 200, `"status":503,"elapsed_ms":128`)
	call(at.AddDate(0, 0, -1).Format(time.DateOnly), s.csrf(token), 200, `"result":null`)
	for i := range len(s.failures.items) {
		s.ObserveHTTPFailure(fmt.Sprintf("%032x", i), 500, time.Second)
	}
	call(day, s.csrf(token), 200, `"result":null`)
}
