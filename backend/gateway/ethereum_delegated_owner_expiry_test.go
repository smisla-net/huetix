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
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"golang.org/x/crypto/bcrypt"
)

const (
	leaseA     = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	leaseB     = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	leaseAddrA = "0x1111111111111111111111111111111111111111"
	leaseAddrB = "0x2222222222222222222222222222222222222222"
	leaseRef   = "expired-delegated-proof"
)

type leaseRow struct {
	count  int
	values []driver.Value
}

func (r *leaseRow) Columns() []string { return make([]string, r.count) }
func (r *leaseRow) Close() error      { return nil }
func (r *leaseRow) Next(to []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(to, r.values)
	r.values = nil
	return nil
}
func leaseValues(x ...driver.Value) *leaseRow { return &leaseRow{len(x), x} }

// Only database/sql's in-process interface is exercised. This fixture has
// neither PostgreSQL nor a network transport and rejects any write/commit.
type leaseDB struct {
	t                                 *testing.T
	epochByWatch                      map[[2]string]string
	delegatedExpiry                   time.Time
	locks, missing, begins, rollbacks int
}

func (s *leaseDB) deny() error {
	s.t.Error("unexpected proof-lease SQL boundary")
	return errors.New("unexpected SQL")
}
func (s *leaseDB) Connect(context.Context) (driver.Conn, error) { return &leaseConn{fixture: s}, nil }
func (*leaseDB) Driver() driver.Driver                          { return nil }

type leaseConn struct {
	fixture *leaseDB
	active  bool
}

func (c *leaseConn) Prepare(string) (driver.Stmt, error) { return nil, c.fixture.deny() }
func (*leaseConn) Close() error                          { return nil }
func (c *leaseConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *leaseConn) BeginTx(_ context.Context, opt driver.TxOptions) (driver.Tx, error) {
	if c.active || opt.Isolation != driver.IsolationLevel(sql.LevelReadCommitted) || opt.ReadOnly {
		return nil, c.fixture.deny()
	}
	c.active = true
	c.fixture.begins++
	return c, nil
}
func (c *leaseConn) Commit() error { return c.fixture.deny() }
func (c *leaseConn) Rollback() error {
	if !c.active {
		return c.fixture.deny()
	}
	c.active = false
	c.fixture.rollbacks++
	return nil
}
func (c *leaseConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, c.fixture.deny()
}
func (c *leaseConn) QueryContext(_ context.Context, query string, a []driver.NamedValue) (driver.Rows, error) {
	s := c.fixture
	q := strings.Join(strings.Fields(query), " ")
	match := func(want ...any) bool {
		if len(want) != len(a) {
			return false
		}
		for i, v := range want {
			if a[i].Value != v {
				return false
			}
		}
		return true
	}
	switch {
	case q == "SELECT EXISTS(SELECT 1 FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2)" &&
		(match(leaseA, "fixture") || match(leaseB, "fixture") && !c.active):
		return leaseValues(true), nil
	case !c.active && strings.HasPrefix(q, "SELECT coalesce(a.recipient_hex,''),") &&
		strings.HasSuffix(q, "WHERE p.id=$1"):
		if match(leaseA) {
			return leaseValues(leaseAddrA, leaseAddrA, true), nil
		}
		if match(leaseB) {
			return leaseValues(leaseAddrB, leaseAddrB, true), nil
		}
	case !c.active && strings.HasPrefix(q, "SELECT EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch ") &&
		strings.Contains(q, "checked_epoch=$4") && len(a) == 4:
		method, mok := a[0].Value.(string)
		addr, aok := a[1].Value.(string)
		epoch, eok := a[3].Value.(string)
		if !mok || !aok || !eok || epoch == "" || (addr != leaseAddrA && addr != leaseAddrB) ||
			(method != ethrail.Native && method != ethrail.USDC) || strings.Contains(q, "native_code_epoch=$4") != (method == ethrail.Native) {
			return nil, s.deny()
		}
		return leaseValues(s.epochByWatch[[2]string{method, addr}] == epoch), nil
	case !c.active && !s.delegatedExpiry.IsZero() &&
		strings.HasPrefix(q, "SELECT EXISTS( SELECT r.recipient_display FROM huetix_m0.eth_delegated_enrollment e ") &&
		strings.Contains(q, "NOT w.held") && strings.Contains(q, "LIMIT $4") && !strings.Contains(q, "FOR UPDATE") &&
		match("delegated-expiry-a", leaseA, leaseAddrA, int64(delegatedPendingLimit), int64(199),
			s.delegatedExpiry.Add(-3*time.Minute).Unix(), s.delegatedExpiry.Add(-time.Second).Unix()):
		return leaseValues(true), nil
	case c.active && q == "SELECT current_eth_recipient,eth_callback_version FROM huetix_m0.projects WHERE id=$1 FOR UPDATE" && match(leaseA):
		s.locks++
		return leaseValues(leaseAddrA, int64(2)), nil
	case c.active && strings.HasPrefix(q, "SELECT trade_id,method,amount_policy,price_usd IS NOT NULL,") &&
		strings.HasSuffix(q, "FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2") && match(leaseA, leaseRef):
		s.missing++
		return &leaseRow{count: 5}, nil
	}
	return nil, s.deny()
}

