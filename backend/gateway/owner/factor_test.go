package owner

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestOwnerFactorRFC6238AndReplay(t *testing.T) {
	seed := []byte("12345678901234567890")
	now := time.Unix(59, 0)
	step, ok := factorStep(seed, "287082", now, -1)
	if !ok || step != 1 {
		t.Fatal("TOTP verification disagrees with RFC 6238")
	}
	if _, ok := factorStep(seed, "287082", now, step); ok {
		t.Fatal("accepted replay of a consumed TOTP step")
	}
}

func TestOwnerFactorMountedPostgres(t *testing.T) {
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("set HUETIX_SIMPLE_M0_TEST_DSN to an isolated PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("cannot open disposable PG")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ddl, _, _ := strings.Cut(FactorSchema, "GRANT")
	if _, err := db.Exec("CREATE SCHEMA IF NOT EXISTS huetix_coss;" + ddl); err != nil {
		t.Fatal("cannot prepare disposable owner factor schema")
	}
	username, err := randomID("factor-fixture-", 8)
	if err != nil {
		t.Fatal(err)
	}
	const bootstrap = "synthetic-owner-factor"
	const password = "replacement-password-v1"
	const rotated = "replacement-password-v2"
	pw, err := bcrypt.GenerateFromPassword([]byte(bootstrap), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Origin: testOrigin, Username: username, PasswordHash: string(pw),
		Sources: &NetworkSources{Key: bytes.Repeat([]byte{7}, 32)}}
	mount := func() *gin.Engine {
		svc, err := New(db, config)
		if err != nil {
			t.Fatal(err)
		}
		r := gin.New()
		svc.Mount(r)
		return r
	}
	type browser struct {
		router    *gin.Engine
		session   *http.Cookie
		challenge *http.Cookie
		csrf      string
	}
	call := func(b *browser, method, path string, body gin.H, want int, wantError string) map[string]any {
		t.Helper()
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, testOrigin+path, bytes.NewReader(wire))
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Huetix-CSRF", b.csrf)
		for _, cookie := range []*http.Cookie{b.session, b.challenge} {
			if cookie != nil {
				req.AddCookie(cookie)
			}
		}
		res := httptest.NewRecorder()
		b.router.ServeHTTP(res, req)
		var result ownerTestResponse
		if json.Unmarshal(res.Body.Bytes(), &result) != nil || res.Code != want || result.Error.Code != wantError ||
			res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status=%d code=%s, want %d %s", method, path, res.Code, result.Error.Code, want, wantError)
		}
		for _, cookie := range res.Result().Cookies() {
			if !cookie.HttpOnly || !cookie.Secure || cookie.Path != "/" || cookie.SameSite != http.SameSiteStrictMode {
				t.Fatal("owner cookie lost its protections")
			}
			switch cookie.Name {
			case sessionCookie:
				b.session = cookie
				if cookie.MaxAge < 0 {
					b.session = nil
				}
			case factorCookie:
				b.challenge = cookie
				if cookie.MaxAge < 0 {
					b.challenge = nil
				}
			}
		}
		if csrf, ok := result.Data["csrf_token"].(string); ok {
			b.csrf = csrf
		}
		return result.Data
	}
	login := "/api/auth/login"
	info := "/api/auth/info"
	settings := "/api/admin/workspace/factor"
	ownerSetup := "/api/admin/workspace/setup-owner"
	credentials := gin.H{"username": username, "password": password}
	initial := gin.H{"username": username, "password": bootstrap}
	a := &browser{router: mount()}
	b := &browser{router: mount()}
	call(a, http.MethodPost, login, initial, 200, "")
	call(b, http.MethodPost, login, initial, 200, "")
	if got := call(a, http.MethodGet, ownerSetup, nil, 200, ""); got["configured"] != false || got["factor_enabled"] != false {
		t.Fatal("unexpected initial owner setup")
	}
	call(a, http.MethodPost, ownerSetup, gin.H{"current_password": bootstrap, "new_password": password}, 200, "")
	call(b, http.MethodGet, info, nil, 403, "auth.session_expired")
	call(a, http.MethodPost, login, initial, 403, "auth.invalid_credentials")
	call(a, http.MethodPost, login, credentials, 200, "")
	setup := call(a, http.MethodPost, settings+"/setup", gin.H{"password": password}, 200, "")
	seed, err := factorBase32.DecodeString(setup["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	step := time.Now().Unix() / 30
	active := call(a, http.MethodPost, settings+"/enable", gin.H{"ticket": setup["ticket"], "code": factorValue(seed, step)}, 200, "")
	codes := active["recovery_codes"].([]any)
	var sealed []byte
	if err := db.QueryRow("SELECT secret FROM huetix_coss.owner_factor WHERE username=$1", username).Scan(&sealed); err != nil ||
		len(sealed) <= len(seed) || bytes.Contains(sealed, seed) {
		t.Fatal("owner factor should be persisted as ciphertext")
	}
	call(b, http.MethodGet, info, nil, 403, "auth.session_expired")
	c := &browser{router: mount()}
	call(c, http.MethodPost, login, gin.H{"factor_code": codes[0]}, 403, "auth.factor_expired")
	call(c, http.MethodPost, login, credentials, 403, "auth.factor_required")
	if c.session != nil || c.challenge == nil {
		t.Fatal("password-only attempt acquired a session or lacked a challenge")
	}
	call(c, http.MethodGet, info, nil, 403, "auth.session_expired")
	call(c, http.MethodPost, login, gin.H{"factor_code": factorValue(seed, step)}, 403, "auth.factor_invalid")
	call(c, http.MethodPost, login, gin.H{"factor_code": factorValue(seed, time.Now().Unix()/30+1)}, 200, "")
	call(c, http.MethodGet, info, nil, 200, "")
	d := &browser{router: mount()}
	call(d, http.MethodPost, login, credentials, 403, "auth.factor_required")
	call(d, http.MethodPost, login, gin.H{"factor_code": codes[0]}, 200, "")
	e := &browser{router: d.router}
	call(e, http.MethodPost, login, credentials, 403, "auth.factor_required")
	call(e, http.MethodPost, login, gin.H{"factor_code": codes[0]}, 403, "auth.factor_invalid")
	call(d, http.MethodPost, ownerSetup, gin.H{"current_password": password, "new_password": bootstrap, "code": codes[1]}, 400, "auth.password_reused")
	call(d, http.MethodPost, ownerSetup, gin.H{"current_password": password, "new_password": rotated}, 403, "auth.factor_invalid")
	call(d, http.MethodPost, ownerSetup, gin.H{"current_password": password, "new_password": rotated, "code": codes[1]}, 200, "")
	call(e, http.MethodPost, login, gin.H{"factor_code": codes[2]}, 403, "auth.factor_expired")
	call(c, http.MethodGet, info, nil, 403, "auth.session_expired")
	f := &browser{router: mount()}
	call(f, http.MethodPost, login, credentials, 403, "auth.invalid_credentials")
	call(f, http.MethodPost, login, initial, 403, "auth.invalid_credentials")
	newCredentials := gin.H{"username": username, "password": rotated}
	call(f, http.MethodPost, login, newCredentials, 403, "auth.factor_required")
	call(f, http.MethodPost, login, gin.H{"factor_code": codes[1]}, 403, "auth.factor_invalid")
	call(f, http.MethodPost, login, gin.H{"factor_code": codes[2]}, 200, "")
	call(f, http.MethodPost, settings+"/disable", gin.H{"password": rotated, "code": codes[3]}, 200, "")
	call(f, http.MethodPost, login, newCredentials, 200, "")
}
