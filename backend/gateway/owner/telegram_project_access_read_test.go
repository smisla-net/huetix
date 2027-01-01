package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestTelegramProjectAccessReadOnlyMount(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture-only"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	db := &sql.DB{}
	const origin = "https://owner.example.test"
	s, err := New(db, Config{Origin: origin, Username: "fixture-owner", PasswordHash: string(hash)})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	if err := s.MountTelegramProjectAccessRead(router, nil); err == nil || len(router.Routes()) != 0 {
		t.Fatal("an absent selection opened a route")
	}
	forbiddenStock := func(context.Context, *sql.Tx) error {
		t.Error("route registration or an unauthenticated request touched SQL")
		return errors.New("fixture")
	}
	read := &TelegramProjectAccessReadAdmission{db: &sql.DB{}, ownerOrigin: origin, stock: forbiddenStock}
	if err := s.MountTelegramProjectAccessRead(router, read); err == nil || len(router.Routes()) != 0 {
		t.Fatal("a foreign pool opened a route")
	}
	read.db = db
	if err := s.MountTelegramProjectAccessRead(router, read); err != nil {
		t.Fatal(err)
	}
	routes := router.Routes()
	if len(routes) != 1 || routes[0].Method != http.MethodGet || routes[0].Path != telegramProjectAccessReadPath {
		t.Fatal("Telegram grant settings exposed something beyond the read GET")
	}
	req := httptest.NewRequest(http.MethodGet, origin+"/api/admin/projects/prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/telegram-access", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden || response.Header().Get("Cache-Control") != "no-store" ||
		strings.Contains(response.Body.String(), "grants") {
		t.Fatal("unauthenticated request was not refused without a grant projection")
	}
}

func TestTelegramProjectAccessReadDoesNotConflateMissingAndUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		key  string
	}{
		{"foreign or missing", ErrNotFound, http.StatusNotFound, "project_not_found"},
		{"catalog or ACL lost", errTelegramProjectAccessUnavailable, http.StatusServiceUnavailable, "telegram_project_access_unavailable"},
		{"session revoked", ErrUnauthorized, http.StatusForbidden, "auth.session_expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.GET("/fixture", noStore, func(c *gin.Context) {
				respondTelegramProjectAccess(c, telegramProjectAccessView{
					ProjectID: "must-not-leak",
					Grants:    []telegramProjectAccessGrant{{TelegramUserID: "10101"}},
				}, tc.err)
			})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/fixture", nil))
			if response.Code != tc.code || response.Header().Get("Cache-Control") != "no-store" ||
				!strings.Contains(response.Body.String(), tc.key) ||
				strings.Contains(response.Body.String(), "must-not-leak") || strings.Contains(response.Body.String(), "10101") {
				t.Fatal("unexpected status or partial grant projection")
			}
		})
	}
}
