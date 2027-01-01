package owner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
)

func TestOwnerSessionsOnlyEndSelectedLivePeers(t *testing.T) {
	const origin = "https://owner.example.org"
	s := &Service{host: "owner.example.org", config: Config{Origin: origin, Username: "owner", Sources: &NetworkSources{}}, sessions: authsession.New()}
	mint := func(name string) string {
		token, err := s.sessions.Mint(name)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	current, peer, unrelated := mint("owner"), mint("owner"), mint("other")
	stale, err := s.sessions.MintAtOwnerGeneration("owner", 2)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	s.mountFactors(router.Group("/api/admin/workspace", noStore, s.RequireOwner, noQuery))
	call := func(token, csrf, body string, status int) []authsession.OwnerActivity {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, origin+"/api/admin/workspace/sessions", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Huetix-CSRF", csrf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Android Chrome/120")
		req.Header.Set("X-Forwarded-For", "198.51.100.22")
		req.RemoteAddr = "192.0.2.5:1234"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d want %d (no-store)", w.Code, status)
		}
		if status != 200 {
			return nil
		}
		if strings.Contains(w.Body.String(), peer) || strings.Contains(w.Body.String(), current) {
			t.Fatal("bearer disclosed")
		}
		var response struct {
			Data struct{ Sessions []authsession.OwnerActivity }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data.Sessions
	}
	call(current, "", "", 403)
	call(peer, s.csrf(peer), "", 200)
	rows := call(current, s.csrf(current), "", 200)
	if len(rows) != 2 || !rows[0].Current || rows[1].Current || rows[1].Peer != "192.0.2.5" || rows[1].Device != "Android · Chrome" || !rows[1].Mobile {
		t.Fatal("wrong owner, activity or device")
	}
	ref := rows[1].ID
	end := `{"end":["` + ref + `"]}`
	call(current, "", end, 403)
	call(current, s.csrf(current), `{"end":["current"]}`, 409)
	call(peer, s.csrf(peer), end, 409)
	call(current, s.csrf(current), `{"end":["`+ref+`","`+ref+`"]}`, 409)
	call(current, s.csrf(current), `{"end":["`+ref+`","`+strings.Repeat("0", 64)+`"]}`, 409)
	call(peer, s.csrf(peer), "", 200)
	newPeer := mint("owner")
	if rows = call(current, s.csrf(current), end, 200); len(rows) != 2 || !rows[0].Current {
		t.Fatal("racing login ended")
	}
	call(peer, s.csrf(peer), "", 403)
	call(current, s.csrf(current), end, 409)
	call(newPeer, s.csrf(newPeer), "", 200)
	if _, why := s.sessions.Lookup(unrelated); why != "valid_token" {
		t.Fatal("other account touched")
	}
	if _, _, why := s.sessions.LookupOwnerGeneration(stale); why != "valid_token" {
		t.Fatal("different generation touched")
	}
}
