package owner

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// This checks mounted session/CSRF/project/commit boundaries. The embedded
// fake is a test recipient store, not a qualification of the live adapter.
func TestMountedTRONProjectSetup(t *testing.T) {
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated real PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(SchemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS huetix_m0.test_tron_setup(project_id text PRIMARY KEY,consent boolean NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	const address = "TMVQGm1qAQYVdetCeGRRkTWYYrLXuHK2HC"
	const raw = "417e5f4552091a69125d5dfcb7b8c2659029395bdf"
	var calls int
	cfg := &TRONProjectConfig{
		Get: func(ctx context.Context, p string) (TRONProjectState, error) {
			var consent bool
			err := db.QueryRowContext(ctx, "select consent from huetix_m0.test_tron_setup where project_id=$1", p).Scan(&consent)
			if err == sql.ErrNoRows {
				return TRONProjectState{ProjectID: p}, nil
			}
			return TRONProjectState{ProjectID: p, Address: address, AddressHex: raw, CallbackCompatible: consent, USDT: TRONMethodState{ReceivingReady: true, IssuanceEnabled: true, QuoteReady: true}}, err
		},
		Set: func(ctx context.Context, tx *sql.Tx, p, a string, enabled bool) error {
			calls++
			if a != raw {
				return ErrTRONAddressInvalid
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.test_tron_setup(project_id,consent) VALUES($1,$2) ON CONFLICT(project_id) DO UPDATE SET consent=EXCLUDED.consent`, p, enabled)
			return err
		},
	}
	const password = "synthetic-project-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	newOwner := func() *ownerTestBrowser {
		user, err := randomID("tron-owner-", 5)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := New(db, Config{Origin: testOrigin, Username: user, PasswordHash: string(hash), TRON: cfg})
		if err != nil {
			t.Fatal(err)
		}
		mux := gin.New()
		svc.Mount(mux)
		b := &ownerTestBrowser{router: mux, t: t}
		res := b.call("POST", "/api/auth/login", gin.H{"username": user, "password": password}, testOrigin, 200)
		b.csrf = res.Data["csrf_token"].(string)
		return b
	}
	a, b := newOwner(), newOwner()
	id := a.call("POST", "/api/admin/projects", gin.H{"name": "A"}, testOrigin, 201).Data["project_id"].(string)
	path := "/api/admin/projects/" + id + "/tron-address"
	payload := gin.H{"address": raw, "callback_contract": tronCallbackProfile}
	if got := a.call("GET", path, nil, testOrigin, 200); got.Data["address"] != "" {
		t.Fatal("invented recipient")
	}
	a.call("PUT", path, gin.H{"address": raw, "callback_contract": tronCallbackProfile, "project_id": id}, testOrigin, 400)
	a.call("PUT", path, gin.H{"address": raw}, testOrigin, 400)
	a.call("PUT", path, gin.H{"address": raw, "callback_contract": "epusdt-ton-memo-v1"}, testOrigin, 400)
	b.call("GET", path, nil, testOrigin, 404)
	b.call("PUT", path, payload, testOrigin, 404)
	a.call("PUT", path, payload, "https://wrong.example", 403)
	if calls != 0 {
		t.Fatalf("unauthorized calls reached setter: %v", calls)
	}
	if got := a.call("PUT", path, payload, testOrigin, 200); got.Data["project_id"] != id || got.Data["saved"] != true {
		t.Fatal("wrong receipt")
	}
	if got := a.call("GET", path, nil, testOrigin, 200); got.Data["address"] != address || got.Data["callback_compatible"] != true {
		t.Fatal("missing committed readback")
	}
}
