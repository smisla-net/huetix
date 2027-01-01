package owner

import (
	"database/sql"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/coresources"
	"golang.org/x/crypto/bcrypt"
)

// Requires the schema prepared by the isolated coresources PostgreSQL test.
// The test issues no provider requests. DNS-fenced probes have their own tests.
func TestCoreSourceMountedOwnerPostgres(t *testing.T) {
	if os.Getenv("HUETIX_CORE_PG_TEST") != "loopback-disposable" {
		t.Skip("requires the isolated Core source PostgreSQL fixture")
	}
	nets, err := net.Interfaces()
	if err != nil || len(nets) != 1 || nets[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("test requires isolated loopback")
	}
	ctx := t.Context()
	pg, err := sql.Open("pgx", "postgres://postgres@127.0.0.1/core_source_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err = pg.ExecContext(ctx, FactorSchema); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", "postgres://huetix_runtime@127.0.0.1/core_source_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secret := make([]byte, 32)
	store, err := coresources.New(db, secret)
	if err != nil {
		t.Fatal(err)
	}
	const username = "core-source-owner"
	const password = "owner-test-login-phrase"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(db, Config{Origin: testOrigin, Username: username, PasswordHash: string(hash), Sources: &NetworkSources{Key: secret, Core: store}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	service.Mount(router)
	browser := ownerTestBrowser{t: t, router: router}
	const path = "/api/admin/network-sources/bitcoin/core"
	browser.call(http.MethodGet, path, nil, "", 403)
	login := browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": username, "password": password}, testOrigin, 200)
	browser.call(http.MethodGet, path, nil, "", 403) // Cookie alone cannot read installation sources.
	browser.csrf = login.Data["csrf_token"].(string)
	first := browser.call(http.MethodGet, path, nil, "", 200)
	if first.Data["revision"] != float64(0) || first.Data["issuance_enabled"] != true {
		t.Fatal("current default source settings missing")
	}
	bad := gin.H{"revision": 0, "backup_enabled": false, "issuance_enabled": false, "primary": gin.H{"url": "https://127.0.0.1/rpc"}}
	browser.call(http.MethodPut, path, bad, testOrigin, 400)
	browser.call(http.MethodPost, path+"/check", gin.H{"revision": 0, "target": "primary", "endpoint": gin.H{"url": "https://127.0.0.1/rpc"}}, testOrigin, 400)
	good := gin.H{"revision": 0, "backup_enabled": true, "issuance_enabled": false,
		"primary": gin.H{"url": "https://core.gateway.org/rpc", "username": "scanner", "password": "synthetic-private-rpc-token"},
		"reserve": gin.H{"url": "https://backup.gateway.org/rpc"}}
	browser.call(http.MethodPut, path, good, "https://pay.example.org", 403)
	browser.call(http.MethodPut, path, good, testOrigin, 200)
	browser.call(http.MethodPut, path, good, testOrigin, 409)
	next := browser.call(http.MethodGet, path, nil, "", 200)
	if next.Data["revision"] != float64(1) || next.Data["issuance_enabled"] != false || next.Data["backup_enabled"] != true ||
		next.Data["state"] != "pending" || next.Data["checked_at"] != nil || strings.Contains(next.raw, "gateway.org") || strings.Contains(next.raw, "synthetic-private-rpc-token") {
		t.Fatal("unexpected saved settings readback")
	}
	// Simulate the existing cursor having passed its usual scanner checks. An
	// owner write that only toggles new sales cannot force checkout unavailability.
	if _, err := pg.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET checked_at=clock_timestamp() WHERE network='bitcoin:main'`); err != nil {
		t.Fatal(err)
	}
	fresh := browser.call(http.MethodGet, path, nil, "", 200).Data["checked_at"]
	if fresh == nil {
		t.Fatal("fixture freshness missing")
	}
	browser.call(http.MethodPut, path, gin.H{"revision": 1, "backup_enabled": true, "issuance_enabled": true}, testOrigin, 200)
	toggled := browser.call(http.MethodGet, path, nil, "", 200)
	if toggled.Data["revision"] != float64(2) || toggled.Data["issuance_enabled"] != true || toggled.Data["checked_at"] != fresh {
		t.Fatal("issuance-only write changed historical freshness")
	}

}