func mountLeaseOwner(t *testing.T, db *sql.DB, rt *ethRuntime) func(method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	const password = "ephemeral-proof-expiry-fixture"
	pw, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://owner.example.org"
	h, err := NewHTTP(db, HTTPConfig{OwnerOrigin: origin, CheckoutOrigin: "https://pay.example.org", Username: "fixture", PasswordHash: string(pw),
		OwnerAssets: fstest.MapFS{"owner-cookie.html": {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)},
			"assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")}}}, PaymentServices{eth: rt})
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	var csrf string
	call := func(method, path, payload string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, strings.NewReader(payload))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		got := httptest.NewRecorder()
		h.ServeHTTP(got, req) // stock handler; no server, listener or sockets
		if got.Code != want {
			t.Fatalf("stock owner HTTP status %d, want %d", got.Code, want)
		}
		return got
	}
	login := call("POST", "/api/auth/login", `{"username":"fixture","password":"`+password+`"}`, 200)
	tokens := login.Result().Cookies()
	var session struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if len(tokens) != 1 || !tokens[0].Secure || !tokens[0].HttpOnly || json.Unmarshal(login.Body.Bytes(), &session) != nil || session.Data.CSRF == "" {
		t.Fatal("expected ordinary owner session")
	}
	cookie, csrf = tokens[0], session.Data.CSRF
	return call
}

func TestEthereumDelegatedProofLeaseExpiresAcrossOwnerQuote(t *testing.T) {
	t.Run("expires", func(t *testing.T) { delegatedProofLeaseOwnerQuote(t, false) })
	t.Run("renews_at_equality_with_same_route", func(t *testing.T) { delegatedProofLeaseOwnerQuote(t, true) })
}

func delegatedProofLeaseOwnerQuote(t *testing.T, renew bool) {
	t.Helper()
	const adminURL = "/api/admin/projects/"
	expiry := time.Now().UTC().Add(30 * time.Second)
	var clock atomic.Int64
	clock.Store(expiry.Add(-time.Nanosecond).UnixNano())
	d := &delegatedRuntime{now: func() time.Time { return time.Unix(0, clock.Load()) },
		active: map[string]string{leaseA: "delegated-expiry-a"}, certifiedUntil: expiry,
		fresh: map[string]delegatedReadyRoute{leaseA: {
			observed: expiry.Add(-time.Second),
			progress: ethdelegated.ScopedDiscoveryProgress{EnrollmentID: "delegated-expiry-a", ProjectID: leaseA, Recipient: leaseAddrA,
				Head: ethsource.Heads{Latest: ethsource.Header{Time: expiry.Add(-time.Second).Unix(), Height: 200},
					Finalized: ethsource.Header{Time: expiry.Add(-3 * time.Minute).Unix(), Height: 199}}},
		}}}
	sqlFixture := &leaseDB{t: t, delegatedExpiry: expiry}
	db := sql.OpenDB(sqlFixture)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	var cross atomic.Bool
	var quotes atomic.Int32
	rt := &ethRuntime{db: db, epoch: "ordinary-fixture", delegated: d,
		cfg: EthereumRuntimeConfig{Native: true, NativeIssuance: true, DelegatedSchema: true},
		// Non-nil to advertise the ordinary configured arm. If any code
		// calls this unavailable transport the test fails, it cannot dial.
		nativeSource: struct{ ethNativeSource }{},
		quoteNative: func(context.Context) (orderstore.TONQuote, error) {
			quotes.Add(1)
			if cross.CompareAndSwap(true, false) {
				d.mu.Lock()
				clock.Store(expiry.UnixNano())
				if renew {
					// Publish the same lease update as qualification, at the
					// old lease's exact deadline. Do not change route terms.
					d.certifiedUntil = d.now().Add(delegatedGateTTL)
				}
				d.mu.Unlock()
			}
			return orderstore.TONQuote{RateUSDPerAsset: "2000", SourceVersion: ethrail.NativeQuote, ObservedAt: time.Now()}, nil
		}}
	rt.setVerified(ethrail.Native, true)
	sqlFixture.epochByWatch = map[[2]string]string{{ethrail.Native, leaseAddrB}: rt.tokenEpoch(ethrail.Native)}
	call := mountLeaseOwner(t, db, rt)

	readiness := func(project string) owner.EthereumMethodState {
		t.Helper()
		got := call("GET", adminURL+project+"/ethereum-address", "", 200)
		var v struct{ Data owner.EthereumProjectState }
		if json.Unmarshal(got.Body.Bytes(), &v) != nil || v.Data.ProjectID != project || v.Data.ETH == nil || !v.Data.CallbackCompatible {
			t.Fatal("ordinary owner method readiness response")
		}
		return *v.Data.ETH
	}
	ready := owner.EthereumMethodState{IssuanceEnabled: true, ReceivingReady: true, QuoteReady: true}
	if readiness(leaseA) != ready || quotes.Load() != 1 {
		t.Fatal("A must actually be ready immediately before expiry")
	}
	// Make the next normal owner request hit its fixture quote while the
	// same exact route is still certified, then advance only the proof clock.
	rt.nativeCache.mu.Lock()
	rt.nativeCache.fetched = time.Time{}
	rt.nativeCache.mu.Unlock()
	cross.Store(true)
	if v := readiness(leaseA); v != (owner.EthereumMethodState{}) || quotes.Load() != 2 || clock.Load() != expiry.UnixNano() {
		t.Fatalf("A owner response stayed ready when quote completed at exact proof expiry: %+v", v)
	}
	if renew {
		if readiness(leaseA) != ready || readiness(leaseB) != ready || sqlFixture.begins != 0 {
			t.Fatal("only a fresh owner request may report the renewed A proof; ordinary B remains ready")
		}
		return
	}
	if readiness(leaseA) != (owner.EthereumMethodState{}) || readiness(leaseB) != ready {
		t.Fatal("expired A must stay closed; ordinary B must stay ready")
	}
	created := call("POST", adminURL+leaseA+"/payments", `{"external_order_id":"`+leaseRef+`","amount":"0.10","trade_type":"ethereum.eth","payment_contract":"ethereum-amount-v1"}`, 503)
	var body struct{ Error struct{ Code string } }
	if json.Unmarshal(created.Body.Bytes(), &body) != nil || body.Error.Code != "payment_not_ready" ||
		sqlFixture.begins != 2 || sqlFixture.rollbacks != 2 || sqlFixture.locks != 2 || sqlFixture.missing != 2 {
		t.Fatal("ordinary Create did not reach the expired scoped admission and refuse without writes")
	}
}

