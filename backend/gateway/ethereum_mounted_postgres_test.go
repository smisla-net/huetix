package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	receiver "github.com/smisla-net/huetix/tests/pilot/epusdt_receiver"
	"golang.org/x/crypto/bcrypt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

// ethereumFixturePG accepts no external DSN. Both roles must independently see
// a marked, exact-version disposable cluster before a fixture can issue any DDL.
func ethereumFixturePG(t *testing.T) (context.Context, *sql.DB, *sql.DB) {
	t.Helper()
	if os.Getenv("HUETIX_ETH_PG_FIXTURE") != "loopback-only-v1" {
		t.Skip("run python3 tests/eth-pilot/run.py in an isolated PostgreSQL container")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	t.Cleanup(cancel)
	open := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, "postgres://"+role+"@127.0.0.1:5432/huetix_ethereum_fixture?sslmode=disable")
		if err != nil {
			t.Fatal("open isolated PostgreSQL:", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var marked bool
		err = db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_setting('server_version_num')='180006'
          AND current_database()='huetix_ethereum_fixture' AND inet_server_addr()='127.0.0.1'::inet
          AND coalesce(shobj_description(d.oid,'pg_database')='huetix-test:ethereum:isolated-v1',false)
          FROM pg_database d WHERE d.datname=current_database()`, role).Scan(&marked)
		if err != nil || !marked {
			t.Fatalf("refusing unmarked, wrong role/version or non-loopback Ethereum fixture: %v", err)
		}
		return db
	}
	return ctx, open("eth_fixture_migrate"), open("eth_fixture_runtime")
}

func TestEthereumIsolatedPG18Fixture(t *testing.T) {
	ctx, migrate, db := ethereumFixturePG(t)
	// Exercise the previously supported combined profile as the actual baseline,
	// not as an ETH migration/receiver/ready claim.
	if err := database.Migrate(ctx, migrate, "eth_fixture_runtime", ExtendedRuntimeMigrations(true, true, true)); err != nil {
		t.Fatal("migrate previous stock profile:", err)
	}

	previous := ExtendedRuntimeMigrations(true, true, true)
	next := EthereumRuntimeMigrations(true, true, true, true)
	if len(previous) != 13 || len(next) != 14 {
		t.Fatalf("unexpected migration lengths: %d -> %d", len(previous), len(next))
	}
	if err := database.Migrate(ctx, migrate, "eth_fixture_runtime", next); err != nil {
		t.Fatalf("apply Ethereum migration: %v", err)
	}
	if err := database.Migrate(ctx, migrate, "eth_fixture_runtime", next); err != nil {
		t.Fatalf("replay Ethereum migration: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.eth_scan_watch").Scan(&n); err != nil || n != 0 {
		t.Fatalf("empty new scope: rows=%d err=%v", n, err)
	}
}

// Synthetic provider transport only. The scanner under test must fetch the actual
// filtered logs and matching receipt through its normal ethsource.Client.
type ethereumFixtureRPC struct {
	inclusion, receipts atomic.Int64
	unfinalized         atomic.Bool
	origin              int64
	recipient           string
}

func ethFixtureHash(n int64) string { return fmt.Sprintf("0x%064x", n) }
func (f *ethereumFixtureRPC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID     int
		Method string
		Params []json.RawMessage
	}
	if r.Method != "POST" || json.NewDecoder(io.LimitReader(r.Body, 32768)).Decode(&q) != nil {
		http.Error(w, "malformed fixture RPC", 400)
		return
	}
	inc := f.inclusion.Load()
	block := func(i int64) map[string]any {
		ts := f.origin + (i-105)*12
		if i >= 107 && inc != 0 {
			ts = inc + i - 107
		}
		return map[string]any{"number": fmt.Sprintf("0x%x", i), "hash": ethFixtureHash(i), "timestamp": fmt.Sprintf("0x%x", ts)}
	}
	log := map[string]any{"blockNumber": "0x6b", "blockHash": ethFixtureHash(107), "transactionHash": ethFixtureHash(789), "transactionIndex": "0x2", "logIndex": "0x5",
		"address": ethrail.USDTContract, "removed": false, "data": ethFixtureHash(100000), "topics": []string{ethsource.Transfer, "0x" + strings.Repeat("0", 24) + strings.Repeat("3", 40), "0x" + strings.Repeat("0", 24) + f.recipient[2:]}}
	var result any
	switch q.Method {
	case "eth_chainId":
		result = "0x1"
	case "eth_call":
		result = ethFixtureHash(6)
	case "eth_getBlockByNumber":
		var tag string
		var full bool
		if len(q.Params) != 2 || json.Unmarshal(q.Params[0], &tag) != nil || json.Unmarshal(q.Params[1], &full) != nil || full {
			http.Error(w, "full block not allowed in token-only mode", 400)
			return
		}
		var n int64
		switch tag {
		case "latest":
			n = 105
			if inc != 0 {
				n = 109
			}
		case "finalized":
			n = 100
			if inc != 0 && !f.unfinalized.Load() {
				n = 108
			}
		default:
			var err error
			n, err = strconv.ParseInt(tag, 0, 64)
			if err != nil {
				http.Error(w, "invalid height", 400)
				return
			}
		}
		result = block(n)
	case "eth_getLogs":
		var in struct {
			FromBlock, ToBlock string
			Address            []string
			Topics             []json.RawMessage
		}
		if len(q.Params) != 1 || json.Unmarshal(q.Params[0], &in) != nil || len(in.Topics) != 3 || len(in.Address) != 1 || in.Address[0] != ethrail.USDTContract {
			http.Error(w, "unscoped filter", 400)
			return
		}
		var tos []string
		var sig string
		if json.Unmarshal(in.Topics[2], &tos) != nil || json.Unmarshal(in.Topics[0], &sig) != nil || sig != ethsource.Transfer || len(tos) == 0 {
			http.Error(w, "wrong event filter", 400)
			return
		}
		lo, e1 := strconv.ParseInt(in.FromBlock, 0, 64)
		hi, e2 := strconv.ParseInt(in.ToBlock, 0, 64)
		if e1 != nil || e2 != nil || hi < lo || hi > 109 {
			http.Error(w, "unbounded logs", 400)
			return
		}
		rows := []any{}
		for _, to := range tos {
			if inc != 0 && lo <= 107 && hi >= 107 && to == "0x"+strings.Repeat("0", 24)+f.recipient[2:] {
				rows = append(rows, log)
			}
		}
		result = rows
	case "eth_getTransactionReceipt":
		var tx string
		if inc == 0 || len(q.Params) != 1 || json.Unmarshal(q.Params[0], &tx) != nil || tx != ethFixtureHash(789) {
			http.Error(w, "unknown receipt", 400)
			return
		}
		f.receipts.Add(1)
		result = map[string]any{"status": "0x1", "transactionHash": tx, "blockHash": ethFixtureHash(107), "blockNumber": "0x6b", "transactionIndex": "0x2", "logs": []any{log}}
	default:
		http.Error(w, "unsupported fixture RPC", 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
}

// Only endpoint resolution is replaced: the gateway leases real frozen outbox
// bytes, sends via TLS to the isolated signed merchant, and persists its ACK.
type ethFixtureMerchantTransport struct {
	shop     *httptest.Server
	dest     string
	previous []byte
	attempts int
}

func (s *ethFixtureMerchantTransport) Send(ctx context.Context, m delivery.Message) delivery.Result {
	if m.Destination != s.dest {
		return delivery.PolicyFailure
	}
	if s.previous != nil && !bytes.Equal(s.previous, m.Body) {
		return delivery.Rejected
	}
	s.previous = bytes.Clone(m.Body)
	req, e := http.NewRequestWithContext(ctx, "POST", s.shop.URL+"/callback", bytes.NewReader(m.Body))
	if e != nil {
		return delivery.TransportFailure
	}
	req.Header.Set("Content-Type", "application/json")
	r, e := s.shop.Client().Do(req)
	if e != nil {
		return delivery.TransportFailure
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return delivery.Rejected
	}
	s.attempts++
	if s.attempts == 1 {
		return delivery.TransportFailure
	} // merchant committed; first ACK is lost
	return delivery.ACK
}

func TestEthereumUSDTMountedPaymentPG(t *testing.T) { runEthereumUSDTMounted(t, nil) }

func runEthereumUSDTMounted(t *testing.T, capture *projectCaptureFixture) {
	ctx, m, db := ethereumFixturePG(t)
	base := EthereumRuntimeMigrations(true, true, true, true)
	if capture != nil {
		base = EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	}
	if err := database.Migrate(ctx, m, "eth_fixture_runtime", base); err != nil {
		t.Fatal(err)
	}
	shops, e := database.Open(ctx, "host=/tmp port=5544 user=eth_fixture_shop dbname=eth_shop sslmode=disable")
	if e != nil {
		t.Fatal(e)
	}
	defer shops.Close()
	if e = receiver.InstallIsolatedEthereumMerchant(ctx, shops); e != nil {
		t.Fatal("isolated merchant:", e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	const dest = "https://merchant.example.org/callback"
	var projects, tokens, keys, recips [2]string
	for i := range projects {
		b := string(rune('a' + i))
		projects[i] = "prj_" + strings.Repeat(b, 32)
		keys[i] = "fixture-different-secret-" + b
		recips[i] = "0x" + strings.Repeat(strconv.Itoa(i+1), 40)
		tokens[i] = "hxp1_" + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{byte(80 + i)}, 32))
		h := sha256.Sum256([]byte(tokens[i]))
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')", projects[i])
		exec("INSERT INTO huetix_m0.merchant_credentials(id,project_id,label,token_hash,can_read,can_create) VALUES($1,$2,'fixture',$3,true,true)", "key_"+strings.Repeat(b, 32), projects[i], h[:])
		exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)", projects[i], dest, keys[i])
		exec("UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1", projects[i])
	}
	if capture != nil {
		capture.configure(t, ctx, m, db, projects)
	}
	rpc := &ethereumFixtureRPC{origin: time.Now().Unix() - 3, recipient: recips[0]}
	node := httptest.NewServer(rpc)
	defer node.Close()
	config := filepath.Join(t.TempDir(), "rpc")
	if e = os.WriteFile(config, []byte(node.URL), 0600); e != nil {
		t.Fatal(e)
	}
	newWorkers := func() *Workers {
		t.Helper()
		w, err := NewWorkers(db, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = w.ConfigureEthereum(EthereumRuntimeConfig{Schema: true, USDTIssuance: true, SourceFile: config}); err != nil {
			t.Fatal(err)
		}
		w.eth.quote = func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "1.00", SourceVersion: "coinbase-exchange-usdt-usd-ticker-v1", ObservedAt: time.Now()}, nil
		}
		return w
	}
	workers := newWorkers()
	password := []byte("only-disposable-ethereum-fixture")
	pw, e := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	assets := fstest.MapFS{"owner-cookie.html": {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)}, "assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")}}
	h, e := NewHTTP(db, HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org", Username: "owner", PasswordHash: string(pw), OwnerAssets: assets}, workers.Payments())
	if e != nil {
		t.Fatal(e)
	}
	web := httptest.NewTLSServer(h)
	defer web.Close()
	var cookie *http.Cookie
	var csrf string
	request := func(method, path, token string, body map[string]string, want int) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(body)
		if method == "GET" {
			payload = nil
		}
		req, e := http.NewRequestWithContext(ctx, method, web.URL+path, bytes.NewReader(payload))
		if e != nil {
			t.Fatal(e)
		}
		req.Host = "pay.example.org"
		if strings.HasPrefix(path, "/api/admin/") || strings.HasPrefix(path, "/api/auth/") {
			req.Host = "owner.example.org"
			if cookie != nil {
				req.AddCookie(cookie)
				req.Header.Set("X-Huetix-CSRF", csrf)
			}
		}
		req.Header.Set("Origin", "https://"+req.Host)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, e := web.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var out struct {
			Data  map[string]any
			Error struct{ Code string }
		}
		if e = json.NewDecoder(res.Body).Decode(&out); e != nil {
			t.Fatal(e)
		}
		if res.StatusCode != want {
			t.Fatalf("%s %s: got %d (%s), want %d", method, path, res.StatusCode, out.Error.Code, want)
		}
		if path == "/api/auth/login" && len(res.Cookies()) == 1 {
			cookie = res.Cookies()[0]
		}
		return out.Data
	}
	const modeField = "ethereum_token_source_mode"
	ethSetupPath := func(project string) string { return "/api/admin/projects/" + project + "/ethereum-address" }
	if request("GET", ethSetupPath(projects[0]), tokens[0], nil, 403)[modeField] != nil ||
		request("GET", ethSetupPath(projects[1]), tokens[1], nil, 403)[modeField] != nil {
		t.Fatal("business credential disclosed owner-only token source mode")
	}
	login := request("POST", "/api/auth/login", "", map[string]string{"username": "owner", "password": string(password)}, 200)
	csrf, _ = login["csrf_token"].(string)
	if csrf == "" || cookie == nil {
		t.Fatal("missing owner auth")
	}
	foreignProject := "prj_" + strings.Repeat("f", 32)
	exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'different-owner','fixture')", foreignProject)
	if request("GET", ethSetupPath(foreignProject), "", nil, 404)[modeField] != nil {
		t.Fatal("foreign project disclosed token source mode")
	}
	for i, p := range projects {
		state := request("GET", ethSetupPath(p), "", nil, 200)
		usdt, ok := state["usdt"].(map[string]any)
		if !ok || state[modeField] != "primary_only" || state["project_id"] != p ||
			state["address"] != "" || usdt["receiving_ready"] != false {
			t.Fatal("local primary mode was missing or conflated with payment readiness")
		}
		request("PUT", ethSetupPath(p), "", map[string]string{"address": recips[i], "callback_contract": "epusdt-ethereum-v1"}, 200)
	}
	for range 2 {
		if _, e = workers.eth.scanOnce(ctx); e != nil {
			t.Fatal("initialize live watch:", e)
		}
	}
	var trades [2]string
	const merchant = "/api/merchant/v1/order"
	var inclusion int64
	intent := map[string]string{"external_order_id": "same-external-key", "trade_type": "usdt.erc20", "money": "0.10", "fiat": "USD", "payment_contract": "ethereum-amount-v1"}
	buyer := func(i int) map[string]any {
		return request("POST", "/api/v1/pay/info", "", map[string]string{"trade_id": trades[i]}, 200)
	}
	for i := range projects {
		createStatus := 201
		if i == 0 {
			own := request("POST", "/api/admin/projects/"+projects[i]+"/payments", "", map[string]string{"external_order_id": "same-external-key", "amount": "0.10", "trade_type": "usdt.erc20", "payment_contract": "ethereum-amount-v1"}, 201)
			if own["trade_type"] != "usdt.erc20" || own["checkout_url"] != own["payment_url"] {
				t.Fatal("owner Create checkout")
			}
			createStatus = 200
		}
		created := request("POST", merchant, tokens[i], intent, createStatus)
		trades[i], _ = created["trade_id"].(string)
		if trades[i] == "" || created["network"] != "ethereum-mainnet" || created["address"] != recips[i] || created["amount_raw"] != "100000" {
			t.Fatal("merchant Create missing exact ETH terms")
		}
		if replay := request("POST", merchant, tokens[i], intent, 200); replay["trade_id"] != trades[i] {
			t.Fatal("nonidempotent create")
		}
		v := buyer(i)
		if v["status"] != float64(1) || v["token"] != created["address"] || v["actual_amount_raw"] != created["amount_raw"] || v["actual_amount"] != created["amount"] || v["chain_id"] != float64(1) || v["token_contract"] != ethrail.USDTContract || v["decimals"] != float64(6) {
			t.Fatal("buyer quote differs from merchant")
		}
		hist := request("GET", "/api/admin/projects/"+projects[i]+"/orders", "", nil, 200)
		items, ok := hist["orders"].([]any)
		if !ok || len(items) != 1 {
			t.Fatal("owner mixed history missing exact ETH order", hist)
		}
		row, ok := items[0].(map[string]any)
		if !ok || row["trade_id"] != trades[i] || row["project_id"] != projects[i] || row["trade_type"] != ethrail.USDT {
			t.Fatal("owner contaminated history")
		}
		detail := request("GET", "/api/admin/projects/"+projects[i]+"/orders/"+trades[i], "", nil, 200)
		if detail["trade_id"] != trades[i] || detail["address"] != recips[i] {
			t.Fatal("owner ETH detail mismatch")
		}
		if i == 0 {
			inclusion = int64(v["created_at"].(float64))
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", web.URL+"/pay/checkout/"+trades[i], nil)
		req.Host = "pay.example.org"
		res, e := web.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		html, e := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		res.Body.Close()
		if res.StatusCode != 200 || e != nil || !bytes.Contains(html, []byte(`data-checkout-profile="gateway"`)) {
			t.Fatal("normal stock checkout not mounted")
		}
	}
	if trades[0] == trades[1] {
		t.Fatal("cross-tenant identity shared")
	}
	// The provisional source is newer than the stock finalized boundary. Use
	// the ordinary mounted buyer API and the independent runtime pass, not a
	// special buyer endpoint or a client-supplied "paid" flag.
	rpc.unfinalized.Store(true)
	rpc.inclusion.Store(inclusion)
	if e = workers.eth.previewOnce(ctx); e != nil || buyer(0)["confirmation_state"] != nil || rpc.receipts.Load() != 0 {
		t.Fatal("default-OFF preview active", e)
	}
	workers.eth.cfg.TokenBuyerPreview = true
	if e = workers.eth.previewOnce(ctx); e != nil {
		t.Fatal("preview", e)
	}
	if a, b := buyer(0), buyer(1); a["confirmation_state"] != "confirming" || a["status"] != float64(1) || b["confirmation_state"] != nil {
		t.Fatal("unfinalized preview not isolated", a, b)
	}
	if _, e = workers.eth.scanOnce(ctx); e != nil {
		t.Fatal("financial scan before finality", e)
	}
	if ok, err := settlement.SettleEthereumNext(ctx, db); err != nil || ok {
		t.Fatal("preview affected settlement", ok, err)
	}
	for _, table := range []string{"eth_inbox", "payment_effects", "callback_outbox"} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0."+table).Scan(&count); err != nil || count != 0 {
			t.Fatal("preview financial write", table, count, err)
		}
	}
	// Simulate a branch where the previously mined transfer has disappeared.
	rpc.inclusion.Store(0)
	if e = workers.eth.previewOnce(ctx); e != nil || buyer(0)["confirmation_state"] != nil {
		t.Fatal("orphaned preview stuck", e)
	}
	rpc.inclusion.Store(inclusion)
	if e = workers.eth.previewOnce(ctx); e != nil {
		t.Fatal(e)
	}
	// Model a persisted expired status without accelerating wall time or changing
	// immutable payment terms. Inclusion is the exact saved lower time bound.
	// This is NOT evidence of a real 20-minute mainnet finalization delay.
	exec("UPDATE huetix_m0.orders SET status='expired' WHERE trade_id=$1", trades[0])
	if a := buyer(0); a["status"] != float64(3) || a["confirmation_state"] != "confirming" {
		t.Fatal("expired projection")
	}
	if capture != nil {
		capture.beforeSettlement(t, ctx, db, projects)
	}
	rpc.unfinalized.Store(false)
	// The fixture now permits head 109 regardless of finality. A worker
	// backlog is not network finalization: the hint must retract before Paid.
	if e = workers.eth.previewOnce(ctx); e != nil || buyer(0)["confirmation_state"] != nil {
		t.Fatal("finalized transfer mislabelled in checkout", e)
	}
	rpc.receipts.Store(0)
	workers = newWorkers() // restart with new reader; PostgreSQL cursor is reused.
	rpc.inclusion.Store(inclusion)
	for range 3 {
		if _, e = workers.eth.scanOnce(ctx); e != nil {
			t.Fatal("scan finalized receipt:", e)
		}
	}
	if rpc.receipts.Load() != 1 {
		t.Fatalf("scoped finalized receipt reads=%d", rpc.receipts.Load())
	}
	if ok, err := settlement.SettleEthereumNext(ctx, db); err != nil || !ok {
		t.Fatal("settle ETH:", ok, err)
	}
	if ok, err := settlement.SettleEthereumNext(ctx, db); err != nil || ok {
		t.Fatal("repeat settled twice:", ok, err)
	}
	if a, b := buyer(0), buyer(1); a["status"] != float64(2) || a["confirmation_state"] != nil || a["tx_hash"] != ethFixtureHash(789) || b["status"] != float64(1) {
		t.Fatal("wrong paid projection or cross-tenant credit")
	}
	site := receiver.FixedSite{ID: projects[0], KeyVersion: "2", SigningMaterial: keys[0]}
	shop := httptest.NewTLSServer(receiver.EthereumMerchantHandler(shops, site, recips[0]))
	defer shop.Close()
	transport := &ethFixtureMerchantTransport{shop: shop, dest: dest}
	worker := delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: transport}
	for i := 0; i < 2; i++ {
		if i != 0 {
			time.Sleep(1200 * time.Millisecond)
		}
		if ok, err := worker.Step(ctx); err != nil || !ok {
			t.Fatal("deliver signed outbox:", ok, err)
		}
	}
	if transport.attempts != 2 {
		t.Fatalf("signed merchant accepted %d requests, expected 2", transport.attempts)
	}
	var A, B, effects, outbox, ack int
	if e = shops.QueryRowContext(ctx, "SELECT count(*) FILTER(WHERE site=$1 AND trade_id=$2 AND credited_raw='100000'),count(*) FILTER(WHERE site=$3) FROM isolated_ethereum_credit_v1", projects[0], trades[0], projects[1]).Scan(&A, &B); e != nil {
		t.Fatal(e)
	}
	if e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),(SELECT count(*) FROM huetix_m0.callback_outbox),(SELECT count(*) FROM huetix_m0.callback_delivery WHERE state='delivered' AND attempts=2)`).Scan(&effects, &outbox, &ack); e != nil {
		t.Fatal(e)
	}
	if A != 1 || B != 0 || effects != 1 || outbox != 1 || ack != 1 {
		t.Fatalf("A=%d B=%d effect=%d outbox=%d accepted=%d", A, B, effects, outbox, ack)
	}
	if capture != nil {
		capture.check(t, ctx, m, db, projects, trades)
	}
}
