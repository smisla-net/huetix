package owner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestCommonManualFiatOwnerAuthorityRefusesRevocationDuringStockLookup(t *testing.T) {
	const origin, buyer = "https://owner.example.org", "https://pay.example.org"
	const actor, project = "fixture-owner", "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, inTx := range []bool{false, true} {
		name := "response-side select"
		if inTx {
			name = "issuance transaction select"
		}
		t.Run(name, func(t *testing.T) {
			var s *Service
			var token string
			var lookups int
			d := &ownerFiatCreateConnector{query: func(transaction bool, args []driver.NamedValue) {
				t.Helper()
				lookups++
				if transaction != inTx || len(args) != 2 || args[0].Value != project || args[1].Value != actor {
					t.Fatal("stock ownership lookup lost its project, session actor, or transaction")
				}
				s.sessions.Revoke(token) // still return EXISTS=true from the same DB query
			}}
			db := sql.OpenDB(d)
			t.Cleanup(func() { _ = db.Close() })
			s, err = New(db, Config{Origin: origin, CheckoutOrigin: buyer, Username: actor, PasswordHash: string(hash), EnablePayments: true})
			if err != nil {
				t.Fatal(err)
			}
			if wrong, err := s.BindCommonManualFiatOwnerAuthority(db, buyer, buyer); wrong != nil || !errors.Is(err, ErrUnauthorized) {
				t.Fatal("issuer authority accepted the buyer origin")
			}
			a, err := s.BindCommonManualFiatOwnerAuthority(db, origin, buyer)
			if err != nil {
				t.Fatal(err)
			}
			token, err = s.sessions.Mint(actor)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, origin+"/api/admin/projects/"+project+"/payments/v2", nil)
			r.Header.Set("Origin", origin)
			r.Header.Set("X-Huetix-CSRF", s.csrf(token))
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
			var tx *sql.Tx
			if inTx {
				tx, err = db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
			}
			if err := a.Check(r.Context(), tx, r, project); !errors.Is(err, ErrUnauthorized) || lookups != 1 {
				t.Fatalf("revoked authority accepted the SELECT: err=%v lookups=%d", err, lookups)
			}
		})
	}
}

type ownerFiatCreateConnector struct {
	query func(bool, []driver.NamedValue)
}

func (d *ownerFiatCreateConnector) Connect(context.Context) (driver.Conn, error) {
	return &ownerFiatCreateConn{connector: d}, nil
}
func (d *ownerFiatCreateConnector) Driver() driver.Driver { return d }
func (*ownerFiatCreateConnector) Open(string) (driver.Conn, error) {
	return nil, errors.New("explicit connector required")
}

type ownerFiatCreateConn struct {
	connector *ownerFiatCreateConnector
	inTx      bool
}

func (*ownerFiatCreateConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected statement")
}
func (*ownerFiatCreateConn) Close() error { return nil }
func (*ownerFiatCreateConn) Begin() (driver.Tx, error) {
	return nil, errors.New("explicit transaction mode required")
}
func (c *ownerFiatCreateConn) BeginTx(_ context.Context, opt driver.TxOptions) (driver.Tx, error) {
	if opt.ReadOnly || opt.Isolation != driver.IsolationLevel(sql.LevelReadCommitted) || c.inTx {
		return nil, errors.New("wrong transaction")
	}
	c.inTx = true
	return c, nil
}
func (c *ownerFiatCreateConn) Rollback() error {
	c.inTx = false
	return nil
}
func (*ownerFiatCreateConn) Commit() error { return errors.New("no test write") }
func (c *ownerFiatCreateConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, "FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2") {
		return nil, errors.New("not a stock ownership query")
	}
	c.connector.query(c.inTx, args)
	return &ownerFiatCreateExists{}, nil
}

type ownerFiatCreateExists struct{ sent bool }

func (*ownerFiatCreateExists) Columns() []string { return []string{"exists"} }
func (*ownerFiatCreateExists) Close() error      { return nil }
func (r *ownerFiatCreateExists) Next(dst []driver.Value) error {
	if r.sent {
		return io.EOF
	}
	r.sent = true
	dst[0] = true
	return nil
}
