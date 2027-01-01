package owner

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/authsession"
	"golang.org/x/crypto/bcrypt"
)

const testOrigin = "https://owner.example.org"

func TestSetupWriteRejectsSessionLostDuringPostgresWait(t *testing.T) {
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("set HUETIX_SIMPLE_M0_TEST_DSN to an isolated PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(SchemaSQL); err != nil {
		t.Fatalf("apply PostgreSQL schema: %v", err)
	}
	const password = "synthetic-waiter-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"issue-logout", "create-expired", "revoke-expired"} {
		t.Run(test, func(t *testing.T) {
			username, err := randomID("owner-", 8)
			if err != nil {
				t.Fatal(err)
			}
			service, err := New(db, Config{Origin: testOrigin, Username: username, PasswordHash: string(hash)})
			if err != nil {
				t.Fatal(err)
			}
			var clock atomic.Int64
			clock.Store(time.Now().Unix())
			service.sessions = authsession.NewWith(func() time.Time { return time.Unix(clock.Load(), 0) }, rand.Reader)
			router := gin.New()
			service.Mount(router)
			browser := ownerTestBrowser{t: t, router: router}
			login := browser.call("POST", "/api/auth/login", gin.H{"username": username, "password": password}, testOrigin, 200)
			browser.csrf = login.Data["csrf_token"].(string)
			id := browser.call("POST", "/api/admin/projects", gin.H{"name": "A"}, testOrigin, 201).Data["project_id"].(string)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			path := "/api/admin/projects/" + id + "/credentials"
			method, body := http.MethodPost, gin.H{"label": "waiter"}
			lockQuery, lockArgs := "SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE", []any{id}
			persistedQuery, persistedArgs := "SELECT count(*) FROM huetix_m0.merchant_credentials WHERE project_id=$1", []any{id}
			switch test {
			case "create-expired":
				path, body = "/api/admin/projects", gin.H{"name": "blocked project"}
				lockQuery, lockArgs = "LOCK TABLE huetix_m0.projects IN SHARE MODE", nil
				persistedQuery, persistedArgs = "SELECT count(*) FROM huetix_m0.projects WHERE owner_username=$1 AND name='blocked project'", []any{username}
			case "revoke-expired":
				key := browser.call("POST", path, gin.H{"label": "original"}, testOrigin, 201).Data["id"].(string)
				path, method, body = path+"/"+key, http.MethodDelete, nil
				lockQuery, lockArgs = "SELECT id FROM huetix_m0.merchant_credentials WHERE id=$1 FOR UPDATE", []any{key}
				persistedQuery, persistedArgs = "SELECT count(*) FROM huetix_m0.merchant_credentials WHERE id=$1 AND revoked_at IS NOT NULL", []any{key}
			}
			blocker, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback()
			if _, err := blocker.ExecContext(ctx, lockQuery, lockArgs...); err != nil {
				t.Fatal(err)
			}
			var pid int
			if err := blocker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			waiting := browser.request(method, path, body, testOrigin).WithContext(ctx)
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, waiting)
				result <- w
			}()
			for {
				var blocked bool
				err := db.QueryRowContext(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM pg_stat_activity
						WHERE datname=current_database() AND $1::int=ANY(pg_blocking_pids(pid))
					)
				`, pid).Scan(&blocked)
				if err != nil {
					t.Fatalf("owner write never waited on test PostgreSQL lock: %v", err)
				}
				if blocked {
					break
				}
				select {
				case w := <-result:
					t.Fatalf("owner write returned before waiting for lock: %d", w.Code)
				case <-time.After(10 * time.Millisecond):
				case <-ctx.Done():
					t.Fatal("owner write never waited on test PostgreSQL lock")
				}
			}
			if test == "issue-logout" {
				browser.call("POST", "/api/auth/logout", nil, testOrigin, 200)
			} else {
				clock.Add(int64(authsession.TTL / time.Second))
			}
			if err := blocker.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case w := <-result:
				if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "auth.session_expired") {
					t.Fatalf("stale owner write returned %d, want session denial", w.Code)
				}
			case <-ctx.Done():
				t.Fatal("owner write did not resume after releasing PostgreSQL lock")
			}
			var count int
			if err := db.QueryRowContext(ctx, persistedQuery, persistedArgs...).Scan(&count); err != nil || count != 0 {
				t.Fatalf("stale owner write changed the database: count=%d, error=%v", count, err)
			}
		})
	}
}

func TestSettingsInput(t *testing.T) {
	for _, address := range []string{"0x0", "0x" + strings.Repeat("0", 40), "0x" + strings.Repeat("z", 40),
		"0x55d398326f99059ff775485246999027b3197955", "0x55d398326f99059fF775485246999027B3197955"} {
		if _, ok := normalizeAddress(address); ok {
			t.Errorf("accepted invalid address %q", address)
		}
	}
	if got, ok := normalizeAddress("0x" + strings.Repeat("aB", 20)); !ok || got != "0x"+strings.Repeat("ab", 20) {
		t.Fatal("mixed case address did not normalize")
	}
	for _, u := range []string{"http://a.example.org/callback", "https://user@a.example.org", "https://localhost",
		"https://127.0.0.1/callback", "https://[::1]/callback", "https://a.example.org:8443/callback", "https://a.example.org?key=1",
		"https://a.example.org/callback#", "https://receiver.internal"} {
		if validDestination(u) {
			t.Errorf("accepted invalid destination %q", u)
		}
	}
	if !validDestination("https://a.example.org/callback") {
		t.Fatal("rejected callback destination")
	}
}

func TestOwnerSettingsThroughHTTPAndPostgres(t *testing.T) {
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("set HUETIX_SIMPLE_M0_TEST_DSN to an isolated PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(SchemaSQL); err != nil {
		t.Fatalf("apply PostgreSQL schema: %v", err)
	}
	if _, err := db.Exec(SchemaSQL); err != nil {
		t.Fatalf("reapply PostgreSQL schema: %v", err)
	}

	const pw = "synthetic-owner-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	user, err := randomID("owner-", 8)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Origin: testOrigin, CheckoutOrigin: "https://pay.example.org", Username: user,
		PasswordHash: string(hash), EnablePayments: true}
	service, err := New(db, config)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	service.sessions = authsession.NewWith(func() time.Time { return now }, rand.Reader)
	router := gin.New()
	service.Mount(router)
	browser := ownerTestBrowser{t: t, router: router}
	request := gin.H{"username": user, "password": pw}
	unauth := browser.call("POST", "/api/admin/projects", gin.H{"name": "A"}, "", 403)
	if unauth.Error.Code != "auth.session_expired" {
		t.Fatal("wrong anonymous auth response")
	}
	browser.call("POST", "/api/auth/login", request, "https://other.example.org", 403)
	login := browser.call("POST", "/api/auth/login", request, testOrigin, 200)
	if browser.cookie == nil || !browser.cookie.Secure || !browser.cookie.HttpOnly || browser.cookie.Path != "/" ||
		browser.cookie.Domain != "" || browser.cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("owner cookie lacks required browser restrictions")
	}
	browser.csrf = login.Data["csrf_token"].(string)
	if len(browser.csrf) != 64 || login.Data["payment_capability"] == nil {
		t.Fatal("owner payment capability wire missing")
	}
	info := browser.call("GET", "/api/auth/info", nil, "", 200)
	if info.Data["csrf_token"] != browser.csrf {
		t.Fatal("login and info disagree")
	}
	browser.call("POST", "/api/admin/projects", gin.H{"name": "A"}, "https://other.example.org", 403)
	missingCSRF := browser
	missingCSRF.csrf = ""
	missingCSRF.call("POST", "/api/admin/projects", gin.H{"name": "A"}, testOrigin, 403)
	missingCSRF.call("GET", "/api/auth/workspace", nil, "", 403)
	browser.call("GET", "/api/auth/workspace", nil, "https://other.example.org", 403)
	workspace := browser.call("GET", "/api/auth/workspace", nil, "", 200)
	var profile struct {
		Data struct {
			Username string            `json:"admin_username"`
			Mode     string            `json:"runtime_mode"`
			Methods  map[string]string `json:"trade_type"`
			Networks map[string]string `json:"trade_network"`
			Fiat     []string          `json:"trade_fiat"`
			Crypto   []string          `json:"trade_crypto"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(workspace.raw), &profile); err != nil {
		t.Fatal(err)
	}
	p := profile.Data
	if p.Username != user || p.Mode != "gateway" || len(p.Methods) != 1 || p.Methods["usdt.bep20"] == "" ||
		len(p.Networks) != 1 || p.Networks["bsc"] == "" || len(p.Fiat) != 1 || p.Fiat[0] != "USD" ||
		len(p.Crypto) != 1 || p.Crypto[0] != "USDT" {
		t.Fatalf("unexpected owner workspace: %+v", p)
	}

	a := browser.call("POST", "/api/admin/projects", gin.H{"name": "A"}, testOrigin, 201).Data["project_id"].(string)
	b := browser.call("POST", "/api/admin/projects", gin.H{"name": "B"}, testOrigin, 201).Data["project_id"].(string)
	if !projectPattern.MatchString(a) || !projectPattern.MatchString(b) || a == b {
		t.Fatal("project IDs invalid")
	}
	listed := browser.call("GET", "/api/admin/projects", nil, "", 200).Data["items"].([]any)
	if len(listed) != 2 {
		t.Fatal("owner directory count mismatch")
	}
	pathA, pathB := "/api/admin/projects/"+a, "/api/admin/projects/"+b
	ra, err := randomID("0x", 20)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := randomID("0x", 20)
	if err != nil {
		t.Fatal(err)
	}
	browser.call("PUT", pathA+"/address", gin.H{"address": "0x" + strings.ToUpper(ra[2:])}, testOrigin, 200)
	browser.call("PUT", pathB+"/address", gin.H{"address": ra}, testOrigin, 409)
	if _, err := db.Exec("UPDATE huetix_m0.recipients SET start_height=777 WHERE address=$1", ra); err != nil {
		t.Fatal(err)
	}
	browser.call("PUT", pathA+"/address", gin.H{"address": rb}, testOrigin, 200)
	browser.call("PUT", pathB+"/address", gin.H{"address": ra}, testOrigin, 409)
	items := browser.call("GET", pathA+"/wallets", nil, "", 200).Data["items"].([]any)
	if len(items) != 2 {
		t.Fatal("historical address disappeared")
	}
	browser.call("PUT", pathA+"/address", gin.H{"address": ra}, testOrigin, 200)
	var start int64
	if err := db.QueryRow("SELECT start_height FROM huetix_m0.recipients WHERE address=$1", ra).Scan(&start); err != nil || start != 777 {
		t.Fatalf("historical observation floor changed: %d, %v", start, err)
	}
	if _, err := db.Exec("UPDATE huetix_m0.projects SET current_address=$2 WHERE id=$1", b, ra); err == nil {
		t.Fatal("database permits cross-project assignment")
	}

	const callback = "https://receiver.example.org/notify"
	const rotated = "https://second.example.org/notify"
	const key = "synthetic-callback-key-first"
	var current float64
	for i, test := range []struct{ dest, key string }{{callback, key}, {callback, key}, {rotated, "synthetic-callback-key-second"}} {
		wire := browser.call("POST", pathA+"/callback", gin.H{"destination": test.dest, "signing_key": test.key}, testOrigin, 200)
		current = wire.Data["version"].(float64)
		if want := []float64{1, 1, 2}[i]; current != want || strings.Contains(wire.raw, test.key) {
			t.Fatal("callback reply exposed credential or version mismatch")
		}
	}
	var old string
	if err := db.QueryRow("SELECT destination FROM huetix_m0.callback_versions WHERE project_id=$1 AND version=1", a).Scan(&old); err != nil || old != callback {
		t.Fatalf("rotation changed the existing version: %s, %v", old, err)
	}
	cred := browser.call("POST", pathA+"/credentials", gin.H{"label": "Checkout", "scopes": []string{"orders:create"}}, testOrigin, 201)
	token := cred.Data["secret"].(string)
	if !strings.HasPrefix(token, "hxp1_") || !validMerchantToken(token) {
		t.Fatal("credential is incompatible with public bearer wire")
	}
	id := cred.Data["id"].(string)
	persisted := browser.call("GET", pathA+"/credentials", nil, "", 200)
	if strings.Contains(persisted.raw, token) {
		t.Fatal("credential listed plaintext")
	}
	ctx := context.Background()
	if got, err := service.MerchantProject(ctx, token); err != nil || got != a {
		t.Fatalf("merchant credential maps to wrong project: %s %v", got, err)
	}
	if _, err := service.MerchantReadProject(ctx, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("create-only credential can read: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := service.AuthorizeMerchantCreate(ctx, tx, token, b); !errors.Is(err, ErrUnauthorized) {
		_ = tx.Rollback()
		t.Fatalf("credential can create on other project: %v", err)
	}
	if err := service.AuthorizeMerchantCreate(ctx, tx, token, a); err != nil {
		_ = tx.Rollback()
		t.Fatalf("bound merchant cannot create: %v", err)
	}
	_ = tx.Rollback()
	browser.call("DELETE", pathB+"/credentials/"+id, nil, testOrigin, 404)
	browser.call("DELETE", pathA+"/credentials/"+id, nil, testOrigin, 200)
	if _, err := service.MerchantProject(ctx, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked credential can create: %v", err)
	}
	queued := browser.request("POST", pathA+"/payments", nil, testOrigin)
	if err := service.AuthorizeOwner(queued, a); err != nil {
		t.Fatalf("owner request did not pass initial authentication: %v", err)
	}
	check := func(r *http.Request, projectID string) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE", projectID); err != nil {
			t.Fatal(err)
		}
		return service.AuthorizeOwnerCreate(ctx, tx, r, projectID)
	}
	if err := check(queued, a); err != nil {
		t.Fatalf("valid owner rejected inside issuance transaction: %v", err)
	}
	if _, err := db.Exec("UPDATE huetix_m0.projects SET owner_username=$1 WHERE id=$2", user+"-foreign", b); err != nil {
		t.Fatal(err)
	}
	if err := check(queued, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign owner project admitted: %v", err)
	}
	service.config.EnablePayments = false
	if err := check(queued, a); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("disabled runtime admitted owner payment: %v", err)
	}
	service.config.EnablePayments = true
	browser.call("POST", "/api/auth/logout", nil, testOrigin, 200)
	if err := check(queued, a); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("logged-out owner request admitted after quote wait: %v", err)
	}
	browser.call("GET", "/api/auth/info", nil, "", 403)
	login = browser.call("POST", "/api/auth/login", request, testOrigin, 200)
	browser.csrf = login.Data["csrf_token"].(string)
	expiring := browser.request("POST", pathA+"/payments", nil, testOrigin)
	if err := service.AuthorizeOwner(expiring, a); err != nil {
		t.Fatalf("owner request did not pass auth before expiry: %v", err)
	}
	now = now.Add(authsession.TTL)
	if err := check(expiring, a); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired owner request admitted after quote wait: %v", err)
	}
}

type ownerTestBrowser struct {
	t      *testing.T
	router *gin.Engine
	cookie *http.Cookie
	csrf   string
}
type ownerTestResponse struct {
	Data  map[string]any `json:"data"`
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
	raw string
}

func (b *ownerTestBrowser) request(method, path string, body any, origin string) *http.Request {
	b.t.Helper()
	var wire []byte
	if body != nil {
		var err error
		wire, err = json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(string(wire)))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	if b.csrf != "" {
		r.Header.Set("X-Huetix-CSRF", b.csrf)
	}
	return r
}

func (b *ownerTestBrowser) call(method, path string, body any, origin string, want int) ownerTestResponse {
	b.t.Helper()
	w := httptest.NewRecorder()
	b.router.ServeHTTP(w, b.request(method, path, body, origin))
	if w.Code != want {
		b.t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		b.t.Fatalf("%s %s can be cached", method, path)
	}
	if cookies := w.Result().Cookies(); len(cookies) == 1 {
		b.cookie = cookies[0]
	}
	got := ownerTestResponse{raw: w.Body.String()}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		b.t.Fatal(err)
	}
	return got
}
