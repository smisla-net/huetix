package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"golang.org/x/crypto/bcrypt"
)

// Keep the existing report and CSV untouched; this explicit drift guard
// forces checkout analytics to review any change to the stock booked proof.
func TestCheckoutAnalyticsUsesExactBookedEvidence(t *testing.T) {
	evidence := func(q string) string {
		t.Helper()
		const from = "    LEFT JOIN LATERAL (\n"
		const to = "    ) evidence ON true"
		if strings.Count(q, from) != 1 || strings.Count(q, to) != 1 {
			t.Fatal("unexpected evidence join structure")
		}
		_, rest, _ := strings.Cut(q, from)
		body, _, found := strings.Cut(rest, to)
		if !found || strings.Count(body, "-- OPTIONAL_DELEGATED_EVIDENCE") != 1 {
			t.Fatal("lost optional delegated proof")
		}
		return body
	}
	if !strings.Contains(checkoutAnalyticsSQL, "SELECT o.project_id,o.trade_id") {
		t.Fatal("keep the materialized cohort scoped to stock invoice identity")
	}
	if evidence(checkoutAnalyticsSQL) != evidence(merchantReportSQL) {
		t.Fatal("checkout analytics and stock report must agree on authoritative booked evidence")
	}
	_, methods, ok := strings.Cut(checkoutAnalyticsSQL, "AND o.method IN (")
	if !ok {
		t.Fatal("missing Simple M0 method scope")
	}
	methods, _, ok = strings.Cut(methods, ")")
	if !ok {
		t.Fatal("malformed method scope")
	}
	if len(strings.Split(methods, ",")) != len(reportRails) {
		t.Fatal("checkout analytics method scope drift")
	}
	for method := range reportRails {
		if !strings.Contains(methods, "'"+method+"'") {
			t.Fatalf("missing verified method %q", method)
		}
	}
}

