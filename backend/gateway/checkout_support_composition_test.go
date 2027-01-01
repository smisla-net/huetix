package gateway

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/checkoutsupport"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"golang.org/x/crypto/bcrypt"
)

type supportInstallFixture struct {
	allowed               bool
	connections, closures atomic.Int32
}

func (c *supportInstallFixture) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.connections.Add(1)
	return &supportInstallConnection{fixture: c}, nil
}

func (c *supportInstallFixture) Driver() driver.Driver { return c }

func (c *supportInstallFixture) Open(string) (driver.Conn, error) {
	return nil, errors.New("test does not allow a fallback database connection")
}

type supportInstallConnection struct{ fixture *supportInstallFixture }

func (c *supportInstallConnection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("only one runtime admission query is modeled")
}

func (c *supportInstallConnection) Begin() (driver.Tx, error) {
	return nil, errors.New("runtime admission does not begin a transaction")
}

func (c *supportInstallConnection) Close() error { c.fixture.closures.Add(1); return nil }

func (c *supportInstallConnection) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(query, "huetix_checkout_support") || !strings.Contains(query, "pg_catalog.has_schema_privilege") ||
		!strings.Contains(query, "huetix_m0") || !strings.Contains(query, "session_replication_role") {
		return nil, errors.New("test accepted an unexpected query")
	}
	return &supportInstallRow{allowed: c.fixture.allowed}, nil
}

type supportInstallRow struct{ allowed, consumed bool }

func (*supportInstallRow) Columns() []string { return []string{"admitted"} }
func (*supportInstallRow) Close() error      { return nil }

func (r *supportInstallRow) Next(dest []driver.Value) error {
	if r.consumed {
		return io.EOF
	}
	r.consumed, dest[0] = true, r.allowed
	return nil
}

