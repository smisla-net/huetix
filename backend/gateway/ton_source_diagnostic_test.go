package gateway

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"golang.org/x/crypto/bcrypt"
)

const (
	tonDiagnosticOwner = "https://owner.example.org"
	tonDiagnosticBuyer = "https://checkout.example.org"
	tonDiagnosticUser  = "fixture"
	tonDiagnosticPass  = "synthetic-owner-password"
	tonDiagnosticA     = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tonDiagnosticB     = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type tonDiagnosticDB struct{}

func (tonDiagnosticDB) Connect(context.Context) (driver.Conn, error) { return tonDiagnosticConn{}, nil }
func (tonDiagnosticDB) Driver() driver.Driver                        { return tonDiagnosticDriver{} }

type tonDiagnosticDriver struct{}

func (tonDiagnosticDriver) Open(string) (driver.Conn, error) { return tonDiagnosticConn{}, nil }

type tonDiagnosticConn struct{}

func (tonDiagnosticConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("the TON diagnostic fixture expects direct reads only")
}
func (tonDiagnosticConn) Close() error { return nil }
func (tonDiagnosticConn) Begin() (driver.Tx, error) {
	return nil, errors.New("the TON diagnostic fixture prohibits transactions")
}
func (tonDiagnosticConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "owner_username=$2") && len(args) == 2 && args[1].Value == tonDiagnosticUser {
		return &tonDiagnosticRows{values: []driver.Value{args[0].Value == tonDiagnosticA}}, nil
	}
	if len(args) != 1 || args[0].Value != tonDiagnosticA {
		return nil, errors.New("unexpected query or scope in TON diagnostic fixture")
	}
	switch {
	case strings.Contains(query, "w.method='usdt.ton'"):
		return &tonDiagnosticRows{values: []driver.Value{"fixture-jetton", "ready", true, true}}, nil
	case strings.Contains(query, "r.owner_raw"):
		return &tonDiagnosticRows{values: []driver.Value{"fixture-native", "fixture-address", "ready", true, true}}, nil
	default:
		return nil, errors.New("unexpected TON diagnostic query")
	}
}

type tonDiagnosticRows struct {
	values []driver.Value
}

func (r *tonDiagnosticRows) Columns() []string { return make([]string, len(r.values)) }
func (*tonDiagnosticRows) Close() error        { return nil }
func (r *tonDiagnosticRows) Next(out []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(out, r.values)
	r.values = nil
	return nil
}

