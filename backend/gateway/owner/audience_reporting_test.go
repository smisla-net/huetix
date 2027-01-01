package owner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestWorkspaceAudienceMountedPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := isolatedDashboardPostgres(t, ctx)
	const project = "prj_aaaabbbbccccddddeeeeffff00001111"
	const foreign = "prj_0000bbbbccccddddeeeeffff00001111"
	const adminOrigin = "https://owner.example.test"
	const checkoutOrigin = "https://pay.example.test"
	const trade = "0123456789abcdef01"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(SchemaSQL + `
 DO $$BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='huetix_runtime') THEN CREATE ROLE huetix_runtime NOLOGIN; END IF;
 END$$;
 CREATE SCHEMA huetix_coss;
 CREATE SCHEMA huetix_utxo;
 CREATE TABLE huetix_m0.orders (trade_id text,project_id text,created_at timestamptz,expires_at timestamptz,
  status text,payment_url text,payable_raw numeric,method text);
 CREATE TABLE huetix_m0.payment_effects(project_id text,trade_id text);
 CREATE TABLE huetix_utxo.invoices(trade_id text,project_id text,created_at timestamptz,network text,method text,last_eligible_height bigint);
 CREATE TABLE huetix_utxo.cursor(network text,height bigint);
 CREATE TABLE huetix_utxo.observations(trade_id text,network text,txid text,vout bigint,block_time timestamptz);
 CREATE TABLE huetix_utxo.orphaned(trade_id text);
 CREATE TABLE huetix_utxo.callback_outbox(project_id text,trade_id text,network text,txid text,vout bigint);` + workspaceAudienceSchema)
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'n10-owner','Main'),($2,'other-owner','Other')`, project, foreign)
	exec(`INSERT INTO huetix_m0.orders VALUES ($1,$2,clock_timestamp()-interval '5 minutes',clock_timestamp()+interval '15 minutes',
  'waiting','https://pay.example.test/invoice',150,'usdt.bep20')`, trade, project)
	passwordHash, err := bcrypt.GenerateFromPassword([]byte("private-synthetic-owner-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(db, Config{Origin: adminOrigin, CheckoutOrigin: checkoutOrigin, Username: "n10-owner", PasswordHash: string(passwordHash)})
	if err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	service.Mount(engine)
	service.MountWorkspaceCheckoutReporting(engine, []netip.Prefix{netip.MustParsePrefix("192.0.2.20/32")}, true, true)
	var cookie *http.Cookie
	var csrf string
	call := func(method, host, path, body string, status int, setup func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, host+path, strings.NewReader(body))
		req.Header.Set("Accept", "application/json")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if host == adminOrigin {
			if method != http.MethodGet {
				req.Header.Set("Origin", adminOrigin)
			}
			if cookie != nil {
				req.AddCookie(cookie)
				req.Header.Set("X-Huetix-CSRF", csrf)
			}
		} else {
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Sec-Fetch-Dest", "empty")
			req.Header.Set("Origin", checkoutOrigin)
			req.Header.Set("Sec-CH-UA-Mobile", "?1")
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("CF-IPCountry", "DE")
			req.RemoteAddr = "192.0.2.20:50312"
			req.TLS = nil
		}
		if setup != nil {
			setup(req)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s status %d want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	decode := func(w *httptest.ResponseRecorder, out any) {
		t.Helper()
		var envelope struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.Code != 200 || json.Unmarshal(envelope.Data, out) != nil {
			t.Fatalf("invalid response: %s", w.Body)
		}
	}
	login := call(http.MethodPost, adminOrigin, "/api/auth/login", `{"username":"n10-owner","password":"private-synthetic-owner-password"}`, 200, nil)
	for _, c := range login.Result().Cookies() {
		if c.Value != "" && c.HttpOnly {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no owner session")
	}
	var auth struct {
		CSRF string `json:"csrf_token"`
	}
	decode(call(http.MethodGet, adminOrigin, "/api/auth/info", "", 200, nil), &auth)
	csrf = auth.CSRF
	if csrf == "" {
		t.Fatal("missing CSRF")
	}
	installPath := "/api/admin/workspace/audience-policy"
	projectPath := "/api/admin/workspace/projects/" + project + "/audience-policy"
	buyerPath := "/api/portal/checkout/" + trade + "/audience"
	call(http.MethodGet, checkoutOrigin, buyerPath, "", 204, nil)
	call(http.MethodPost, adminOrigin, installPath, `{"revision":0,"enabled":true,"proxy":"192.0.2.99","header":"CF-IPCountry"}`, 400, nil)
	call(http.MethodPost, adminOrigin, installPath, `{"revision":0,"enabled":true,"proxy":"192.0.2.20","header":"CF-IPCountry"}`, 200, nil)
	call(http.MethodPost, adminOrigin, projectPath, `{"revision":0,"mode":"both"}`, 200, nil)
	call(http.MethodGet, checkoutOrigin, buyerPath, "", 204, func(r *http.Request) { r.Header.Set("Sec-GPC", "1") })
	var permit struct {
		Ticket string `json:"ticket"`
	}
	decode(call(http.MethodGet, checkoutOrigin, buyerPath, "", 200, nil), &permit)
	if len(permit.Ticket) < 64 {
		t.Fatal("missing buyer opt-in ticket")
	}
	request := fmt.Sprintf(`{"ticket":%q,"consent":true}`, permit.Ticket)
	call(http.MethodPost, checkoutOrigin, buyerPath, strings.Replace(request, "true", "false", 1), 204, nil)
	call(http.MethodPost, checkoutOrigin, buyerPath, request, 204, func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example.test") })
	scalar := func(q string) int {
		t.Helper()
		var value int
		if err := db.QueryRowContext(ctx, q).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if scalar("SELECT count(*) FROM huetix_coss.audience_seen") != 0 {
		t.Fatal("recorded a denied checkout")
	}
	call(http.MethodPost, checkoutOrigin, buyerPath, request, 204, nil)
	call(http.MethodPost, checkoutOrigin, buyerPath, request, 204, func(r *http.Request) { r.Header.Set("CF-IPCountry", "US") })
	if scalar("SELECT count(*) FROM huetix_coss.audience_seen WHERE country='DE'") != 1 ||
		scalar("SELECT coalesce(sum(views),0) FROM huetix_coss.audience_weekly") != 2 {
		t.Fatal("one invoice must contribute once")
	}
	unauthorized := &workspaceAudience{service, []netip.Prefix{netip.MustParsePrefix("192.0.2.20/32")}}
	req := httptest.NewRequest(http.MethodPost, checkoutOrigin+buyerPath, nil)
	req.Header.Set("CF-IPCountry", "DE")
	req.RemoteAddr = "192.0.2.20:6710"
	if got := unauthorized.country(req, audiencePolicy{Proxy: "192.0.2.20", Header: "CF-IPCountry"}); got != "unknown" {
		t.Fatal("trusted header accepted on direct TLS")
	}

	week := audienceMonday(time.Now()).AddDate(0, 0, -14).Format(time.DateOnly)
	exec(`INSERT INTO huetix_coss.audience_seen(project_id,trade_id,first_at,issued_week,asset,country)
 SELECT $1,lpad('country'||i,18,'0'),$2::date+1,$2::date,'USDT','DE' FROM generate_series(1,20) i
 UNION ALL SELECT $1,lpad('small'||i,18,'0'),$2::date+1,$2::date,'USDC','DE' FROM generate_series(1,20) i`, project, week)
	exec(`INSERT INTO huetix_m0.payment_effects(project_id,trade_id)
 SELECT $1,lpad('country'||i,18,'0') FROM generate_series(1,10) i
 UNION ALL SELECT $1,lpad('small'||i,18,'0') FROM generate_series(1,9) i`, project)
	exec(`INSERT INTO huetix_coss.audience_weekly VALUES($1,$2,'country','DE',20),($1,$2,'device','mobile',20)`, project, week)
	if err = publishWorkspaceAudience(ctx, db, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	path := "/api/admin/projects/" + project + "/checkout-analytics/country?week=" + week
	pub := call(http.MethodGet, adminOrigin, path+"&asset=USDT", "", 200, nil)
	if pub.Header().Get(checkoutAnalyticsProjectHeader) != project || !bytes.Contains(pub.Body.Bytes(), []byte(`"booked_invoices":10`)) ||
		!bytes.Contains(pub.Body.Bytes(), []byte(`"checkout_ready_invoices":20`)) {
		t.Fatal(pub.Body.String())
	}
	small := call(http.MethodGet, adminOrigin, path+"&asset=USDC", "", 200, nil)
	if !bytes.Contains(small.Body.Bytes(), []byte(`"state":"not_published"`)) || !bytes.Contains(small.Body.Bytes(), []byte(`"cells":null`)) {
		t.Fatal(small.Body.String())
	}
	exec(`INSERT INTO huetix_m0.payment_effects VALUES($1,lpad('country11',18,'0'))`, project)
	if err = publishWorkspaceAudience(ctx, db, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if value := call(http.MethodGet, adminOrigin, path+"&asset=USDT", "", 200, nil); !bytes.Equal(value.Body.Bytes(), pub.Body.Bytes()) {
		t.Fatal("published snapshot overwritten")
	}
	call(http.MethodGet, adminOrigin, strings.Replace(path, project, foreign, 1)+"&asset=USDT", "", 404, nil)
	views := call(http.MethodGet, adminOrigin, "/api/admin/projects/"+project+"/checkout-analytics/audience?week="+week, "", 200, nil)
	if !bytes.Contains(views.Body.Bytes(), []byte(`"state":"available"`)) || !bytes.Contains(views.Body.Bytes(), []byte(`"mobile":20`)) {
		t.Fatal(views.Body.String())
	}
	call(http.MethodPost, adminOrigin, projectPath, `{"revision":2,"mode":"both","clear":true}`, 200, nil)
	call(http.MethodPost, checkoutOrigin, buyerPath, request, 204, nil)
	if scalar("SELECT count(*) FROM huetix_coss.audience_seen")+scalar("SELECT count(*) FROM huetix_coss.country_publications")+scalar("SELECT count(*) FROM huetix_coss.audience_weekly") != 0 {
		t.Fatal("purge leaked or admitted a stale consent ticket")
	}
}