func TestCheckoutAnalyticsThroughOwnerHTTPAndPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	db := openCheckoutAnalyticsFixture(t, ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA huetix_m0;` + SchemaSQL + reportFixtureSQL + `
      ALTER TABLE huetix_m0.orders ADD COLUMN expires_at timestamptz NOT NULL,
          ADD COLUMN payment_url text NOT NULL;
      CREATE TABLE huetix_m0.callback_outbox(event_id text PRIMARY KEY, project_id text NOT NULL, trade_id text NOT NULL UNIQUE);
      CREATE TABLE huetix_m0.callback_delivery(event_id text PRIMARY KEY REFERENCES huetix_m0.callback_outbox(event_id), state text NOT NULL, delivered_at timestamptz);
    `)
	const username, password = "analytics-fixture-owner", "synthetic-analytics-only"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(db, Config{Origin: testOrigin, Username: username, PasswordHash: string(hash)})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	svc.Mount(router)
	browser := ownerTestBrowser{t: t, router: router}
	const base = "/api/admin/projects"
	const query = "?from=2024-08-01T00:00:00Z&to=2024-08-02T00:00:00Z"
	route := func(project string) string { return base + "/" + project + "/checkout-analytics" + query }
	browser.call(http.MethodGet, route("prj_"+strings.Repeat("a", 32)), nil, "", http.StatusForbidden)
	browser.csrf = browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": username, "password": password}, testOrigin, http.StatusOK).Data["csrf_token"].(string)
	a := browser.call(http.MethodPost, base, gin.H{"name": "checkout analytics A"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	b := browser.call(http.MethodPost, base, gin.H{"name": "checkout analytics B"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	foreign := "prj_" + strings.Repeat("f", 32)
	exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'different-owner','private fixture')", foreign)
	browser.call(http.MethodGet, route(foreign), nil, "", http.StatusNotFound)
	browser.call(http.MethodGet, route(a)+"&project_id="+b, nil, "", http.StatusBadRequest)
	browser.call(http.MethodGet, base+"/"+a+"/checkout-analytics?from=2024-01-01T00:00:00Z&to=2024-08-02T00:00:00Z", nil, "", http.StatusBadRequest)

	check := func(project string, elig, books, acks int64) {
		t.Helper()
		r := browser.call(http.MethodGet, route(project), nil, "", http.StatusOK)
		wire, err := json.Marshal(r.Data)
		if err != nil {
			t.Fatal(err)
		}
		var x checkoutAnalyticsData
		if err = json.Unmarshal(wire, &x); err != nil {
			t.Fatal(err)
		}
		if x.EligibleInvoices != elig || x.BookedInvoices != books || x.CallbackACKRecordedInvoices != acks ||
			x.CallbackACKNotRecordedInvoices != books-acks || x.CheckoutReady.State != "not_instrumented" || x.CheckoutReady.Count != nil ||
			x.CohortBasis != "invoice_created_at_utc" || x.Coverage != "simple_m0_locally_recorded_verified_booked_facts" ||
			x.From != "2024-08-01T00:00:00Z" || x.To != "2024-08-02T00:00:00Z" {
			t.Fatalf("unexpected checkout analytics: %s", wire)
		}
		if stamp, e := time.Parse(time.RFC3339Nano, x.AsOf); e != nil || stamp.IsZero() {
			t.Fatal("missing snapshot timestamp")
		}
		if !strings.Contains(string(wire), `"count":null`) || strings.Contains(string(wire), "trade_id") || strings.Contains(string(wire), "signed_body") {
			t.Fatal("unexpected personal or payment-link details in checkout analytics")
		}
	}
	check(a, 0, 0, 0)
	func() {
		merchantReportSlots <- struct{}{}
		defer func() { <-merchantReportSlots }()
		browser.call(http.MethodGet, route(a), nil, "", http.StatusServiceUnavailable)
	}()
	from := time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	order := func(project, letter, status string, seq int, at time.Time) string {
		t.Helper()
		id := fmt.Sprintf("%s%017d", letter, seq)
		exec(` INSERT INTO huetix_m0.orders(trade_id,project_id,method,status,payable_raw,created_at,expires_at,payment_url,token_contract,recipient)
          VALUES($1,$2,'usdt.bep20',$3,1000000000000000000,$4,$5,'https://pay.example.org/pay/checkout/'||$1,'contract',$2) `,
			id, project, status, at, at.Add(20*time.Minute))
		return id
	}
	proof := func(project, trade string, at time.Time) {
		t.Helper()
		exec(` INSERT INTO huetix_m0.payment_effects (event_id,project_id,trade_id,chain_id,tx_hash,ordinal)
          VALUES('event-'||$2,$1,$2,56,$2,0);
        `, project, trade)
		exec(` INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,recipient,raw_amount,block_time,state)
          VALUES(56,$2,0,'contract',$1,1000000000000000000,$3,'settled') `, project, trade, at.Unix())
		exec(` INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
          VALUES(56,$2,0,'booked',$1,$2,'event-'||$2) `, project, trade)
	}
	outbox := func(project, trade string) {
		t.Helper()
		exec(` INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id) VALUES ('event-'||$2,$1,$2) `, project, trade)
	}
	wait := order(a, "A", "waiting", 1, from)
	late := order(a, "A", "paid", 2, to.Add(-time.Minute))
	order(a, "A", "paid", 3, from.Add(time.Hour)) // Manual/no verified effect, never counts as booked.
	order(a, "A", "expired", 4, from.Add(time.Hour))
	order(a, "A", "cancelled", 5, from.Add(time.Hour))
	prior := order(a, "A", "paid", 6, from.Add(-time.Second))
	order(a, "A", "waiting", 7, to) // Exclusive end.
	isolated := order(b, "B", "paid", 1, from)
	proof(a, late, to.Add(time.Second))    // Later inclusion still credits the same created-at cohort.
	proof(a, prior, from.Add(time.Second)) // In-period inclusion is not cohort eligibility.
	proof(b, isolated, from.Add(time.Second))
	outbox(a, late)
	outbox(a, prior)
	outbox(b, isolated)
	exec("INSERT INTO huetix_m0.callback_delivery VALUES('event-'||$1,'delivered',$2)", isolated, from.Add(time.Minute))
	check(a, 5, 1, 0) // Frozen outbox but no delivery row yet.
	check(b, 1, 1, 1)
	exec("INSERT INTO huetix_m0.callback_delivery VALUES('event-'||$1,'retry',NULL)", late)
	check(a, 5, 1, 0)
	exec("UPDATE huetix_m0.callback_delivery SET state='delivered',delivered_at=$2 WHERE event_id='event-'||$1", late, to.Add(time.Minute))
	check(a, 5, 1, 1)
	check(a, 5, 1, 1)
	var effect, out int
	if err = db.QueryRowContext(ctx, ` SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
       (SELECT count(*) FROM huetix_m0.callback_outbox) `).Scan(&effect, &out); err != nil || effect != 3 || out != 3 {
		t.Fatal("read analytics mutated payments or callbacks")
	}
	// One lost frozen obligation is inconsistent, not a false zero or an ACK.
	exec("UPDATE huetix_m0.orders SET status='paid' WHERE trade_id=$1", wait)
	proof(a, wait, from.Add(time.Second))
	browser.call(http.MethodGet, route(a), nil, "", http.StatusServiceUnavailable)
	check(b, 1, 1, 1) // A's evidence failure does not break an unrelated cohort.
}

func openCheckoutAnalyticsFixture(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	sock := os.Getenv("HUETIX_CHECKOUT_ANALYTICS_FIXTURE_SOCKET")
	if sock == "" {
		t.Skip("requires marked disposable checkout analytics PostgreSQL 18.6 Unix socket")
	}
	clean, e := filepath.EvalSymlinks(sock)
	if e != nil || clean != sock || !filepath.IsAbs(sock) || filepath.Base(sock) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(sock)), "huetix-checkout-analytics-pg-") || strings.ContainsAny(sock, " \\':=\n\r\t") {
		t.Fatal("refusing non-isolated checkout analytics test socket")
	}
	db, e := database.Open(ctx, fmt.Sprintf("host=%s user=checkout_analytics_fixture_owner dbname=huetix_checkout_analytics_fixture sslmode=disable", sock))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = db.Close() })
	var marked bool
	if e = db.QueryRowContext(ctx, ` SELECT current_user='checkout_analytics_fixture_owner' AND
         inet_server_addr() IS NULL AND current_setting('server_version_num')='180006' AND
         shobj_description(oid,'pg_database')='huetix-test:checkout-analytics:isolated-v1'
         AND to_regnamespace('huetix_m0') IS NULL FROM pg_database WHERE datname=current_database() `).Scan(&marked); e != nil || !marked {
		t.Fatal("refusing unmarked or previously used checkout analytics fixture")
	}
	return db
}