func TestTONOwnerSourceDiagnosticIsAdditiveAndScoped(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte(tonDiagnosticPass), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(tonDiagnosticDB{})
	defer db.Close()
	assets := fstest.MapFS{
		"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
		"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture */")},
	}
	w := &Workers{db: db}
	if got := w.Payments().TONSourceMode; got != owner.TONSourceNotConfigured {
		t.Fatalf("default startup mode %q", got)
	}
	w.NoteTONSourceConfigurationRefused()
	if got := w.Payments().TONSourceMode; got != owner.TONSourceConfigurationRefused {
		t.Fatalf("refused startup mode %q", got)
	}
	if err := w.ConfigureTON(nil, nil); err != nil || w.Payments().TONSourceMode == owner.TONSourcePrimaryOnly {
		t.Fatal("construction without a source advertised primary-only")
	}
	refusedMode := w.Payments().TONSourceMode
	// The constructor does not make provider requests or mount a real secret.
	src, err := tonsource.NewClient(tonsource.Config{Endpoint: "https://synthetic.invalid/api/v3"})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := w.ConfigureTON(src, nil); err != nil {
		t.Fatal(err)
	}
	primary := w.Payments()
	if primary.TONSourceMode != owner.TONSourcePrimaryOnly || primary.TONReady == nil || primary.TONReady("fixture-native") {
		t.Fatal("an actual primary-only constructor result was mistaken for an observed account")
	}
	for _, tc := range []struct {
		name                                 string
		mode, wantMode                       owner.TONSourceMode
		enabledNative, enabledUSDT, observed bool
	}{
		{name: "missing", wantMode: owner.TONSourceNotConfigured},
		{name: "refused", mode: refusedMode, wantMode: owner.TONSourceConfigurationRefused},
		{name: "reject unknown wire value", mode: "synthetic-private-input", wantMode: owner.TONSourceNotConfigured},
		{name: "primary native configured but not verified", mode: primary.TONSourceMode, wantMode: owner.TONSourcePrimaryOnly, enabledNative: true},
		{name: "primary USDT observed with native issuance off", mode: primary.TONSourceMode, wantMode: owner.TONSourcePrimaryOnly, enabledUSDT: true, observed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quote := func(context.Context) (orderstore.TONQuote, error) {
				t.Fatal("readiness UI queried a quote or issued a payment")
				return orderstore.TONQuote{}, nil
			}
			p := PaymentServices{TONCatalog: true, TONSourceMode: tc.mode}
			if tc.enabledNative || tc.enabledUSDT {
				p.TONReady = func(account string) bool {
					return tc.observed && (account == "fixture-native" || account == "fixture-jetton")
				}
			}
			if tc.enabledNative {
				p.TONQuote = quote
			}
			if tc.enabledUSDT {
				p.TONUSDTQuote = quote
			}
			h, err := NewHTTP(db, HTTPConfig{OwnerOrigin: tonDiagnosticOwner, CheckoutOrigin: tonDiagnosticBuyer,
				Username: tonDiagnosticUser, PasswordHash: string(hash), OwnerAssets: assets}, p)
			if err != nil {
				t.Fatal(err)
			}
			request := func(verb, path, body, csrf string, cookie *http.Cookie) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(verb, tonDiagnosticOwner+path, strings.NewReader(body))
				r.Header.Set("Origin", tonDiagnosticOwner)
				if body != "" {
					r.Header.Set("Content-Type", "application/json")
				}
				if cookie != nil {
					r.AddCookie(cookie)
				}
				if csrf != "" {
					r.Header.Set("X-Huetix-CSRF", csrf)
				}
				out := httptest.NewRecorder()
				h.ServeHTTP(out, r)
				return out
			}
			login := request(http.MethodPost, "/api/auth/login",
				`{"username":"fixture","password":"synthetic-owner-password"}`, "", nil)
			var auth struct {
				Data struct {
					CSRF string `json:"csrf_token"`
				} `json:"data"`
			}
			cookies := login.Result().Cookies()
			if login.Code != http.StatusOK || len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly ||
				json.Unmarshal(login.Body.Bytes(), &auth) != nil || auth.Data.CSRF == "" {
				t.Fatal("stock owner login did not establish a real session")
			}
			cookie, csrf := cookies[0], auth.Data.CSRF
			for _, route := range []struct {
				suffix  string
				enabled bool
			}{{"/ton-address", tc.enabledNative}, {"/ton-usdt", tc.enabledUSDT}} {
				const prefix = "/api/admin/projects/"
				good := request(http.MethodGet, prefix+tonDiagnosticA+route.suffix, "", csrf, cookie)
				var wire struct {
					Data struct {
						Mode      owner.TONSourceMode `json:"ton_source_mode"`
						Reserve   string              `json:"reserve_status"`
						State     string              `json:"source_state"`
						Receiving *bool               `json:"receiving_ready"`
						Issuance  *bool               `json:"issuance_enabled"`
						Callback  *bool               `json:"callback_ton_compatible"`
					} `json:"data"`
				}
				state := "verifying"
				if tc.observed {
					state = "ready"
				}
				if good.Code != http.StatusOK || json.Unmarshal(good.Body.Bytes(), &wire) != nil ||
					wire.Data.Mode != tc.wantMode || wire.Data.Reserve != "not_configured" || wire.Data.State != state ||
					wire.Data.Receiving == nil || *wire.Data.Receiving != tc.observed ||
					wire.Data.Issuance == nil || *wire.Data.Issuance != route.enabled || wire.Data.Callback == nil || !*wire.Data.Callback ||
					strings.Contains(good.Body.String(), "synthetic-private-input") {
					t.Fatalf("unexpected scoped TON readiness on %s (status %d)", route.suffix, good.Code)
				}
				unauthed := request(http.MethodGet, prefix+tonDiagnosticA+route.suffix, "", "", nil)
				cookieOnly := request(http.MethodGet, prefix+tonDiagnosticA+route.suffix, "", "", cookie)
				foreign := request(http.MethodGet, prefix+tonDiagnosticB+route.suffix, "", csrf, cookie)
				if unauthed.Code != http.StatusForbidden || cookieOnly.Code != http.StatusForbidden || foreign.Code != http.StatusNotFound {
					t.Fatalf("diagnostic changed owner or project authorization on %s", route.suffix)
				}
				for _, denied := range []*httptest.ResponseRecorder{unauthed, cookieOnly, foreign} {
					if strings.Contains(denied.Body.String(), "ton_source_mode") || strings.Contains(denied.Body.String(), "reserve_status") {
						t.Fatal("diagnostic exposed metadata without owner/project authorization")
					}
				}
			}
			runtime := request(http.MethodGet, "/runtime", "", "", nil)
			if runtime.Code != http.StatusOK || strings.Contains(runtime.Body.String(), "ton_source_mode") ||
				strings.Contains(runtime.Body.String(), "reserve_status") {
				t.Fatal("public runtime payload changed")
			}
		})
	}
}
