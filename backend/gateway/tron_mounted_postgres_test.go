package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
	"golang.org/x/crypto/bcrypt"
)

type mountedTRONSource struct {
	head      tron.Header
	events    map[string]tron.Event
	pageProbe func(method, recipient string, lo, hi int64, fingerprint string) (tron.Page, bool)
}

// The preview and solidified sources below are distinct views. An observed
// full-node event never appears in the settled-source fixture by implication.
type mountedTRONPreviewSource struct {
	event   tron.Event
	aChecks int
}

func (s *mountedTRONPreviewSource) PreviewMeasured(_ context.Context, method, recipient string, lo, hi int64) ([]tron.Event, int, error) {
	if recipient == s.event.To {
		s.aChecks++
	}
	if s.event.Method == method && s.event.To == recipient && lo <= s.event.TimeMS && s.event.TimeMS <= hi {
		return []tron.Event{s.event}, 6, nil
	}
	return nil, 1, nil
}
func (s *mountedTRONSource) Head(context.Context) (tron.Header, error) { return s.head, nil }
func (s *mountedTRONSource) HistoryPage(_ context.Context, method, address string, lo, hi int64, fingerprint string) (tron.Page, error) {
	a, e := tron.ParseAddress(address)
	if e != nil {
		return tron.Page{}, e
	}
	if s.pageProbe != nil {
		if out, ok := s.pageProbe(method, a.Hex, lo, hi, fingerprint); ok {
			return out, nil
		}
	}
	if v, ok := s.events[a.Hex]; ok && v.Method == method && lo <= v.TimeMS && v.TimeMS < hi {
		return tron.Page{TxIDs: []string{v.TxID}}, nil
	}
	return tron.Page{}, nil
}
func (s *mountedTRONSource) Resolve(_ context.Context, method, address, id string, _ tron.Header) (tron.Resolution, error) {
	a, e := tron.ParseAddress(address)
	if e != nil {
		return tron.Resolution{}, e
	}
	if v, ok := s.events[a.Hex]; ok && v.Method == method && v.TxID == id {
		return tron.Resolution{Events: []tron.Event{v}}, nil
	}
	return tron.Resolution{Reason: "no_payment"}, nil
}

// Mounted test only. Use a separate same-role pool for the scanner. The
// source arms the fault on its exact terminal page, after claim/head commits;
// no other goroutine runs this worker or uses this pool.
type mountedTRONForwardAckFault struct {
	driver.Connector
	armed atomic.Bool
	lost  atomic.Int32
}

type mountedTRONForwardAckConn struct {
	driver.Conn
	fault *mountedTRONForwardAckFault
}

type mountedTRONForwardAckTx struct {
	driver.Tx
	fault *mountedTRONForwardAckFault
}

func (f *mountedTRONForwardAckFault) Connect(ctx context.Context) (driver.Conn, error) {
	c, err := f.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &mountedTRONForwardAckConn{Conn: c, fault: f}, nil
}

