package owner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

const (
	generationOwner = "fixture-stock-owner"
	generationHost  = "owner-generation.example.test"
	generationURL   = "https://" + generationHost
	generationPay   = "https://pay-generation.example.test"
	legacyPassword  = "fixture legacy only"
	proofPassword1  = "fixture verified one"
	proofPassword2  = "fixture verified two"
)

var errGenerationFixture = errors.New("fixture-only unavailable detail")

type generationNoDatabase struct{ calls *atomic.Int32 }

func (n generationNoDatabase) Connect(context.Context) (driver.Conn, error) {
	n.calls.Add(1)
	return nil, errGenerationFixture
}
func (n generationNoDatabase) Driver() driver.Driver { return n }
func (n generationNoDatabase) Open(string) (driver.Conn, error) {
	n.calls.Add(1)
	return nil, errGenerationFixture
}

type generationWire struct {
	client *http.Client
	url    string
}

type generationReply struct {
	status     int
	body       string
	header     http.Header
	cookie     *http.Cookie
	csrf       string
	capability json.RawMessage
	err        error
}

func generationTestTLS(t *testing.T, admission *ownerGenerationAdmission) (generationWire, *Service, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	db := sql.OpenDB(generationNoDatabase{calls: calls})
	t.Cleanup(func() {
		_ = db.Close()
		if calls.Load() != 0 {
			t.Error("synthetic login or denied owner write used the database")
		}
	})
	hash, err := bcrypt.GenerateFromPassword([]byte(legacyPassword), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal("fixture hash unavailable")
	}
	s, err := New(db, Config{
		Origin: generationURL, CheckoutOrigin: generationPay,
		Username: generationOwner, PasswordHash: string(hash), EnablePayments: true,
	})
	if err != nil || s.generation != nil {
		t.Fatal("stock New did not keep the configured login default")
	}
	s.generation = admission // Private test injection only; no serving configuration option.
	router := gin.New()
	s.Mount(router)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("fixture loopback TLS listener unavailable")
	}
	server := httptest.NewUnstartedServer(router)
	_ = server.Listener.Close()
	server.Listener = l
	server.StartTLS()
	t.Cleanup(server.Close)
	client := server.Client()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil || transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("fixture must verify its own TLS certificate")
	}
	transport.Proxy = nil
	client.Timeout = 4 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return generationWire{client: client, url: server.URL}, s, calls
}

