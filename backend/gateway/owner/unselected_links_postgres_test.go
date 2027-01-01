package owner_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"golang.org/x/crypto/bcrypt"
)

func TestUnselectedLinksStockPostgres(t *testing.T) {
	const databaseName = "huetix_unselected_links_fixture"
	const marker = "huetix-test:unselected-links:isolated-v1"
	socket := os.Getenv("HUETIX_UNSELECTED_LINKS_SOCKET")
	if socket == "" {
		t.Skip("requires a marked disposable PostgreSQL database")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" || strings.ContainsAny(socket, " \r\n\t'\\") {
		t.Fatal("unsafe fixture socket")
	}
	ctx := t.Context()
	open := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, fmt.Sprintf("host=%s dbname=%s user=%s sslmode=disable", socket, databaseName, role))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		db.SetMaxIdleConns(0)
		var marked bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()=$2 AND inet_server_addr() IS NULL
 AND shobj_description(oid,'pg_database')=$3 FROM pg_database WHERE datname=current_database()`, role, databaseName, marker).Scan(&marked)
		if err != nil || !marked {
			t.Fatal("refusing an unmarked fixture", err)
		}
		return db
	}
	mig, runtime := open("huetix_migrate"), open("huetix_runtime")
	steps := append(gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true),
		gateway.USDCPreviewDebtMigration(), gateway.FixedFiatOffMigration(), gateway.FixedFiatReadDrainMigration(),
		gateway.FixedFiatManualIssueMigration(), gateway.FixedFiatManualCommonMigration())
	first := database.FreshInstalledTail{Steps: steps[:21], Checks: gateway.FixedFiatOffAppendChecks()}
	last := database.FreshInstalledTail{Steps: steps, Checks: gateway.FixedFiatManualCommonAppendChecks()}
	conn, err := mig.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = database.MigrateFreshWithUTXO(ctx, conn, "huetix_runtime", steps[:16], first, last, func(ctx context.Context, conn *sql.Conn) error {
		if err := utxo.InstallAutomatic(ctx, conn); err != nil {
			return err
		}
		if err := bscsettings.Install(ctx, conn); err != nil {
			return err
		}
		if err := networksettings.Install(ctx, conn); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, owner.WorkspaceSchema+owner.FactorSchema+owner.WorkspaceManualFiatSchema)
		return err
	})
	_ = conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, runtime, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := mig.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const username = "links-stock-owner"
	const password = "links-synthetic-password"
	const origin = "https://owner.example.org"
	const payOrigin = "https://pay.example.org"
	const liveAlias = "active-pay.example.net"
	const inactiveAlias = "old-pay.example.net"
	a, b, foreign := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32), "prj_"+strings.Repeat("c", 32)
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES ($1,$4,'Alpha'),($2,$4,'Beta'),($3,'different-owner','Foreign')`, a, b, foreign, username)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$2,100)`, "0x"+strings.Repeat("4", 40), a)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,1,'https://sink.example.net/order','fixture-test-only-key')`, a)
	exec(`UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, a, "0x"+strings.Repeat("4", 40))
	exec(`INSERT INTO huetix_coss.project_checkout_domains(host,project_id,active)
 VALUES ($1,$3,true),($2,$3,false),('outside.example.net',$4,true)`, liveAlias, inactiveAlias, a, foreign)
	link := func(tag, project, principal, reference string, alias any, minutes int, routes string) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.paylinks(id,project_id,owner_username,request_id,methods,fixed_amount,checkout_host,expires_at,routes,details)
 VALUES (repeat($1,64),$2,$3,repeat($1,32),'usdt.bep20','123.45',$4,clock_timestamp()+($5::int*interval '1 minute'),
 $6::jsonb,jsonb_build_object('reference',$7::text,'purpose','fixture-private-purpose','support','https://private.example.net/help'))`,
			tag, project, principal, alias, minutes, routes, reference)
	}
	link("1", a, username, "payable", liveAlias, 15, "{}")
	link("2", a, username, "expired", nil, -5, "{}")
	link("3", a, username, "selected", nil, 30, "{}")
	exec(`UPDATE huetix_m0.paylinks SET selected_method='usdt.bep20',selected_amount='123.45' WHERE id=repeat('3',64)`)
	link("4", a, username, "old-alias", inactiveAlias, 30, "{}")
	link("5", a, username, "cross-alias", "outside.example.net", 30, "{}")
	link("6", b, username, "no-recipient", nil, 30, "{}")
	link("7", foreign, "different-owner", "foreign-ref", nil, 30, "{}")
	link("8", a, username, "standalone", nil, 30, `{"usdt.bep20":"other"}`)
	link("9", a, username, "canonical", nil, 30, "{}")
	link("a", a, username, "untrusted-host", "pay.internal", 30, "{}")
	// Test stored corruption via a domain value normally excluded by owner controls.
	exec(`UPDATE huetix_coss.project_checkout_domains SET active=false WHERE host=$1`, liveAlias)
	exec(`INSERT INTO huetix_coss.project_checkout_domains(host,project_id,active) VALUES ('pay.internal',$1,true)`, a)

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	offerEnabled := true
	s, err := owner.New(runtime, owner.Config{Origin: origin, CheckoutOrigin: payOrigin, Username: username,
		PasswordHash: string(hash), EnablePayments: true, Sources: &owner.NetworkSources{Key: make([]byte, 32),
			OfferMethods: func(_ context.Context, methods []string) ([]string, error) {
				if offerEnabled {
					return methods, nil
				}
				return nil, nil
			}}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	s.Mount(router)
	staffKey := "hxview_" + strings.Repeat("8", 64)
	staffDigest := sha256.Sum256([]byte(staffKey))
	exec(`INSERT INTO huetix_coss.staff_access(id,project_id,issuer,label,digest,role)
 VALUES ('fixture-staff',$1,$2,'Fixture staff',$3,'viewer')`, a, username, staffDigest[:])
	var cookie *http.Cookie
	var csrf string
	request := func(path, body string, status int, access string) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		switch access {
		case "owner":
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		case "staff":
			req.Header.Set("Authorization", "Bearer "+staffKey)
		case "wrong-origin":
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
			req.Header.Set("Origin", payOrigin)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s returned %d, wanted %d: %s", path, w.Code, status, w.Body.Bytes())
		}
		if path == "/api/auth/login" {
			cookie = w.Result().Cookies()[0]
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("owner response must not be cached")
		}
		return w.Body.Bytes()
	}
	login := request("/api/auth/login", `{"username":"`+username+`","password":"`+password+`"}`, 200, "")
	var token struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(login, &token); err != nil || token.Data.CSRF == "" {
		t.Fatal("no owner CSRF", err)
	}
	csrf = token.Data.CSRF
	staffResponse := request("/api/portal/staff/orders", fmt.Sprintf(`{"key":%q}`, staffKey), 200, "")
	if !strings.Contains(string(staffResponse), `"role":"viewer"`) {
		t.Fatal("fixture must have real project staff access")
	}
	const list = "/api/admin/workspace/unselected-links"
	const confirm = list + "/confirm"
	response := string(request(list, `{}`, 200, "owner"))
	for _, want := range []string{"payable", "expired", "canonical", "no-recipient", `"amount":"123.45"`} {
		if !strings.Contains(response, want) {
			t.Fatalf("list omitted %q", want)
		}
	}
	for _, denied := range []string{strings.Repeat("1", 64), "checkout_url", "https://", "fixture-private-purpose", "foreign-ref", "standalone", "selected", "signing_key"} {
		if strings.Contains(response, denied) {
			t.Fatalf("list disclosed %q", denied)
		}
	}
	var page struct {
		Data struct {
			Items []struct {
				Reference  string `json:"reference"`
				CanConfirm bool   `json:"can_confirm"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(response), &page); err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Data.Items {
		switch item.Reference {
		case "payable", "expired", "old-alias", "cross-alias", "untrusted-host":
			if item.CanConfirm {
				t.Fatalf("unusable domain or expired link has actions: %s", item.Reference)
			}
		case "canonical":
			if !item.CanConfirm {
				t.Fatal("canonical link should offer confirmation")
			}
		}
	}
	request(list, fmt.Sprintf(`{"project":%q}`, foreign), 404, "owner")
	request(list, `{"offset":1000}`, 400, "owner")
	request(list, `{}`, 403, "staff")
	request(list, `{}`, 403, "wrong-origin")
	key := func(project, tag string) string {
		return fmt.Sprintf(`{"project":%q,"request_id":%q}`, project, strings.Repeat(tag, 32))
	}
	for _, tag := range []string{"1", "2", "3", "4", "5", "8"} {
		request(confirm, key(a, tag), 404, "owner")
	}
	request(confirm, key(foreign, "7"), 404, "owner")
	request(confirm, key(b, "6"), 409, "owner")
	request(confirm, key(a, "a"), 503, "owner")
	request(confirm, key(a, "9"), 403, "staff")
	request(confirm, key(a, "9"), 403, "wrong-origin")
	offerEnabled = false
	request(confirm, key(a, "9"), 409, "owner")
	offerEnabled = true
	checkURL := func(tag, base string) {
		t.Helper()
		confirmed := string(request(confirm, key(a, tag), 200, "owner"))
		if !strings.Contains(confirmed, base+"/pay/link/"+strings.Repeat(tag, 64)) {
			t.Fatal("confirm did not return the stored link on the checked domain")
		}
	}
	checkURL("9", payOrigin)
	exec(`UPDATE huetix_coss.project_checkout_domains SET active=false WHERE project_id=$1`, a)
	exec(`UPDATE huetix_coss.project_checkout_domains SET active=true WHERE host=$1`, liveAlias)
	checkURL("1", "https://"+liveAlias)
	exec(`UPDATE huetix_m0.paylinks SET selected_method='usdt.bep20',selected_amount='123.45' WHERE id=repeat('1',64)`)
	request(confirm, key(a, "1"), 404, "owner")
	exec(`UPDATE huetix_m0.paylinks SET expires_at=clock_timestamp() WHERE id=repeat('9',64)`)
	request(confirm, key(a, "9"), 404, "owner")
	var unchanged int
	if err := runtime.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.paylinks WHERE trade_id IS NOT NULL`).Scan(&unchanged); err != nil || unchanged != 0 {
		t.Fatal("reading or confirming assigned an invoice", err)
	}
}
