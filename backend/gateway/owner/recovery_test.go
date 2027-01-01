package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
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

func TestOwnerRecoveryMountedPostgres(t *testing.T) {
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("set HUETIX_SIMPLE_M0_TEST_DSN to a disposable PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open disposable PostgreSQL")
	}
	defer db.Close()
	ddl, _, _ := strings.Cut(FactorSchema, "GRANT")
	if _, err := db.Exec("CREATE SCHEMA IF NOT EXISTS huetix_coss;" + ddl); err != nil {
		t.Fatal("create owner recovery schema")
	}
	username, err := randomID("owner-recovery-fixture-", 8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Error("open recovery cleanup connection")
			return
		}
		defer cleanup.Close()
		if _, err := cleanup.Exec("DELETE FROM huetix_coss.owner_factor WHERE username=$1", username); err != nil {
			t.Error("remove recovery fixture")
		}
	})
	const installPassword = "synthetic-docker-password"
	const initialPassword = "synthetic-first-owner-password"
	const restoredPassword = "synthetic-restored-owner-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(installPassword), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{31}, 32)
	svc, err := New(db, Config{Origin: testOrigin, Username: username, PasswordHash: string(hash), Sources: &NetworkSources{Key: key}})
	if err != nil {
		t.Fatal(err)
	}
	g := gin.New()
	svc.Mount(g)
	var cookie *http.Cookie
	var challenge *http.Cookie
	var csrf string
	call := func(method, path, origin string, body gin.H, want int) map[string]any {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, testOrigin+path, bytes.NewReader(payload))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		if challenge != nil {
			req.AddCookie(challenge)
		}
		out := httptest.NewRecorder()
		g.ServeHTTP(out, req)
		if out.Code != want || out.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status %d, expected %d", method, path, out.Code, want)
		}
		for _, value := range out.Result().Cookies() {
			if !value.HttpOnly || !value.Secure || value.Path != "/" || value.SameSite != http.SameSiteStrictMode {
				t.Fatal("unprotected auth cookie")
			}
			switch value.Name {
			case sessionCookie:
				cookie = value
			case factorCookie:
				challenge = value
			}
		}
		var response ownerTestResponse
		if err := json.Unmarshal(out.Body.Bytes(), &response); err != nil && out.Body.Len() != 0 {
			t.Fatal("invalid recovery envelope")
		}
		if token, ok := response.Data["csrf_token"].(string); ok {
			csrf = token
		}
		return response.Data
	}
	issue := func() string {
		t.Helper()
		code, err := IssueOwnerRecoveryCode(context.Background(), db, key, testOrigin, username)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	const route = "/api/auth/recover"
	const login = "/api/auth/login"
	if call("POST", route, testOrigin, gin.H{"action": "setup_status"}, 200)["configured"] != false {
		t.Fatal("fresh installation should allow setup")
	}
	token := issue()
	call("POST", route, "https://other.example.com", gin.H{"action": "verify", "token": token}, 404)
	wire, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, ownerRecoveryPrefix))
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint64(wire[8:16], uint64(time.Now().Add(-time.Minute).Unix()))
	copy(wire[32:], ownerRecoveryMAC(key, testOrigin, username, wire[:32]))
	expired := ownerRecoveryPrefix + base64.RawURLEncoding.EncodeToString(wire)
	if call("POST", route, testOrigin, gin.H{"action": "verify", "token": expired}, 200)["state"] != "expired" {
		t.Fatal("expired code should not confirm setup")
	}
	wire[20] ^= 1
	tampered := ownerRecoveryPrefix + base64.RawURLEncoding.EncodeToString(wire)
	call("POST", route, testOrigin, gin.H{"action": "verify", "token": tampered}, 403)
	if call("POST", route, testOrigin, gin.H{"action": "apply", "token": token, "setup": true, "username": username, "new_password": initialPassword}, 200)["state"] != "done" {
		t.Fatal("setup did not commit")
	}
	if call("POST", route, testOrigin, gin.H{"action": "verify", "token": token, "setup": true}, 200)["state"] != "used" {
		t.Fatal("setup receipt did not match")
	}
	call("POST", login, testOrigin, gin.H{"username": username, "password": installPassword}, 403)
	call("POST", login, testOrigin, gin.H{"username": username, "password": initialPassword}, 200)
	factor := call("POST", "/api/admin/workspace/factor/setup", testOrigin, gin.H{"password": initialPassword}, 200)
	seed, err := factorBase32.DecodeString(factor["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	totp := factorValue(seed, time.Now().Unix()/30)
	codes := call("POST", "/api/admin/workspace/factor/enable", testOrigin, gin.H{"ticket": factor["ticket"], "code": totp}, 200)["recovery_codes"].([]any)
	call("POST", login, testOrigin, gin.H{"username": username, "password": initialPassword}, 403)
	call("POST", login, testOrigin, gin.H{"factor_code": codes[0]}, 200)
	previous := cookie
	token = issue()
	withToken := func(action string) gin.H { return gin.H{"action": action, "token": token} }
	if call("POST", route, testOrigin, withToken("verify"), 200)["factor_enabled"] != true {
		t.Fatal("recovery target lost second factor")
	}
	apply := withToken("apply")
	apply["new_password"] = restoredPassword
	if call("POST", route, testOrigin, apply, 200)["state"] != "done" {
		t.Fatal("recovery change was not committed")
	}
	apply["new_password"] = initialPassword
	if call("POST", route, testOrigin, apply, 200)["state"] != "used" {
		t.Fatal("replayed code did not resolve as the original successful change")
	}
	cookie = previous
	call("GET", "/api/auth/info", testOrigin, nil, 403)
	// The service uses a single-owner burst bound. Reset the explicit test
	// clock boundary for the next independent login sequence.
	svc.loginMu.Lock()
	svc.loginAvailableAt = time.Time{}
	svc.loginMu.Unlock()
	call("POST", login, testOrigin, gin.H{"username": username, "password": initialPassword}, 403)
	call("POST", login, testOrigin, gin.H{"username": username, "password": restoredPassword}, 403)
	call("POST", login, testOrigin, gin.H{"factor_code": codes[1]}, 200)
	rotated := call("POST", "/api/admin/workspace/factor/reissue", testOrigin, gin.H{"password": restoredPassword, "code": codes[2]}, 200)["recovery_codes"].([]any)
	call("POST", login, testOrigin, gin.H{"username": username, "password": restoredPassword}, 403)
	call("POST", login, testOrigin, gin.H{"factor_code": codes[3]}, 403)
	call("POST", login, testOrigin, gin.H{"factor_code": rotated[0]}, 200)
}