func (w generationWire) call(method, route, body, csrf string, cookie *http.Cookie, origins ...string) generationReply {
	r, err := http.NewRequest(method, w.url+route, strings.NewReader(body))
	if err != nil {
		return generationReply{err: err}
	}
	r.Host = generationHost
	for _, origin := range origins {
		r.Header.Add("Origin", origin)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		r.Header.Set("X-Huetix-CSRF", csrf)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	resp, err := w.client.Do(r)
	if err != nil {
		return generationReply{err: err}
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil || len(content) > 8192 || resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 {
		return generationReply{err: errGenerationFixture}
	}
	x := generationReply{status: resp.StatusCode, body: string(content), header: resp.Header.Clone()}
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookie {
			x.cookie = ck
		}
	}
	var wire struct {
		Data struct {
			CSRF       string          `json:"csrf_token"`
			Capability json.RawMessage `json:"payment_capability"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &wire); err != nil {
		return generationReply{err: errGenerationFixture}
	}
	x.csrf = wire.Data.CSRF
	x.capability = wire.Data.Capability
	return x
}

func (w generationWire) login(username, password string) generationReply {
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	return w.call(http.MethodPost, "/api/auth/login", string(body), "", nil, generationURL)
}

func generationStatus(t *testing.T, got generationReply, status int) {
	t.Helper()
	if got.err != nil || got.status != status || got.header.Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected TLS auth response or missing no-store")
	}
}

func generationDenied(t *testing.T, got generationReply, code string) {
	t.Helper()
	generationStatus(t, got, http.StatusForbidden)
	if got.body != `{"code":403,"error":{"code":"`+code+`"}}` ||
		got.cookie != nil || got.csrf != "" {
		t.Fatal("denial published an auth detail, token or CSRF")
	}
}

func generationCapability(t *testing.T, got generationReply, legacy bool) {
	t.Helper()
	if !legacy {
		if got.capability != nil {
			t.Fatal("proof-only mode advertised a payment capability")
		}
		return
	}
	const want = `{"kind":"ordinary-pg-owner-payment-v1","owner_origin":"` + generationURL +
		`","checkout_origin":"` + generationPay + `"}`
	if string(got.capability) != want {
		t.Fatal("legacy payment capability changed")
	}
}

func generationLoggedIn(t *testing.T, got generationReply, legacy bool) {
	t.Helper()
	generationStatus(t, got, http.StatusOK)
	generationCapability(t, got, legacy)
	if got.csrf == "" || got.cookie == nil || len(got.cookie.Value) != 64 ||
		!got.cookie.Secure || !got.cookie.HttpOnly || got.cookie.Domain != "" ||
		got.cookie.Path != "/" || got.cookie.SameSite != http.SameSiteStrictMode ||
		strings.Contains(got.body, `"generation":`) || strings.Contains(got.body, `"owner_generation":`) ||
		strings.Contains(got.body, `"credential_generation":`) || strings.Contains(got.body, legacyPassword) ||
		strings.Contains(got.body, proofPassword1) || strings.Contains(got.body, proofPassword2) {
		t.Fatal("session wire did not preserve secure cookie and CSRF")
	}
}

func TestOwnerGenerationKeepsLegacyMountedLogin(t *testing.T) {
	w, s, _ := generationTestTLS(t, nil)
	generationDenied(t, w.login(generationOwner, "fixture wrong"), "auth.invalid_credentials")
	first := w.login(generationOwner, legacyPassword)
	generationLoggedIn(t, first, true)
	if _, epoch, reason := s.sessions.LookupOwnerGeneration(first.cookie.Value); epoch != 0 || reason != "unknown_token" {
		t.Fatal("legacy session silently acquired an adopted generation")
	}
	info := w.call(http.MethodGet, "/api/auth/info", "", "", first.cookie)
	generationStatus(t, info, http.StatusOK)
	generationCapability(t, info, true)
	if info.csrf != first.csrf {
		t.Fatal("legacy CSRF changed")
	}
	generationDenied(t, w.call(http.MethodPost, "/api/auth/logout", "", "", first.cookie, generationURL), "auth.session_expired")
	logout := w.call(http.MethodPost, "/api/auth/logout", "", first.csrf, first.cookie, generationURL)
	generationStatus(t, logout, http.StatusOK)
	if logout.cookie == nil || logout.cookie.MaxAge >= 0 || !logout.cookie.Secure || !logout.cookie.HttpOnly {
		t.Fatal("legacy logout did not delete its secure cookie")
	}
	generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", first.cookie), "auth.session_expired")
}

func TestOwnerGenerationMountedSessionRejectsDriftAndUnavailable(t *testing.T) {
	var epoch atomic.Int64
	epoch.Store(1)
	var reads atomic.Int32
	var unavailable atomic.Bool
	a := &ownerGenerationAdmission{
		verify: func(_ context.Context, username, password string) (int64, error) {
			if username != generationOwner {
				return 0, errGenerationFixture
			}
			switch {
			case epoch.Load() == 1 && password == proofPassword1:
				return 1, nil
			case epoch.Load() == 2 && password == proofPassword2:
				return 2, nil
			default:
				return 0, errGenerationFixture
			}
		},
		current: func(_ context.Context, username string) (int64, error) {
			reads.Add(1)
			if username != generationOwner || unavailable.Load() {
				return 0, errGenerationFixture
			}
			return epoch.Load(), nil
		},
	}
	w, s, dbCalls := generationTestTLS(t, a)
	generationDenied(t, w.login("unrecognized-fixture", proofPassword1), "auth.invalid_credentials")
	generationDenied(t, w.login(generationOwner, legacyPassword), "auth.invalid_credentials")
	first := w.login(generationOwner, proofPassword1)
	generationLoggedIn(t, first, false)
	if _, n, why := s.sessions.LookupOwnerGeneration(first.cookie.Value); n != 1 || why != "valid_token" {
		t.Fatal("cookie not bound to verified epoch one")
	}
	generationStatus(t, w.call(http.MethodGet, "/api/auth/workspace", "", first.csrf, first.cookie, generationURL), http.StatusOK)
	previous := reads.Load()
	generationDenied(t, w.call(http.MethodGet, "/api/auth/workspace", "", "other", first.cookie, generationURL), "auth.session_expired")
	generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", first.cookie, generationURL, generationURL), "auth.session_expired")
	generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", first.cookie, "https://other-generation.example.test"), "auth.session_expired")
	if reads.Load() != previous {
		t.Fatal("invalid origin or CSRF reached authority")
	}
	generationDenied(t, w.call(http.MethodPost, "/api/admin/projects", `{"name":"fixture"}`, first.csrf, first.cookie, generationURL), "auth.session_expired")
	if dbCalls.Load() != 0 {
		t.Fatal("generation proof admitted a production write boundary")
	}

	epoch.Store(2)
	generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", first.cookie), "auth.session_expired")
	if _, _, why := s.sessions.LookupOwnerGeneration(first.cookie.Value); why != "unknown_token" {
		t.Fatal("stale cookie retained locally")
	}
	second := w.login(generationOwner, proofPassword2)
	generationLoggedIn(t, second, false)
	info := w.call(http.MethodGet, "/api/auth/info", "", "", second.cookie)
	generationStatus(t, info, http.StatusOK)
	generationCapability(t, info, false)
	unavailable.Store(true)
	generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", second.cookie), "auth.session_expired")
	generationDenied(t, w.login(generationOwner, proofPassword2), "auth.invalid_credentials")
	unavailable.Store(false)
	third := w.login(generationOwner, proofPassword2)
	generationLoggedIn(t, third, false)
	logout := w.call(http.MethodPost, "/api/auth/logout", "", third.csrf, third.cookie, generationURL)
	generationStatus(t, logout, http.StatusOK)
	generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", third.cookie), "auth.session_expired")
}

func TestOwnerGenerationConcurrentChangeCannotRelabelLogin(t *testing.T) {
	for _, pause := range []string{"after_verification", "after_first_current"} {
		t.Run(pause, func(t *testing.T) {
			var epoch atomic.Int64
			epoch.Store(1)
			var once atomic.Bool
			entered, resume := make(chan struct{}), make(chan struct{})
			gate := func(ctx context.Context) error {
				if !once.CompareAndSwap(false, true) {
					return nil
				}
				close(entered)
				select {
				case <-resume:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			release := func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
			}
			defer release()

			w, s, _ := generationTestTLS(t, &ownerGenerationAdmission{
				verify: func(ctx context.Context, _ string, password string) (int64, error) {
					n := epoch.Load()
					if n == 1 && password == proofPassword1 {
						if pause == "after_verification" {
							return n, gate(ctx)
						}
						return n, nil
					}
					if n == 2 && password == proofPassword2 {
						return n, nil
					}
					return 0, errGenerationFixture
				},
				current: func(ctx context.Context, _ string) (int64, error) {
					n := epoch.Load()
					if pause == "after_first_current" {
						return n, gate(ctx)
					}
					return n, nil
				},
			})
			replies := make(chan generationReply, 1)
			go func() { replies <- w.login(generationOwner, proofPassword1) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("old verification did not reach its deterministic gate")
			}
			epoch.Store(2)
			release()
			select {
			case got := <-replies:
				generationDenied(t, got, "auth.invalid_credentials")
			case <-time.After(4 * time.Second):
				t.Fatal("paused login did not finish")
			}
			got := w.login(generationOwner, proofPassword2)
			generationLoggedIn(t, got, false)
			if _, n, why := s.sessions.LookupOwnerGeneration(got.cookie.Value); n != 2 || why != "valid_token" {
				t.Fatal("new cookie not bound to verified epoch two")
			}
			generationStatus(t, w.call(http.MethodGet, "/api/auth/info", "", "", got.cookie), http.StatusOK)
		})
	}
	t.Log("OWNER_STOCK_GENERATION: mounted TLS denies both stale-verification windows and admits the freshly verified epoch")
}

func TestOwnerGenerationIncompleteAuthorityNeverFallsBack(t *testing.T) {
	var hits atomic.Int32
	w, s, _ := generationTestTLS(t, &ownerGenerationAdmission{
		verify: func(context.Context, string, string) (int64, error) {
			hits.Add(1)
			return 1, nil
		},
	})
	generationDenied(t, w.login(generationOwner, legacyPassword), "auth.invalid_credentials")
	legacy, err := s.sessions.Mint(generationOwner)
	if err != nil {
		t.Fatal("legacy fixture cookie unavailable")
	}
	owner, err := s.sessions.MintAtOwnerGeneration(generationOwner, 1)
	if err != nil {
		t.Fatal("generation fixture cookie unavailable")
	}
	for _, token := range []string{legacy, owner} {
		generationDenied(t, w.call(http.MethodGet, "/api/auth/info", "", "", &http.Cookie{Name: sessionCookie, Value: token}),
			"auth.session_expired")
	}
	if hits.Load() != 0 {
		t.Fatal("incomplete configuration verified a password")
	}
}