func TestCheckoutSupportOptionalCompositionOffAndSelected(t *testing.T) {
	ctx := t.Context()
	cfg := HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org"}
	payment := &supportInstallFixture{}
	db := sql.OpenDB(payment)
	defer db.Close()
	candidate := &supportInstallFixture{allowed: true}
	cfgStale := cfg
	cfgStale.CheckoutSupport = &CheckoutSupportWebAdmission{}
	off, err := OpenCheckoutSupportInstallation(ctx, db, cfgStale, false, candidate)
	if err != nil || off != nil || candidate.connections.Load() != 0 {
		t.Fatal("OFF cannot open a support pool")
	}
	offCfg, err := off.Select(db, cfgStale)
	if err != nil || offCfg.CheckoutSupport != nil || off.Close() != nil {
		t.Fatal("OFF must clear stale selection")
	}
	inactive, err := prepareCheckoutSupportComposition(offCfg, nil, nil)
	r := gin.New()
	inactive.mount(r)
	if err != nil || inactive != nil || inactive.buyerIngress() != nil || len(r.Routes()) != 0 {
		t.Fatal("both buyer and owner route sets must be OFF")
	}

	refused := &supportInstallFixture{}
	denied, err := OpenCheckoutSupportInstallation(ctx, db, cfg, true, refused)
	if err != errCheckoutSupportWebAdmission || denied != nil ||
		refused.connections.Load() != 1 || refused.closures.Load() != 1 || payment.connections.Load() != 0 {
		t.Fatal("refused PostgreSQL scope must close only the attempted support pool")
	}

	active, err := OpenCheckoutSupportInstallation(ctx, db, cfg, true, candidate)
	if err != nil || active == nil || active.pool == db || active.pool.Stats().MaxOpenConnections != 3 {
		t.Fatal("explicit dedicated bounded pool")
	}
	defer active.Close()
	selected, err := active.Select(db, cfg)
	if err != nil || selected.CheckoutSupport != active.admission {
		t.Fatal("selected authority lost")
	}
	wrong := cfg
	wrong.CheckoutOrigin = "https://other-pay.example.org"
	if unselected, err := active.Select(db, wrong); err != errCheckoutSupportWebAdmission || unselected.CheckoutSupport != nil {
		t.Fatal("mismatch may not transplant the selected pool")
	}
	orders := &orderstore.Store{DB: db, CheckoutOrigin: cfg.CheckoutOrigin}
	if missing, err := prepareCheckoutSupportComposition(selected, orders, nil); err != errCheckoutSupportWebAdmission || missing != nil {
		t.Fatal("missing stock owner service must not permit a partial buyer mount")
	}
	pw, err := bcrypt.GenerateFromPassword([]byte("fixture-owner-only"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal("fixture owner hash", err)
	}
	auth, err := owner.New(db, owner.Config{Origin: cfg.OwnerOrigin, CheckoutOrigin: cfg.CheckoutOrigin, EnablePayments: true,
		Username: "fixture", PasswordHash: string(pw)})
	if err != nil {
		t.Fatal("fixture stock owner", err)
	}
	// Real ordinary owner service, but no chat profile or support pool. Only
	// the nonfinancial authenticated status reads may exist in this profile.
	dark, err := prepareCheckoutSupportComposition(offCfg, orders, auth)
	if err != nil || dark == nil || dark.buyerIngress() != nil {
		t.Fatal("OFF status unexpectedly needs a buyer handler")
	}
	offRouter := gin.New()
	dark.mount(offRouter)
	offRoutes := offRouter.Routes()
	if len(offRoutes) != 1 || offRoutes[0].Method != http.MethodGet || offRoutes[0].Path != checkoutsupport.OperatorStatusRoute {
		t.Fatal("OFF must mount only the authenticated web support status")
	}
	statusPath := strings.Replace(checkoutsupport.OperatorStatusRoute, ":project_id", "prj_"+strings.Repeat("a", 32), 1)
	reqStatus := httptest.NewRequest(http.MethodGet, statusPath, nil)
	reqStatus.TLS, reqStatus.Host = &tls.ConnectionState{}, "owner.example.org"
	wStatus := httptest.NewRecorder()
	offRouter.ServeHTTP(wStatus, reqStatus)
	if wStatus.Code != http.StatusNotFound || wStatus.Body.Len() != 0 || payment.connections.Load() != 0 ||
		wStatus.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("OFF operator status must not reveal a scope without owner session and CSRF")
	}

	wrongDB := &orderstore.Store{DB: active.pool, CheckoutOrigin: cfg.CheckoutOrigin}
	if mismatch, err := prepareCheckoutSupportComposition(selected, wrongDB, auth); err != errCheckoutSupportWebAdmission || mismatch != nil {
		t.Fatal("support pool cannot become the payment reader")
	}
	joined, err := prepareCheckoutSupportComposition(selected, orders, auth)
	if err != nil || joined == nil || joined.buyerIngress() == nil {
		t.Fatal("eligible scope leaves both handler families prepared")
	}
	r = gin.New()
	r.Use(admitIngressWithCheckoutSupport(cfg.ProxyNetworks, joined.buyerIngress()))
	joined.mount(r)
	routes := map[string]bool{}
	for _, v := range r.Routes() {
		routes[v.Method+" "+v.Path] = true
	}
	for _, route := range []string{
		"POST " + checkoutSupportBase + ":trade_id/" + checkoutSupportOpenSuffix,
		"GET " + checkoutSupportBase + ":trade_id/" + checkoutSupportReadSuffix,
		"POST " + checkoutsupport.OperatorInboxRoute,
		"POST " + checkoutsupport.OperatorTranscriptRoute,
		"POST " + checkoutsupport.OperatorReplyRoute,
		"GET " + checkoutsupport.OperatorStatusRoute,
	} {
		if !routes[route] {
			t.Fatal("missing selected route", route)
		}
	}
	const telegramRoute = "/api/admin/projects/:project_id/checkout-support/telegram"
	if routes["GET "+telegramRoute] || routes["PUT "+telegramRoute] {
		t.Fatal("web support alone cannot mount Telegram configuration writes")
	}
	path := strings.Replace(checkoutsupport.OperatorInboxRoute, ":project_id", "prj_"+strings.Repeat("a", 32), 1)
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.TLS, req.Host = &tls.ConnectionState{}, "owner.example.org"
	req.Header.Set("Origin", cfg.OwnerOrigin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 404 || w.Body.Len() != 0 || payment.connections.Load() != 0 {
		t.Fatal("stock owner authentication is not optional at the mounted route")
	}
	if active.Close() != nil || candidate.closures.Load() != 1 {
		t.Fatal("close did not release dedicated pool")
	}
	if after, err := active.Select(db, cfgStale); err != errCheckoutSupportWebAdmission || after.CheckoutSupport != nil {
		t.Fatal("closed installation may not be selected")
	}
}