func (c *mountedTRONForwardAckConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func (c *mountedTRONForwardAckConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func (c *mountedTRONForwardAckConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &mountedTRONForwardAckTx{Tx: tx, fault: c.fault}, nil
}

func (tx *mountedTRONForwardAckTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	if tx.fault.armed.CompareAndSwap(true, false) {
		tx.fault.lost.Add(1)
		return driver.ErrBadConn
	}
	return nil
}

func TestTRONMountedAAuthorizesAndCreditsOnlyItsProjectPG(t *testing.T) {
	migrateDSN, runtimeDSN := os.Getenv("HUETIX_TRON_TEST_MIGRATION_DSN"), os.Getenv("HUETIX_TRON_TEST_RUNTIME_DSN")
	if migrateDSN == "" || runtimeDSN == "" {
		t.Skip("needs disposable PostgreSQL and separate migration/runtime roles")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	open := func(s string) *sql.DB {
		db, e := database.Open(ctx, s)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	m, db := open(migrateDSN), open(runtimeDSN)
	for _, conn := range []*sql.DB{m, db} {
		var fixture bool
		if e := conn.QueryRowContext(ctx, `SELECT current_database()='tron_mount_fixture' AND coalesce(shobj_description(d.oid,'pg_database')='huetix-test:tron-off',false) FROM pg_database d WHERE d.datname=current_database()`).Scan(&fixture); e != nil || !fixture {
			t.Fatalf("refusing non-disposable mounted TRON database: %v", e)
		}
	}

	exec := func(q string, a ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, a...); e != nil {
			t.Fatal(e)
		}
	}
	var role string
	if e := db.QueryRowContext(ctx, "SELECT current_user").Scan(&role); e != nil {
		t.Fatal(e)
	}
	if e := database.Migrate(ctx, m, role, ExtendedRuntimeMigrations(true, true, true)); e != nil {
		t.Fatalf("migrate: %v", e)
	}
	var projects, tokens [2]string
	var addresses [2]tron.Address
	for k := range projects {
		b := string(rune('a' + k))
		projects[k] = "prj_" + strings.Repeat(b, 32)
		tokens[k] = "hxp1_" + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{byte(70 + k)}, 32))
		h := sha256.Sum256([]byte(tokens[k]))
		var e error
		addresses[k], e = tron.ParseAddress("41" + strings.Repeat(b, 40))
		if e != nil {
			t.Fatal(e)
		}
		exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')`, projects[k])
		exec(`INSERT INTO huetix_m0.merchant_credentials(id,project_id,label,token_hash,can_read,can_create) VALUES($1,$2,'fixture',$3,true,true)`, "key_"+strings.Repeat(b, 32), projects[k], h[:])
		exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,'https://merchant.example.org/callback',$2)`, projects[k], "fixture-different-secret-"+b)
		exec(`UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1`, projects[k])
	}
	src := &mountedTRONSource{head: tron.Header{Number: 100, TimeMS: time.Now().Add(-80 * time.Second).UnixMilli(), ID: strings.Repeat("a", 64)}, events: map[string]tron.Event{}}
	rt := &tronRuntime{db: db, src: src, cfg: TRONRuntimeConfig{Schema: true, USDTIssuance: true},
		quoteUSDT: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "1.0000", SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1", ObservedAt: time.Now()}, nil
		}}
	early := &mountedTRONPreviewSource{}
	rt.preview = &tronBuyerPreview{db: db, source: early}
	for k := range projects {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		if e = rt.setProjectTRON(ctx, tx, projects[k], addresses[k].Base58, true); e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
		if e = tx.Commit(); e != nil {
			t.Fatal(e)
		}
		if e = rt.initWatchOnce(ctx, tronrail.USDT); e != nil {
			t.Fatal(e)
		}
	}
	src.head = tron.Header{Number: 120, TimeMS: time.Now().Add(-2 * time.Second).UnixMilli(), ID: strings.Repeat("b", 64)}
	scanner := tronscan.NewWorker(db, src)
	rt.scanner = scanner
	for range 12 {
		if _, e := scanner.Step(ctx); e != nil {
			t.Fatal(e)
		}
	}
	hash, e := bcrypt.GenerateFromPassword([]byte("owner-local-fixture"), bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	assets := fstest.MapFS{
		"owner-cookie.html":               {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)},
		"assets/owner-cookie-Test1234.js": {Data: []byte("/* mounted fixture only */")},
	}
	cfg := HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org", Username: "owner", PasswordHash: string(hash), OwnerAssets: assets}
	mount := func(runtime *tronRuntime) *httptest.Server {
		t.Helper()
		h, err := NewHTTP(db, cfg, PaymentServices{tron: runtime})
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewTLSServer(h)
		t.Cleanup(server.Close)
		return server
	}
	server := mount(rt)
	var ownerCookie *http.Cookie
	var csrf string
	req := func(verb, path, token string, in map[string]string, expected int) map[string]any {
		t.Helper()
		var body bytes.Buffer
		if in != nil {
			if e := json.NewEncoder(&body).Encode(in); e != nil {
				t.Fatal(e)
			}
		}
		request, e := http.NewRequestWithContext(ctx, verb, server.URL+path, &body)
		if e != nil {
			t.Fatal(e)
		}
		request.Host = "pay.example.org"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "https://pay.example.org")
		if path == "/api/auth/login" || strings.HasPrefix(path, "/api/admin/") {
			request.Host = "owner.example.org"
			request.Header.Set("Origin", "https://owner.example.org")
			if ownerCookie != nil {
				request.AddCookie(ownerCookie)
				request.Header.Set("X-Huetix-CSRF", csrf)
			}
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		res, e := server.Client().Do(request)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if path == "/api/auth/login" && len(res.Cookies()) == 1 {
			ownerCookie = res.Cookies()[0]
		}
		var out struct {
			Data  map[string]any `json:"data"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decodeErr := json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != expected {
			t.Fatalf("%s %s: status %d want %d, code %s", verb, path, res.StatusCode, expected, out.Error.Code)
		}
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if expected == http.StatusServiceUnavailable && out.Error.Code != "payment_not_ready" {
			t.Fatal("new merchant intent did not report payment_not_ready")
		}
		return out.Data
	}
	const merchant = "/api/merchant/v1/order"
	intent := map[string]string{"external_order_id": "same-id", "trade_type": "usdt.trc20", "money": "0.10", "fiat": "USD", "payment_contract": "tron-amount-v1"}
	var trades [2]string
	for i := range trades {
		v := req(http.MethodPost, merchant, tokens[i], intent, http.StatusCreated)
		var ok bool
		trades[i], ok = v["trade_id"].(string)
		if !ok {
			t.Fatal("missing trade ID")
		}
		if v["network"] != "tron-mainnet" || v["address"] != addresses[i].Base58 || v["amount_raw"] != "100000" {
			t.Fatal("incorrect saved terms")
		}
		repeat := req(http.MethodPost, merchant, tokens[i], intent, http.StatusOK)
		if repeat["trade_id"] != trades[i] {
			t.Fatal("idempotent repeated create changed identity")
		}
		buy := req(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[i]}, http.StatusOK)
		if buy["actual_amount_raw"] != "100000" || buy["token"] != addresses[i].Base58 {
			t.Fatal("buyer required exact saved coordinates")
		}
	}
	if trades[0] == trades[1] {
		t.Fatal("projects shared a trade ID")
	}
	// Durable truth from the old scanner must not qualify an untested
	// replacement source. Give the new HTTP process no in-memory evidence.
	if ready, err := tronscan.Ready(ctx, db, tronrail.USDT, addresses[0].Hex, time.Now()); err != nil || !ready {
		t.Fatal("replacement precondition: old durable observation must be ready")
	}
	// The original worker commits only a prefix of the next forward
	// window. The already-issued orders and the completed older span stay.
	lo := src.head.TimeMS - 30000
	hi := lo + 1000
	const inherited = "original-worker-forward-prefix"
	oldSource := &mountedTRONSource{head: tron.Header{Number: 121, TimeMS: hi + 30000, ID: strings.Repeat("9", 64)}}
	oldSource.pageProbe = func(method, recipient string, start, end int64, fingerprint string) (tron.Page, bool) {
		if method == tronrail.USDT && recipient == addresses[0].Hex && start == lo && end == hi && fingerprint == "" {
			return tron.Page{Next: inherited}, true
		}
		return tron.Page{}, false
	}
	if _, err := m.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()
		WHERE (method,recipient_hex,lane)=($1,$2,'forward')`, tronrail.USDT, addresses[0].Hex); err != nil {
		t.Fatal(err)
	}
	oldWorker := tronscan.NewWorker(db, oldSource)
	var prefixSaved bool
	for range 16 {
		if _, err := oldWorker.Step(ctx); err != nil {
			t.Fatal("original worker could not save a physical forward prefix", err)
		}
		if err := db.QueryRowContext(ctx, `SELECT page_no=1 AND fingerprint=$3 AND page_lo=$4 AND page_hi=$5
			FROM huetix_m0.tron_scan_tracks WHERE (method,recipient_hex,lane)=($1,$2,'forward')`,
			tronrail.USDT, addresses[0].Hex, inherited, lo, hi).Scan(&prefixSaved); err != nil {
			t.Fatal("fixture inherited continuation read failed", err)
		}
		if prefixSaved {
			break
		}
	}
	if !prefixSaved {
		t.Fatal("original worker did not leave the exact inherited continuation")
	}

	replacement := &mountedTRONSource{
		head:   tron.Header{Number: 122, TimeMS: hi + 31000, ID: strings.Repeat("8", 64)},
		events: map[string]tron.Event{},
	}
	sawInherited := false
	replacement.pageProbe = func(method, recipient string, start, end int64, fingerprint string) (tron.Page, bool) {
		if method == tronrail.USDT && recipient == addresses[0].Hex && start == lo && end == hi && fingerprint == inherited {
			sawInherited = true
			return tron.Page{}, true
		}
		return tron.Page{}, false
	}
	config, err := pgx.ParseConfig(runtimeDSN)
	if err != nil {
		t.Fatal("fixture scanner connection configuration refused")
	}
	fault := &mountedTRONForwardAckFault{Connector: stdlib.GetConnector(*config)}
	scanDB := sql.OpenDB(fault)
	defer scanDB.Close()
	scanDB.SetMaxOpenConns(1)
	fresh := *rt
	fresh.src, fresh.scanner = replacement, tronscan.NewWorker(scanDB, replacement)
	server.Close()
	server = mount(&fresh)
	login := req(http.MethodPost, "/api/auth/login", "", map[string]string{"username": "owner", "password": "owner-local-fixture"}, http.StatusOK)
	csrf, _ = login["csrf_token"].(string)
	if csrf == "" || ownerCookie == nil {
		t.Fatal("missing owner authentication on restarted runtime")
	}
	projectPath := "/api/admin/projects/" + projects[0]
	checkReceiving := func(want bool) {
		t.Helper()
		state := req(http.MethodGet, projectPath+"/tron-address", "", nil, http.StatusOK)
		usdt, _ := state["usdt"].(map[string]any)
		if usdt["issuance_enabled"] != true || usdt["receiving_ready"] != want || usdt["quote_ready"] != want {
			t.Fatal("owner TRON read did not distinguish selection from freshly verified receiving")
		}
	}
	checkReceiving(false)
	newIntent := map[string]string{"external_order_id": "fresh-source-proof", "trade_type": "usdt.trc20", "money": "0.20", "fiat": "USD", "payment_contract": "tron-amount-v1"}
	req(http.MethodPost, merchant, tokens[0], newIntent, http.StatusServiceUnavailable)
	req(http.MethodGet, merchant+"?external_order_id=fresh-source-proof", tokens[0], nil, http.StatusNotFound)
	for i := range trades {
		replayed := req(http.MethodPost, merchant, tokens[i], intent, http.StatusOK)
		buyer := req(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[i]}, http.StatusOK)
		if replayed["trade_id"] != trades[i] || buyer["token"] != addresses[i].Base58 || buyer["status"] != float64(1) {
			t.Fatal("source requalification changed an old issued payment")
		}
	}

	// Recover the previous worker's inherited span. A terminal page from
	// the replacement must advance durable history, not admit new invoices.
	for range 16 {
		if _, err := fresh.scanner.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if sawInherited {
			break
		}
	}
	var inheritedCompleted bool
	if err := db.QueryRowContext(ctx, `SELECT w.frontier_ms=$3 AND t.cursor_ms=$3 AND t.fingerprint='' AND t.page_no=0
		FROM huetix_m0.tron_scan_watch w JOIN huetix_m0.tron_scan_tracks t USING (method,recipient_hex)
		WHERE (t.method,t.recipient_hex,t.lane)=($1,$2,'forward')`,
		tronrail.USDT, addresses[0].Hex, hi).Scan(&inheritedCompleted); err != nil || !sawInherited || !inheritedCompleted {
		t.Fatal("replacement did not preserve and finish the inherited span", err)
	}
	if ready, err := tronscan.Ready(ctx, db, tronrail.USDT, addresses[0].Hex, time.Now()); err != nil || !ready {
		t.Fatal("replacement witness requires fresh durable receiving readiness", err)
	}
	checkReceiving(false)
	req(http.MethodPost, merchant, tokens[0], newIntent, http.StatusServiceUnavailable)

	// A later genuinely empty span starts without a continuation on this
	// same worker and fully completes before the old snapshots are retired.
	for range 16 {
		if _, err := fresh.scanner.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if fresh.scanner.ObservedForward(tronrail.USDT, addresses[0].Hex) {
			break
		}
	}
	checkReceiving(true)
	created := req(http.MethodPost, merchant, tokens[0], newIntent, http.StatusCreated)
	if created["trade_id"] == trades[0] || created["address"] != addresses[0].Base58 || created["amount_raw"] != "200000" {
		t.Fatal("qualified replacement source did not restore ordinary issuance")
	}
	// Lose one genuinely committed forward ACK on the same already-qualified
	// B worker, then verify ordinary owner and merchant behavior before running
	// another scan. Nothing in the PG frontier or obligations is rolled back.
	nextHead := func(n, milliseconds int64, hash string) {
		t.Helper()
		timer := time.NewTimer(3100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			t.Fatal("fixture scanner head cache did not expire")
		}
		replacement.head = tron.Header{Number: n, TimeMS: milliseconds, ID: hash}
		if _, err := m.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp()
			WHERE (method,recipient_hex,lane)=($1,$2,'forward')`, tronrail.USDT, addresses[0].Hex); err != nil {
			t.Fatal(err)
		}
	}
	counts := func() (result [2]int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM huetix_m0.orders WHERE method='usdt.trc20'),
			(SELECT count(*) FROM huetix_m0.tron_amount_reservations WHERE method='usdt.trc20')`).Scan(&result[0], &result[1]); err != nil {
			t.Fatal("cannot read independent TRON invoice/reservation totals", err)
		}
		return result
	}
	beforeAckLoss := counts()
	lostLo := replacement.head.TimeMS - 30000
	lostHi := lostLo + 1000
	replacement.pageProbe = func(method, recipient string, start, end int64, fingerprint string) (tron.Page, bool) {
		if method == tronrail.USDT && recipient == addresses[0].Hex && start == lostLo && end == lostHi && fingerprint == "" {
			fault.armed.Store(true)
			return tron.Page{}, true
		}
		return tron.Page{}, false
	}
	nextHead(123, lostHi+30000, strings.Repeat("7", 64))
	var lostACK error
	for range 16 {
		_, lostACK = fresh.scanner.Step(ctx)
		if lostACK != nil || fault.lost.Load() != 0 {
			break
		}
	}
	if fault.lost.Load() != 1 || fault.armed.Load() || !errors.Is(lostACK, driver.ErrBadConn) {
		t.Fatal("exact forward COMMIT acknowledgement was not lost")
	}
	var durableCommit bool
	if err := db.QueryRowContext(ctx, `SELECT w.frontier_ms=$3 AND t.cursor_ms=$3 AND t.fingerprint='' AND t.page_no=0
		FROM huetix_m0.tron_scan_watch w JOIN huetix_m0.tron_scan_tracks t USING (method,recipient_hex)
		WHERE (t.method,t.recipient_hex,t.lane)=($1,$2,'forward')`,
		tronrail.USDT, addresses[0].Hex, lostHi).Scan(&durableCommit); err != nil || !durableCommit {
		t.Fatal("real forward COMMIT did not survive its lost acknowledgement", err)
	}
	if ready, err := tronscan.Ready(ctx, db, tronrail.USDT, addresses[0].Hex, time.Now()); err != nil || !ready {
		t.Fatal("lost ACK witness requires durable readiness", err)
	}
	checkReceiving(false)
	ackIntent := map[string]string{"external_order_id": "after-forward-ack-loss", "trade_type": "usdt.trc20", "money": "0.30", "fiat": "USD", "payment_contract": "tron-amount-v1"}
	req(http.MethodPost, merchant, tokens[0], ackIntent, http.StatusServiceUnavailable)
	req(http.MethodGet, merchant+"?external_order_id=after-forward-ack-loss", tokens[0], nil, http.StatusNotFound)
	if counts() != beforeAckLoss {
		t.Fatal("failed-closed forward ACK created an order or amount reservation")
	}

	replacement.pageProbe = nil
	nextHead(124, lostHi+31000, strings.Repeat("6", 64))
	for range 16 {
		if _, err := fresh.scanner.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if fresh.scanner.ObservedForward(tronrail.USDT, addresses[0].Hex) {
			break
		}
	}
	checkReceiving(true)
	req(http.MethodPost, merchant, tokens[0], ackIntent, http.StatusCreated)
	if after := counts(); after != [2]int{beforeAckLoss[0] + 1, beforeAckLoss[1] + 1} {
		t.Fatal("known fresh forward window did not restore one exact invoice and reservation")
	}
	t.Log("TRON_MOUNTED_FORWARD_ACK_LOSS_REFUSES_CREATE_UNTIL_OWN_KNOWN_FORWARD_WINDOW")

	src = replacement
	blockMS := time.Now().Add(time.Second).UnixMilli()
	src.head = tron.Header{Number: 160, TimeMS: blockMS + 35000, ID: strings.Repeat("c", 64)}
	event := func(i int) tron.Event {
		return tron.Event{Network: tronrail.Network, Method: tronrail.USDT, TxID: strings.Repeat("d", 64), Kind: "trc20_log",
			BlockID: strings.Repeat("e", 64), From: "41" + strings.Repeat("f", 40), To: addresses[i].Hex, AmountRaw: "100000", Index: i + 4, BlockNumber: 130, TimeMS: blockMS}
	}
	// Pre-final evidence: the mounted buyer sees its own hint, not the other
	// store's, while financial tables and HTTP payment statuses stay unchanged.
	early.event = event(0)
	early.event.TimeMS = time.Now().UnixMilli()
	rt.preview.step(ctx)
	rt.preview.step(ctx)
	for i := range projects {
		buy := req(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[i]}, http.StatusOK)
		if (buy["confirmation_state"] == "confirming") != (i == 0) || buy["status"] != float64(1) {
			t.Fatalf("preview isolation/status: %v", buy)
		}
	}
	var untouched bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM huetix_m0.tron_inbox) AND NOT EXISTS(SELECT FROM huetix_m0.payment_effects) AND NOT EXISTS(SELECT FROM huetix_m0.callback_outbox)`).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("preview wrote money or durable evidence: unchanged=%t err=%v", untouched, err)
	}
	// Force only A behind while B remains healthy. A cannot consume another
	// optional history lookup just because its checkout is being polled.
	var aFrontier int64
	if err := db.QueryRowContext(ctx, `SELECT frontier_ms FROM huetix_m0.tron_scan_watch WHERE method='usdt.trc20' AND recipient_hex=$1`, addresses[0].Hex).Scan(&aFrontier); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET frontier_ms=head_ms-61000 WHERE method='usdt.trc20' AND recipient_hex=$1`, addresses[0].Hex); err != nil {
		t.Fatal(err)
	}
	beforeA := early.aChecks
	rt.preview.step(ctx)
	rt.preview.step(ctx)
	blocked := req(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[0]}, http.StatusOK)
	if early.aChecks != beforeA || blocked["confirmation_state"] != nil {
		t.Fatalf("lagging finalized watch started optional RPC or kept hint: %v", blocked)
	}
	if _, err := m.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET frontier_ms=$2 WHERE method='usdt.trc20' AND recipient_hex=$1`, addresses[0].Hex, aFrontier); err != nil {
		t.Fatal(err)
	}
	early.event = tron.Event{}
	rt.preview.step(ctx)
	rt.preview.step(ctx)
	buy := req(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[0]}, http.StatusOK)
	if _, present := buy["confirmation_state"]; present {
		t.Fatal("lost source evidence did not clear preview")
	}
	for i := range projects {
		src.events[addresses[i].Hex] = event(i)
	}
	// Restart the worker before the new synthetic head; a live worker's
	// deliberately short in-memory header cache would otherwise still be
	// using the old head. Preserve and resume all PostgreSQL progress.
	scanner = tronscan.NewWorker(db, src)
	if _, e := m.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE lane='forward'`); e != nil {
		t.Fatal(e)
	}
	for range 20 {
		if _, e := scanner.Step(ctx); e != nil {
			t.Fatal(e)
		}
	}
	for i := range projects {
		ok, e := settlement.SettleTRONNext(ctx, db)
		if e != nil || !ok {
			t.Fatalf("settle A/B position %d: worked=%t err=%v", i, ok, e)
		}
		var mine, theirs bool
		if e = db.QueryRowContext(ctx, `SELECT