func TestEthereumOwnerReadinessRejectsReplacedOrdinaryEpoch(t *testing.T) {
	sqlFixture := &leaseDB{t: t}
	db := sql.OpenDB(sqlFixture)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	var replace atomic.Bool
	var quoteCalls atomic.Int32
	rt := &ethRuntime{db: db, epoch: "ordinary-source-fixture",
		cfg:          EthereumRuntimeConfig{USDC: true, USDCIssuance: true, Native: true, NativeIssuance: true},
		source:       &ethsource.Client{}, // no worker or external I/O
		nativeSource: struct{ ethNativeSource }{},
		quoteNative: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "2000", SourceVersion: ethrail.NativeQuote, ObservedAt: time.Now()}, nil
		}}
	rt.quoteUSDC = func(context.Context) (orderstore.TONQuote, error) {
		quoteCalls.Add(1)
		if replace.CompareAndSwap(true, false) {
			// Requalification changes the in-memory epoch before its watch
			// can commit new coverage, while this owner GET awaits a quote.
			rt.setVerified(ethrail.USDC, false)
			rt.setVerified(ethrail.USDC, true)
		}
		return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: ethrail.USDCQuote, ObservedAt: time.Now()}, nil
	}
	rt.setVerified(ethrail.USDC, true)
	rt.setVerified(ethrail.Native, true)
	aKey := [2]string{ethrail.USDC, leaseAddrA}
	old := rt.tokenEpoch(ethrail.USDC)
	sqlFixture.epochByWatch = map[[2]string]string{aKey: old, {ethrail.Native, leaseAddrB}: rt.tokenEpoch(ethrail.Native)}
	call := mountLeaseOwner(t, db, rt)
	get := func(project string) owner.EthereumProjectState {
		t.Helper()
		w := call("GET", "/api/admin/projects/"+project+"/ethereum-address", "", 200)
		var info struct{ Data owner.EthereumProjectState }
		if json.Unmarshal(w.Body.Bytes(), &info) != nil || info.Data.ProjectID != project ||
			!info.Data.CallbackCompatible || info.Data.USDC == nil || info.Data.ETH == nil {
			t.Fatal("expected authenticated stock project readiness")
		}
		return info.Data
	}
	ready := owner.EthereumMethodState{IssuanceEnabled: true, ReceivingReady: true, QuoteReady: true}
	wait := owner.EthereumMethodState{IssuanceEnabled: true}
	if *get(leaseA).USDC != ready || *get(leaseB).ETH != ready || quoteCalls.Load() != 1 {
		t.Fatal("A USDC and B ordinary ETH must be ready before the incident")
	}
	rt.usdcCache.mu.Lock()
	rt.usdcCache.fetched = time.Time{}
	rt.usdcCache.mu.Unlock()
	replace.Store(true)
	got := get(leaseA)
	newEpoch := rt.tokenEpoch(ethrail.USDC)
	if *got.USDC != wait || quoteCalls.Load() != 2 || newEpoch == "" || newEpoch == old {
		t.Fatalf("A USDC owner readiness survived the old epoch after quote: %+v", *got.USDC)
	}
	if *get(leaseA).USDC != wait || *get(leaseB).ETH != ready {
		t.Fatal("the old A watch must remain closed and unrelated B ready")
	}
	sqlFixture.epochByWatch[aKey] = newEpoch
	if *get(leaseA).USDC != ready || sqlFixture.begins != 0 {
		t.Fatal("only new watch evidence may restore A; owner readiness never writes")
	}
}
