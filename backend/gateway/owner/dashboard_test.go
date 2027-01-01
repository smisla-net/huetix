package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"golang.org/x/crypto/bcrypt"
)

func TestOwnerDashboardThroughHTTPAndPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db := isolatedDashboardPostgres(t, ctx)
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(SchemaSQL + orderstore.SchemaSQL)

	const username, password = "dashboard-owner", "synthetic-dashboard-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(db, Config{Origin: testOrigin, Username: username, PasswordHash: string(hash)})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	service.Mount(router)
	browser := ownerTestBrowser{t: t, router: router}
	projects := "/api/admin/projects"
	unauth := browser.call(http.MethodGet, projects+"/prj_00000000000000000000000000000000/dashboard", nil, "", http.StatusForbidden)
	if unauth.Error.Code != "auth.session_expired" {
		t.Fatalf("anonymous dashboard: %s", unauth.raw)
	}
	browser.csrf = browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": username, "password": password}, testOrigin, http.StatusOK).Data["csrf_token"].(string)
	projectA := browser.call(http.MethodPost, projects, gin.H{"name": "A"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	projectB := browser.call(http.MethodPost, projects, gin.H{"name": "B"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	pathA, pathB := projects+"/"+projectA+"/dashboard", projects+"/"+projectB+"/dashboard"
	assertSummary := func(path string, total, waiting, paid, expired, cancelled float64, paidUSDT string) {
		t.Helper()
		response := browser.call(http.MethodGet, path, nil, "", http.StatusOK)
		want := map[string]any{
			"period": "all_time", "orders_total": total, "waiting_orders": waiting,
			"paid_orders": paid, "expired_orders": expired, "cancelled_orders": cancelled, "paid_usdt": paidUSDT,
		}
		if !reflect.DeepEqual(response.Data, want) {
			t.Fatalf("dashboard %s: got %s, want %v", path, response.raw, want)
		}
	}
	assertSummary(pathA, 0, 0, 0, 0, 0, "0.000000000000000000")
	assertSummary(pathB, 0, 0, 0, 0, 0, "0.000000000000000000")
	if got := browser.call(http.MethodGet, pathA+"?period=other", nil, "", http.StatusBadRequest); got.Error.Code != "invalid_request" {
		t.Fatalf("unsupported dashboard query: %s", got.raw)
	}

	const addressA, addressB = "0x1111111111111111111111111111111111111111", "0x2222222222222222222222222222222222222222"
	mustExec(`INSERT INTO huetix_m0.recipients (project_id,address) VALUES ($1,$2),($3,$4)`, projectA, addressA, projectB, addressB)
	mustExec(`INSERT INTO huetix_m0.callback_versions (project_id,version,destination,signing_key)
		VALUES ($1,1,'https://a.example.test','synthetic-fixture-key-a'),($2,1,'https://b.example.test','synthetic-fixture-key-b')`, projectA, projectB)
	insertOrder := func(project, address, external, status, amount string, expiresAt time.Time) {
		t.Helper()
		mustExec(`INSERT INTO huetix_m0.orders (trade_id, project_id, external_order_id, chain_id, token_contract,
			  recipient, payable_raw, price_usd, rate_usd_per_usdt, payable_usdt, amount_policy, quote_source_version,
			  quote_observed_at, payment_url, start_height, callback_version, created_at, expires_at, status)
			VALUES ($1 || $3,$1,$3,56,$4,$2,$5::numeric * 1000000000000000000,10,1,$5::numeric,
			        'legacy-half-up18','synthetic',$6::timestamptz - interval '2 hours',
			        'https://pay.example.test/payment',0,1,$6::timestamptz - interval '2 hours',$6,$7)`,
			project, address, external, orderstore.TokenContract, amount, expiresAt, status)
	}
	now := time.Now().UTC()
	elapsed, future := now.Add(-time.Hour), now.Add(time.Hour)
	insertOrder(projectA, addressA, "demo-42", "paid", "12.300000000000000001", elapsed)
	insertOrder(projectA, addressA, "another-paid", "paid", "0.000000000000000008", future)
	insertOrder(projectA, addressA, "active", "waiting", "29.76", future)
	insertOrder(projectA, addressA, "elapsed", "waiting", "29.76", elapsed)
	insertOrder(projectA, addressA, "expired", "expired", "29.76", elapsed)
	insertOrder(projectA, addressA, "cancelled", "cancelled", "29.76", elapsed)
	insertOrder(projectB, addressB, "demo-42", "paid", "12345.67", elapsed)
	assertSummary(pathA, 6, 1, 2, 2, 1, "12.300000000000000009")
	assertSummary(pathB, 1, 0, 1, 0, 0, "12345.670000000000000000")

	mustExec(`UPDATE huetix_m0.projects SET owner_username = 'other-owner' WHERE id = $1`, projectB)
	if got := browser.call(http.MethodGet, pathB, nil, "", http.StatusNotFound); got.Error.Code != "project_not_found" || got.Data != nil {
		t.Fatalf("foreign dashboard: %s", got.raw)
	}

	// Simulate dashboard storage unavailable while owner authentication and
	// project lookup continue working in the disposable database.
	mustExec(`ALTER TABLE huetix_m0.orders RENAME TO offline_orders`)
	if got := browser.call(http.MethodGet, pathA, nil, "", http.StatusServiceUnavailable); got.Error.Code != "owner_unavailable" || got.Data != nil {
		t.Fatalf("dashboard storage failure: %s", got.raw)
	}
	mustExec(`ALTER TABLE huetix_m0.offline_orders RENAME TO orders`)
	assertSummary(pathA, 6, 1, 2, 2, 1, "12.300000000000000009")

	// Hold the aggregate in PostgreSQL while an ordinary logout invalidates
	// the same session. The project ownership precheck can finish unblocked.
	waitCtx, stopWait := context.WithTimeout(ctx, 4*time.Second)
	defer stopWait()
	blocker, err := db.BeginTx(waitCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(waitCtx, `LOCK TABLE huetix_m0.orders IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := blocker.QueryRowContext(waitCtx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	waiting := browser.request(http.MethodGet, pathA, nil, "").WithContext(waitCtx)
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, waiting)
		result <- w
	}()
	for {
		var blocked bool
		err := db.QueryRowContext(waitCtx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid))
		)`, pid).Scan(&blocked)
		if err != nil {
			t.Fatalf("dashboard never waited for the PostgreSQL lock: %v", err)
		}
		if blocked {
			break
		}
		select {
		case w := <-result:
			t.Fatalf("dashboard returned %d before waiting for the PostgreSQL lock", w.Code)
		case <-time.After(10 * time.Millisecond):
		case <-waitCtx.Done():
			t.Fatal("dashboard never waited for the PostgreSQL lock")
		}
	}
	browser.call(http.MethodPost, "/api/auth/logout", nil, testOrigin, http.StatusOK)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-result:
		var response ownerTestResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusForbidden || response.Error.Code != "auth.session_expired" || response.Data != nil {
			t.Fatalf("dashboard after logout returned %d with %s", w.Code, w.Body.String())
		}
	case <-waitCtx.Done():
		t.Fatal("dashboard did not resume after releasing the PostgreSQL lock")
	}
}

func isolatedDashboardPostgres(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("set HUETIX_SIMPLE_M0_TEST_DSN to a disposable PostgreSQL cluster")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid disposable PostgreSQL DSN")
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = admin.Close() })
	name, err := randomID("m0_dashboard_", 8)
	if err != nil {
		t.Fatal(err)
	}
	identifier := pgx.Identifier{name}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+identifier); err != nil {
		t.Fatalf("create isolated PostgreSQL database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+identifier); err != nil {
			t.Errorf("remove isolated PostgreSQL database: %v", err)
		}
	})
	config.Database = name
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = db.Close() })
	return db
}