EXISTS(SELECT FROM huetix_m0.payment_effects WHERE project_id=$1 AND trade_id=$2 AND tron_event_index=$5),
EXISTS(SELECT FROM huetix_m0.payment_effects WHERE project_id=$3 AND trade_id=$4)`, projects[i], trades[i], projects[1-i], trades[1-i], i+4).Scan(&mine, &theirs); e != nil {
			t.Fatal(e)
		}
		if !mine || theirs != (i == 1) {
			t.Fatalf("project isolation failed at payment position %d", i)
		}
	}
	if again, e := settlement.SettleTRONNext(ctx, db); e != nil || again {
		t.Fatalf("replay changed ledger: worked=%t err=%v", again, e)
	}
	var effects, outbox, oldVersion int
	if e = db.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM huetix_m0.payment_effects),(SELECT count(*) FROM huetix_m0.callback_outbox),
(SELECT count(*) FROM huetix_m0.projects WHERE callback_version=1 AND tron_callback_version=2)`).Scan(&effects, &outbox, &oldVersion); e != nil {
		t.Fatal(e)
	}
	if effects != 2 || outbox != 2 || oldVersion != 2 {
		t.Fatalf("effects/outbox/old callback pointers: %d/%d/%d", effects, outbox, oldVersion)
	}
	// TRON allocation of v2 must not make the pre-existing shared callback UI
	// unable to rotate v1. New invoices must not use a stale TRON v2, while
	// the original paid order and frozen destination/key/body remain unchanged.
	frozen := func() []byte {
		t.Helper()
		var body []byte
		if e := db.QueryRowContext(ctx, `SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND key_version='2' AND destination='https://merchant.example.org/callback'`, trades[0]).Scan(&body); e != nil {
			t.Fatal(e)
		}
		return body
	}
	before := frozen()
	rotated := req(http.MethodPost, projectPath+"/callback", "", map[string]string{"destination": "https://merchant-rotated.example.org/callback", "signing_key": "fresh-fixture-signing-key"}, http.StatusOK)
	if rotated["version"] != float64(3) {
		t.Fatal("shared callback version did not skip over dedicated TRON version")
	}
	state := req(http.MethodGet, projectPath+"/tron-address", "", nil, http.StatusOK)
	if state["callback_compatible"] != false {
		t.Fatal("stale TRON callback advertised as ready")
	}
	repeat := req(http.MethodPost, merchant, tokens[0], intent, http.StatusOK)
	if repeat["trade_id"] != trades[0] || !bytes.Equal(before, frozen()) {
		t.Fatal("old order or frozen callback changed after rotation")
	}
}
