//go:build linux

package owner

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"golang.org/x/crypto/bcrypt"
)

// A real net/http TLS connection over an in-memory transport. No bind,
// Internet, unsigned request shortcut, or substitute owner middleware.
type updateJoinListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *updateJoinListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}
func (l *updateJoinListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}
func (l *updateJoinListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *updateJoinListener) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" || address != l.Addr().String() {
		return nil, errors.New("unexpected lab transport")
	}
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	case <-l.done:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	}
}

// The owner login and read-only notice must not use the SQL pool.
type updateJoinNoDB struct{ connections atomic.Int64 }

func (x *updateJoinNoDB) Connect(context.Context) (driver.Conn, error) {
	x.connections.Add(1)
	return nil, errors.New("DB outside update status")
}
func (x *updateJoinNoDB) Driver() driver.Driver { return x }
func (x *updateJoinNoDB) Open(string) (driver.Conn, error) {
	x.connections.Add(1)
	return nil, errors.New("DB outside update status")
}

func TestOwnerUpdateStatusOrdinarySessionTrustedLocalReadback(t *testing.T) {
	f := updateFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	profileDir, inboxDir := filepath.Join(root, "profile"), filepath.Join(root, "inbox")
	for _, p := range []string{profileDir, inboxDir} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal("fixture private directories")
		}
	}
	put := func(dir, name string, b []byte) {
		t.Helper()
		if os.WriteFile(filepath.Join(dir, name), b, 0600) != nil {
			t.Fatal("fixture staging write failed")
		}
	}
	profile := struct {
		Format    string            `json:"format"`
		Repo      string            `json:"repository"`
		Key       string            `json:"public_key_hex"`
		Version   string            `json:"installed_version"`
		Installed releaseinfo.Image `json:"installed_image"`
		Schema    uint32            `json:"installed_schema"`
	}{"huetix.release-check.profile.v1", f.policy.Repository, hex.EncodeToString(f.policy.TrustedKey[:]),
		f.installed.Version, f.installed.Image, f.installed.Schema}
	floorBytes := func(c releaseinfo.Checkpoint) []byte {
		return updateJSON(t, struct {
			Format   string              `json:"format"`
			Scope    string              `json:"scope_sha256"`
			Subject  string              `json:"subject_sha256"`
			Sequence uint64              `json:"sequence"`
			Issued   int64               `json:"published_at"`
			Release  releaseinfo.Release `json:"release"`
		}{"huetix.release-check.checkpoint.v1", hex.EncodeToString(c.Scope[:]), hex.EncodeToString(c.SubjectSHA[:]),
			c.Sequence, c.PublishedAt, c.Release})
	}
	older := f.evidence(t, f.oldImage, f.old, f.old)
	newer := f.evidence(t, f.candidate, f.current, f.old)
	baseFloor := floorBytes(older.Floor)
	put(profileDir, "profile.json", updateJSON(t, profile))
	put(profileDir, "update-check.lock", nil)
	put(profileDir, "checkpoint.json", baseFloor)
	stage := func(e UpdateStatusEvidence) {
		t.Helper()
		for name, b := range map[string][]byte{"release.json": e.Metadata, "release.sig": e.Signature,
			"manifest.json": e.Manifest, "config.json": e.Config} {
			put(inboxDir, name, b)
		}
	}
	stage(older)
	sel, err := LocalUpdateStatusSelection(profileDir, inboxDir, f.policy, f.installed)
	if err != nil {
		t.Fatal("typed local selection failed")
	}

	gate := &updateJoinNoDB{}
	db := sql.OpenDB(gate)
	defer db.Close()
	const username, password = "local-fixture-owner", "synthetic-login-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal("fixture bcrypt")
	}
	a, err := New(db, Config{Origin: updateTestOrigin, Username: username, PasswordHash: string(hash)})
	if err != nil {
		t.Fatal("stock owner service construction")
	}
	r := gin.New()
	a.Mount(r) // Real paths: login, owner cookies/CSRF, logout.
	var clock atomic.Int64
	clock.Store(f.now.Unix())
	// Only the fixture supplies a synthetic admitted build and clock.
	a.mountUpdateStatus(r, sel, f.installed.Image.BuildID, func() time.Time { return time.Unix(clock.Load(), 0) })
	l := &updateJoinListener{conns: make(chan net.Conn), done: make(chan struct{})}
	server := &httptest.Server{Listener: l, Config: &http.Server{Handler: r}}
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("fixture TLS transport")
	}
	transport.DialContext, transport.Proxy = l.dial, nil

	var cookie *http.Cookie
	var csrf string
	request := func(method, path, host, origin string, useCookie, useCSRF bool, body string, want int) (*http.Response, []byte) {
		t.Helper()
		req, e := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal("fixture HTTP request")
		}
		req.Host = host
		req.Header.Set("Origin", origin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if useCookie && cookie != nil {
			req.AddCookie(cookie)
		}
		if useCSRF {
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		resp, e := client.Do(req)
		if e != nil {
			t.Fatalf("fixture HTTPS request did not finish: %v", e)
		}
		defer resp.Body.Close()
		raw, e := io.ReadAll(io.LimitReader(resp.Body, 8193))
		if e != nil || len(raw) > 8192 || resp.StatusCode != want || resp.TLS == nil {
			t.Fatalf("unexpected HTTPS completion: status %d want %d", resp.StatusCode, want)
		}
		return resp, raw
	}
	host := strings.TrimPrefix(updateTestOrigin, "https://")
	request(http.MethodGet, OwnerUpdateStatusPath, host, updateTestOrigin, false, false, "", 403)
	resp, raw := request(http.MethodPost, "/api/auth/login", host, updateTestOrigin, false, false,
		string(updateJSON(t, map[string]string{"username": username, "password": password})), 200)
	var login struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if json.Unmarshal(raw, &login) != nil || len(login.Data.CSRF) != 64 || len(resp.Cookies()) != 1 {
		t.Fatal("ordinary login did not return the protected session/CSRF pair")
	}
	csrf, cookie = login.Data.CSRF, resp.Cookies()[0]
	if cookie.Name != sessionCookie || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("owner cookie policy changed")
	}
	request(http.MethodGet, OwnerUpdateStatusPath, host, updateTestOrigin, true, false, "", 403)
	request(http.MethodGet, OwnerUpdateStatusPath, host, "https://pay.example.test", true, true, "", 403)
	request(http.MethodGet, OwnerUpdateStatusPath+"?checkpoint=x", host, updateTestOrigin, true, true, "", 400)
	request(http.MethodGet, OwnerUpdateStatusPath, host, updateTestOrigin, true, true, `{"checkpoint":"x"}`, 400)
	request(http.MethodPost, OwnerUpdateStatusPath, host, updateTestOrigin, true, true, "", 404)

	status := func(state, visible string) {
		t.Helper()
		resp, raw := request(http.MethodGet, OwnerUpdateStatusPath, host, updateTestOrigin, true, true, "", 200)
		var p struct{ Data map[string]any }
		if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") || json.Unmarshal(raw, &p) != nil ||
			p.Data["update_state"] != state || p.Data["build_sha"] != f.installed.Image.BuildID {
			t.Fatal("wrong owner update status envelope")
		}
		for k := range p.Data {
			switch k {
			case "build_sha", "update_state", "installed_version", "candidate_version":
			default:
				t.Fatal("protected evidence leaked into owner response")
			}
		}
		if state == "unavailable" {
			if _, shown := p.Data["installed_version"]; shown {
				t.Fatal("unavailable readback exposed an unproved installed version")
			}
		} else if p.Data["installed_version"] != f.installed.Version {
			t.Fatal("trusted installed version was missing or did not match")
		}
		if visible == "" && p.Data["candidate_version"] != nil || visible != "" && p.Data["candidate_version"] != visible {
			t.Fatal("candidate disclosure did not depend on exact durable floor")
		}
	}
	status("current", "")
	t.Log("OWNER_HTTPS_CURRENT")
	stage(newer)
	status("verified_pending_record", "")
	path := filepath.Join(profileDir, "checkpoint.json")
	if got, e := os.ReadFile(path); e != nil || !bytes.Equal(got, baseFloor) {
		t.Fatal("owner read mutated the floor")
	}
	t.Log("OWNER_HTTPS_PENDING_CANDIDATE_HIDDEN")

	v, accepted := releaseinfo.Check(f.policy, f.installed, older.Floor, f.now,
		newer.Metadata, newer.Signature, newer.Manifest, newer.Config)
	if v.State != releaseinfo.Available || accepted.Sequence != f.current.Sequence {
		t.Fatal("fixture operator did not independently verify the exact candidate")
	}
	func() {
		lock, e := syscall.Open(filepath.Join(profileDir, "update-check.lock"), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if e != nil {
			t.Fatal("fixture lock")
		}
		defer syscall.Close(lock)
		if syscall.Flock(lock, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			t.Fatal("fixture exclusive lock")
		}
		status("unavailable", "")
		w, e := os.CreateTemp(profileDir, ".fixture-floor-")
		if e != nil {
			t.Fatal("fixture floor staging")
		}
		defer os.Remove(w.Name())
		if _, e := w.Write(floorBytes(accepted)); e != nil {
			w.Close()
			t.Fatal("fixture floor write")
		}
		syncErr, closeErr := w.Sync(), w.Close()
		if syncErr != nil || closeErr != nil || os.Rename(w.Name(), path) != nil {
			t.Fatal("fixture floor atomic replace")
		}
		d, e := os.Open(profileDir)
		if e != nil {
			t.Fatal("fixture directory sync open")
		}
		if syncErr, closeErr := d.Sync(), d.Close(); syncErr != nil || closeErr != nil {
			t.Fatal("fixture floor fsync")
		}
	}()
	status("available", f.current.Release.Version)
	clock.Store(f.current.ExpiresAt)
	status("stale", "")
	t.Log("OWNER_HTTPS_DURABLE_AVAILABLE_THEN_STALE")

	request(http.MethodPost, "/api/auth/logout", host, updateTestOrigin, true, true, "", 200)
	request(http.MethodGet, OwnerUpdateStatusPath, host, updateTestOrigin, true, true, "", 403)
	if gate.connections.Load() != 0 {
		t.Fatal("owner update status required the DB connection pool")
	}
	t.Log("OWNER_HTTPS_REAL_CSRF_LOGOUT_AND_NO_SQL")
}
