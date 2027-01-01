package owner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
	"github.com/smisla-net/huetix/backend/gateway/publicreleases"
)

func TestOwnerPublicReleasesAuthorizationAndDisabledFeed(t *testing.T) {
	auth := &Service{config: Config{Origin: updateTestOrigin, Username: "owner"}, host: "owner-update.example.test", sessions: authsession.New()}
	ownerToken, err := auth.sessions.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	otherToken, err := auth.sessions.Mint("staff")
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	var feed *publicreleases.Feed
	auth.MountPublicReleases(r, feed)
	get, refresh := ownerPublicReleasesPath, ownerPublicReleasesPath+"/refresh"
	for _, tc := range []struct {
		name, method, origin, path, token, body string
		csrf                                    bool
		want                                    int
	}{
		{"cached", http.MethodGet, updateTestOrigin, get, ownerToken, "", true, 200},
		{"refresh disabled", http.MethodPost, updateTestOrigin, refresh, ownerToken, "", true, 200},
		{"anonymous", http.MethodGet, updateTestOrigin, get, "", "", false, 403},
		{"role", http.MethodPost, updateTestOrigin, refresh, otherToken, "", true, 403},
		{"missing csrf", http.MethodPost, updateTestOrigin, refresh, ownerToken, "", false, 403},
		{"missing origin", http.MethodPost, "", refresh, ownerToken, "", true, 403},
		{"wrong origin", http.MethodPost, "https://pay.example.test", refresh, ownerToken, "", true, 403},
		{"query", http.MethodPost, updateTestOrigin, refresh + "?mode=off", ownerToken, "", true, 400},
		{"bare query", http.MethodGet, updateTestOrigin, get + "?", ownerToken, "", true, 400},
		{"body", http.MethodPost, updateTestOrigin, refresh, ownerToken, "{}", true, 400},
		{"read refresh", http.MethodGet, updateTestOrigin, refresh, ownerToken, "", true, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, updateTestOrigin+tc.path, strings.NewReader(tc.body))
			if tc.method == http.MethodPost && tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.token != "" {
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tc.token})
			}
			if tc.csrf {
				req.Header.Set("X-Huetix-CSRF", auth.csrf(tc.token))
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
			if tc.want == 200 {
				var wire struct {
					Code int                     `json:"code"`
					Data publicreleases.Snapshot `json:"data"`
				}
				if w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &wire) != nil ||
					wire.Code != 200 || wire.Data.State != "disabled" || wire.Data.SyncedAt != 0 || wire.Data.Releases == nil || len(wire.Data.Releases) != 0 {
					t.Fatalf("unexpected disabled feed response: %s", w.Body.String())
				}
			}
		})
	}
}
