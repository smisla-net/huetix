//go:build linux

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	receiver "github.com/smisla-net/huetix/tests/pilot/epusdt_receiver"
	"golang.org/x/crypto/bcrypt"
)

// Only source and quote transport are fixtures; normal Ethereum RPC parsing,
// SQL, owner and buyer HTTP, settlement and signed merchant delivery all run.
type ethereumDualAssetRPC struct {
	*ethereumFixtureRPC
	usdcUnavailable    atomic.Bool
	mixedLogQueries    atomic.Int64
	rejectedUSDCProbes atomic.Int64
	otherRecipient     string
	usdcBOnly          bool // complementary isolated scenario: only B gets the exact USDC amount
	firstUSDCBFrom     *atomic.Int64
}

func (f *ethereumDualAssetRPC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID     int
		Method string
		Params []json.RawMessage
	}
	payload, e := io.ReadAll(io.LimitReader(r.Body, 32768))
	if e != nil || r.Method != "POST" || json.Unmarshal(payload, &q) != nil {
		http.Error(w, "fixture RPC request", 400)
		return
	}
	send := func(result any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}
	const height = 107
	pad := func(addr string) string { return "0x" + strings.Repeat("0", 24) + addr[2:] }
	log := func(addr, to string, amount, idx int64) map[string]any {
		return map[string]any{"blockNumber": "0x6b", "blockHash": ethFixtureHash(height), "transactionHash": ethFixtureHash(789), "transactionIndex": "0x2", "logIndex": fmt.Sprintf("0x%x", idx),
			"address": addr, "removed": false, "data": ethFixtureHash(amount), "topics": []string{ethsource.Transfer, pad("0x" + strings.Repeat("3", 40)), pad(to)}}
	}
	a := log(ethsource.USDT, f.recipient, 100000, 5)
	unrelated := log("0x"+strings.Repeat("4", 40), f.recipient, 1, 6)
	unrelated["topics"] = []string{}
	b := log(ethsource.USDC, f.recipient, 100000, 7)
	other := log(ethsource.USDC, f.otherRecipient, 100001, 8)
	discovered := []map[string]any{other, b, a}
	receipt := []map[string]any{a, unrelated, b, other}
	if f.usdcBOnly {
		other = log(ethsource.USDC, f.otherRecipient, 100000, 7)
		discovered = []map[string]any{other}
		receipt = []map[string]any{unrelated, other}
	}
	switch q.Method {
	case "eth_call":
		var args struct{ To, Data string }
		if len(q.Params) != 2 || json.Unmarshal(q.Params[0], &args) != nil || args.Data != "0x313ce567" || (args.To != ethsource.USDT && args.To != ethsource.USDC) {
			http.Error(w, "wrong decimals probe", 400)
			return
		}
		if args.To == ethsource.USDC && f.usdcUnavailable.Load() {
			f.rejectedUSDCProbes.Add(1)
			http.Error(w, "synthetic USDC unavailable", 503)
			return
		}
		send(ethFixtureHash(6))
	case "eth_getLogs":
		var in struct {
			FromBlock, ToBlock string
			Address            []string
			Topics             []json.RawMessage
		}
		if len(q.Params) != 1 || json.Unmarshal(q.Params[0], &in) != nil || len(in.Topics) != 3 || len(in.Address) == 0 || len(in.Address) > 2 ||
			string(in.Topics[1]) != "null" {
			http.Error(w, "unscoped mixed log request", 400)
			return
		}
		var sig string
		var to []string
		if json.Unmarshal(in.Topics[0], &sig) != nil || sig != ethsource.Transfer || json.Unmarshal(in.Topics[2], &to) != nil || len(to) == 0 {
			http.Error(w, "wrong event filter", 400)
			return
		}
		for _, addr := range in.Address {
			if addr != ethsource.USDT && addr != ethsource.USDC {
				http.Error(w, "unexpected asset", 400)
				return
			}
		}
		for _, addr := range to {
			if addr != pad(f.recipient) && addr != pad(f.otherRecipient) {
				http.Error(w, "unexpected recipient", 400)
				return
			}
		}
		lo, e1 := strconv.ParseInt(in.FromBlock, 0, 64)
		hi, e2 := strconv.ParseInt(in.ToBlock, 0, 64)
		if e1 != nil || e2 != nil || hi < lo || hi > 108 && !(hi == 109 && f.unfinalized.Load()) {
			http.Error(w, "unbounded mixed logs", 400)
			return
		}
		if f.firstUSDCBFrom != nil && slices.Contains(in.Address, ethsource.USDC) && slices.Contains(to, pad(f.otherRecipient)) {
			f.firstUSDCBFrom.CompareAndSwap(0, lo)
		}
		rows := []map[string]any{}
		if f.inclusion.Load() != 0 && lo <= height && hi >= height {
			if len(in.Address) == 2 {
				f.mixedLogQueries.Add(1)
			}
			// Deliver deliberately in reverse global order; only the receipt's
			// ordered full logs may determine the absolute ordinal.
			for _, v := range discovered {
				if slices.Contains(in.Address, v["address"].(string)) && slices.Contains(to, v["topics"].([]string)[2]) {
					rows = append(rows, v)
				}
			}
		}
		send(rows)
	case "eth_getTransactionReceipt":
		var hash string
		if f.inclusion.Load() == 0 || len(q.Params) != 1 || json.Unmarshal(q.Params[0], &hash) != nil || hash != ethFixtureHash(789) {
			http.Error(w, "unexpected tx", 400)
			return
		}
		f.receipts.Add(1)
		send(map[string]any{"status": "0x1", "transactionHash": hash, "blockHash": ethFixtureHash(height), "blockNumber": "0x6b", "transactionIndex": "0x2", "logs": receipt})
	default:
		r.Body = io.NopCloser(bytes.NewReader(payload))
		f.ethereumFixtureRPC.ServeHTTP(w, r)
	}
}

type ethDualAssetMerchantTransport struct {
	shop        *httptest.Server
	destination string
}

func (s ethDualAssetMerchantTransport) Send(ctx context.Context, m delivery.Message) delivery.Result {
	if m.Destination != s.destination {
		return delivery.PolicyFailure
	}
	req, e := http.NewRequestWithContext(ctx, "POST", s.shop.URL+"/callback", bytes.NewReader(m.Body))
	if e != nil {
		return delivery.TransportFailure
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := s.shop.Client().Do(req)
	if e != nil {
		return delivery.TransportFailure
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return delivery.Rejected
	}
	return delivery.ACK
}

func TestEthereumDualAssetMountedPaymentPG(t *testing.T) {
	runEthereumDualAssetMounted(t, false, false, false)
}

func TestEthereumUSDCProjectBLostACKPG(t *testing.T) {
	runEthereumDualAssetMounted(t, true, false, false)
}

func TestEthereumUSDCProjectBSourceHandoffPG(t *testing.T) {
	runEthereumDualAssetMounted(t, true, true, false)
}

func TestEthereumUSDCHeldBuyerPreviewPG(t *testing.T) {
	runEthereumDualAssetMounted(t, true, false, true)
}

func runEthereumDualAssetMounted(t *testing.T, bOnly, handoff, holdBuyerPreview bool) {
	t.Helper()
	ctx, m, db := ethereumFixturePG(t)
	const role = "eth_fixture_runtime"
	base := EthereumRuntimeMigrations(true, true, true, true)
	target := EthereumUSDCRuntimeMigrations(true, true, true, true, true)
	if len(target) != len(base)+1 {
		t.Fatal("schema must only append")
	}
	// Prepare and issue USDT on the real schema-14 runtime, then migrate with
	// work stopped. The same saved invoice is later paid on schema 15.
	if e := database.Migrate(ctx, m, role, base); e != nil {
		t.Fatal(e)
	}
	const (
		dest     = "https://merchant.example.org/callback"
		projectA = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		projectB = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	addrA, addrB := "0x"+strings.Repeat("1", 40), "0x"+strings.Repeat("2", 40)
	exec := func(q string, p ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, p...); e != nil {
			t.Fatal(e)
		}
	}
	for _, p := range []string{projectA, projectB} {
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')", p)
		exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)", p, dest, "fixture-token-"+p)
		exec("UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1", p)
	}
	rpc := &ethereumDualAssetRPC{ethereumFixtureRPC: &ethereumFixtureRPC{origin: time.Now().Unix() - 3, recipient: addrA}, otherRecipient: addrB, usdcBOnly: bOnly}
	node := httptest.NewServer(rpc)
	defer node.Close()
	file := filepath.Join(t.TempDir(), "rpc")
	if e := os.WriteFile(file, []byte(node.URL), 0600); e != nil {
		t.Fatal(e)
	}
	newWorkersAt := func(sourceFile string, usdc, usdtIssuance, usdcIssuance bool) *Workers {
		t.Helper()
		w, e := NewWorkers(db, "")
		if e != nil {
			t.Fatal(e)
		}
		if e = w.ConfigureEthereum(EthereumRuntimeConfig{TokenBuyerPreview: true, Schema: true, USDC: usdc, USDTIssuance: usdtIssuance, USDCIssuance: usdcIssuance, SourceFile: sourceFile}); e != nil {
			t.Fatal(e)
		}
		q := func(source string) func(context.Context) (orderstore.TONQuote, error) {
			return func(context.Context) (orderstore.TONQuote, error) {
				return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: source, ObservedAt: time.Now().UTC()}, nil
			}
		}
		w.eth.quote = q("coinbase-exchange-usdt-usd-ticker-v1")
		w.eth.quoteUSDC = q("kraken-spot-usdc-usd-eth-v1")
		return w
	}
	newWorkers := func(usdc, issuance bool) *Workers {
		t.Helper()
		return newWorkersAt(file, usdc, true, issuance)
	}
	const password = "only-disposable-dual-asset-fixture"
	pw, e := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	assets := fstest.MapFS{"owner-cookie.html": {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)}, "assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")}}
	workers := newWorkers(false, false)
	openHTTP := func() *httptest.Server {
		t.Helper()
		h, e := NewHTTP(db, HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org", Username: "owner", PasswordHash: string(pw), OwnerAssets: assets}, workers.Payments())
		if e != nil {
			t.Fatal(e)
		}
		s := httptest.NewTLSServer(h)
		t.Cleanup(s.Close)
		return s
	}
	web := openHTTP()
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, body map[string]string, want int) map[string]any {
		t.Helper()
		var payload []byte
		if body != nil {
			payload, _ = json.Marshal(body)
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
		resp, e := web.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			t.Fatalf("%s %s got %d, want %d: %s", method, path, resp.StatusCode, want, raw)
		}
		if strings.HasPrefix(path, "/pay/checkout/") {
			raw, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if e != nil || !bytes.Contains(raw, []byte(`data-checkout-profile="gateway"`)) {
				t.Fatal("stock public checkout missing")
			}
			return nil
		}
		var envelope struct{ Data map[string]any }
		if e = json.NewDecoder(resp.Body).Decode(&envelope); e != nil {
			t.Fatal(e)
		}
		if path == "/api/auth/login" && len(resp.Cookies()) == 1 {
			cookie = resp.Cookies()[0]
		}
		return envelope.Data
	}
	login := func() {
		t.Helper()
		cookie = nil
		csrf = ""
		csrf, _ = request("POST", "/api/auth/login", map[string]string{"username": "owner", "password": password}, 200)["csrf_token"].(string)
		if csrf == "" || cookie == nil {
			t.Fatal("missing stock owner session")
		}
	}
	admin := func(project string) string { return "/api/admin/projects/" + project }
	create := func(project, method, id string, status int) map[string]any {
		t.Helper()
		return request("POST", admin(project)+"/payments", map[string]string{"external_order_id": id, "amount": "0.10", "trade_type": method, "payment_contract": "ethereum-amount-v1"}, status)
	}
	info := func(trade string) map[string]any {
		return request("POST", "/api/v1/pay/info", map[string]string{"trade_id": trade}, 200)
	}
	login()
	for p, a := range map[string]string{projectA: addrA, projectB: addrB} {
		request("PUT", admin(p)+"/ethereum-address", map[string]string{"address": a, "callback_contract": "epusdt-ethereum-v1"}, 200)
	}
	for range 2 {
		if _, e := workers.eth.scanOnce(ctx); e != nil {
			t.Fatal("schema-14 USDT watch", e)
		}
	}
	usdtOwner := create(projectA, ethrail.USDT, "fixture-a-usdt", 201)
	usdtTrade, ok := usdtOwner["trade_id"].(string)
	if !ok || usdtTrade == "" {
		t.Fatal("USDT not issued")
	}
	usdtBefore := info(usdtTrade)
	web.Close()
	if e := database.Migrate(ctx, m, role, target); e != nil {
		t.Fatal("14->15 migration", e)
	}
	if e := database.CheckRuntime(ctx, db, target); e != nil {
		t.Fatal(e)
	}
	workers = newWorkers(true, false) // compatible OFF retains old invoices
	web = openHTTP()
	login()
	if got := info(usdtTrade); got["actual_amount_raw"] != usdtBefore["actual_amount_raw"] || got["token"] != usdtBefore["token"] {
		t.Fatal("saved USDT changed during OFF")
	}
	create(projectA, ethrail.USDC, "usdc-off", 503)
	web.Close()
	workers = newWorkers(true, true)
	web = openHTTP()
	login()
	rpc.usdcUnavailable.Store(true)
	for range 2 {
		_, _ = workers.eth.scanOnce(ctx)
	} // one failed qualification must not suppress USDT readiness
	if rpc.rejectedUSDCProbes.Load() != 1 {
		t.Fatalf("USDC-only source failure was not exercised exactly once: %d", rpc.rejectedUSDCProbes.Load())
	}
	create(projectA, ethrail.USDC, "usdc-source-blocked", 503)
	create(projectB, ethrail.USDT, "fixture-b-usdt", 201)
	rpc.usdcUnavailable.Store(false)
	// Qualification uses a real 12-second cooldown; a fresh worker permits the
	// bounded retry without putting a wall-clock sleep in the isolated test.
	web.Close()
	workers = newWorkers(true, true)
	web = openHTTP()
	login()
	for range 2 {
		if _, e := workers.eth.scanOnce(ctx); e != nil {
			t.Fatal("USDC readiness", e)
		}
	}
	create(projectA, ethrail.USDC, "fixture-a-usdt", 409) // one external ID across assets
	createA := create(projectA, ethrail.USDC, "fixture-a-usdc", 201)
	createB := create(projectB, ethrail.USDC, "fixture-a-usdc", 201) // same external ID allowed across projects
	usdcTradeA, okA := createA["trade_id"].(string)
	usdcTradeB, okB := createB["trade_id"].(string)
	if !okA || !okB || usdtTrade == usdcTradeA || usdcTradeA == usdcTradeB {
		t.Fatal("asset/project identity aliased")
	}
	var inclusion int64
	for _, v := range []struct{ trade, method, addr, contract string }{
		{usdtTrade, ethrail.USDT, addrA, ethsource.USDT},
		{usdcTradeA, ethrail.USDC, addrA, ethsource.USDC},
		{usdcTradeB, ethrail.USDC, addrB, ethsource.USDC},
	} {
		p := info(v.trade)
		if p["status"] != float64(1) || p["trade_type"] != v.method || p["token"] != v.addr || p["token_contract"] != v.contract || p["decimals"] != float64(6) || p["chain_id"] != float64(1) || p["actual_amount_raw"] != "100000" {
			t.Fatal("wrong immutable checkout", v.method, p)
		}
		inclusion = max(inclusion, int64(p["created_at"].(float64)))
		request("GET", "/pay/checkout/"+v.trade, nil, 200)
	}
	hist := request("GET", admin(projectA)+"/orders", nil, 200)
	got := map[string]string{}
	for _, v := range hist["orders"].([]any) {
		r := v.(map[string]any)
		got[r["trade_id"].(string)] = r["trade_type"].(string)
	}
	if len(got) != 2 || got[usdtTrade] != ethrail.USDT || got[usdcTradeA] != ethrail.USDC {
		t.Fatal("owner history omitted mixed rails", got)
	}
	if bOnly {
		// A and B have identical USDC invoices; A also has a USDT invoice.
		// One B transfer must never mark A's checkout or credit its shop.
		rpc.unfinalized.Store(true)
		rpc.inclusion.Store(inclusion)
		if e := workers.eth.previewOnce(ctx); e != nil {
			t.Fatal("B USDC preview", e)
		}
		if _, e := workers.eth.scanOnce(ctx); e != nil {
			t.Fatal("unfinalized financial scan", e)
		}
		if got, e := settlement.SettleEthereumNext(ctx, db); e != nil || got {
			t.Fatal("provisional evidence was payable", got, e)
		}
		buyer := func(trade string, status float64, hint any) {
			t.Helper()
			p := info(trade)
			if p["status"] != status || p["confirmation_state"] != hint {
				t.Fatalf("checkout %s: status=%v hint=%v; want %v/%v", trade, p["status"], p["confirmation_state"], status, hint)
			}
		}
		buyer(usdcTradeB, 1, "confirming")
		buyer(usdcTradeA, 1, nil)
		buyer(usdtTrade, 1, nil)
		var earlyEffects, earlyOutbox int
		if e := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
			(SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&earlyEffects, &earlyOutbox); e != nil || earlyEffects != 0 || earlyOutbox != 0 {
			t.Fatal("preview created a financial effect/notification", earlyEffects, earlyOutbox, e)
		}
		var resumedFrom atomic.Int64
		var savedHeight, endHeight int64
		var savedHash, endHash string
		readBWatch := func() (int64, string) {
			t.Helper()
			var height int64
			var hash string
			var held bool
			if e := db.QueryRowContext(ctx, `SELECT cursor_height,cursor_hash,held
				FROM huetix_m0.eth_scan_watch WHERE method=$1 AND recipient_hex=$2`, ethrail.USDC, addrB).Scan(&height, &hash, &held); e != nil || held {
				t.Fatal("B watch did not retain an eligible cursor", e)
			}
			return height, hash
		}
		if holdBuyerPreview {
			if res := info(usdcTradeB); res["ethereum_observation_held"] != false || res["confirmation_state"] != "confirming" {
				t.Fatal("known unheld B watch did not allow the provisional hint", res)
			}
			// Keep the exact previous in-memory hit to exercise a hold that
			// lands between preview passes, with no provider call from Info.
			before := workers.eth.buyerPreview.last.Load()
			height, hash := readBWatch()
			scopes := []ethScope{{method: ethrail.USDC, recipient: addrB}}
			if e := workers.eth.hold(ctx, ethCohort{height: height, hash: hash, scopes: scopes}); !errors.Is(e, errEthContradiction) {
				t.Fatal("hold scoped finalized watch", e)
			}
			var held bool
			if e := db.QueryRowContext(ctx, `SELECT held FROM huetix_m0.eth_scan_watch
 WHERE (method,recipient_hex)=($1,$2)`, ethrail.USDC, addrB).Scan(&held); e != nil || !held {
				t.Fatal("hold was not committed", e)
			}
			if before == nil || len(before.matched) != 1 || workers.eth.buyerPreview.last.Load() != before {
				t.Fatal("test must retain the previous exact preview")
			}
			res := info(usdcTradeB)
			if time.Since(before.at) >= 30*time.Second {
				t.Fatal("previous exact preview expired; hold suppression was not exercised")
			}
			if res["status"] != float64(1) || res["confirmation_state"] != nil || res["ethereum_observation_held"] != true ||
				res["trade_id"] != usdcTradeB || res["actual_amount_raw"] != "100000" ||
				res["chain_id"] != float64(1) || res["token"] != addrB || res["token_contract"] != ethsource.USDC {
				t.Fatal("held checkout kept a provisional match or changed saved terms")
			}
			buyer(usdcTradeA, 1, nil)
			if res := info(usdcTradeA); res["ethereum_observation_held"] != false {
				t.Fatal("B hold leaked onto the known unheld watch for A", res)
			}
			usdtInfo := info(usdtTrade)
			if _, ok := usdtInfo["ethereum_observation_held"]; ok {
				t.Fatal("USDC watch state leaked to the USDT invoice", usdtInfo)
			}
			if e := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
 (SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&earlyEffects, &earlyOutbox); e != nil || earlyEffects != 0 || earlyOutbox != 0 {
				t.Fatal("hold/read changed payment effects or outbox", e)
			}
			return
		}
		if handoff {
			web.Close()
			savedHeight, savedHash = readBWatch()
			if savedHeight <= 0 || savedHeight >= 107 || savedHash != ethFixtureHash(savedHeight) {
				t.Fatal("B must have an exact incomplete saved cursor before handoff")
			}
			standbyRPC := &ethereumDualAssetRPC{
				ethereumFixtureRPC: &ethereumFixtureRPC{origin: rpc.origin, recipient: addrA},
				otherRecipient:     addrB,
				usdcBOnly:          true,
				firstUSDCBFrom:     &resumedFrom,
			}
			standbyRPC.inclusion.Store(inclusion)
			standby := httptest.NewServer(standbyRPC)
			defer standby.Close()
			if standby.URL == node.URL {
				t.Fatal("handoff requires a separate origin")
			}
			// Old scans were synchronous. Close the original origin before
			// qualifying the alternate, and do not start a second writer.
			node.Close()
			inspect, e := ethsource.New(standby.URL)
			if e != nil {
				t.Fatal("cannot qualify the isolated alternate source", e)
			}
			defer inspect.Close()
			heads, e := inspect.Heads(ctx)
			if e != nil || heads.Finalized.Height < 107 {
				t.Fatal("alternate source did not finalize the missed transfer", e)
			}
			anchor, e := inspect.Header(ctx, savedHeight)
			if e != nil || anchor.Height != savedHeight || anchor.Hash != savedHash || resumedFrom.Load() != 0 {
				t.Fatal("alternate numbered anchor did not match before worker start", e)
			}
			if height, hash := readBWatch(); height != savedHeight || hash != savedHash {
				t.Fatal("read-only admission changed durable cursor")
			}
			endHeight, endHash = heads.Finalized.Height, heads.Finalized.Hash
			standbyFile := filepath.Join(t.TempDir(), "rpc-alternate")
			if e := os.WriteFile(standbyFile, []byte(standby.URL), 0600); e != nil {
				t.Fatal(e)
			}
			workers = newWorkersAt(standbyFile, true, false, false)
		} else {
			rpc.unfinalized.Store(false)
			web.Close()
			workers = newWorkers(true, false) // existing same-source restart
		}
		web = openHTTP()
		if handoff {
			login()
			buyer(usdcTradeB, 1, nil)
		}
		for range 3 {
			if _, e := workers.eth.scanOnce(ctx); e != nil {
				t.Fatal("scan finalized B USDC", e)
			}
		}
		if handoff {
			if first := resumedFrom.Load(); first != savedHeight+1 {
				t.Fatalf("first alternate B log range started at %d, want %d", first, savedHeight+1)
			}
			if height, hash := readBWatch(); height != endHeight || hash != endHash {
				t.Fatal("alternate source did not commit the finalized endpoint")
			}
			// The OFF assertion must not pass merely because the new
			// worker has no fresh source epoch for either B method yet.
			now := time.Now().UTC()
			for _, method := range []string{ethrail.USDC, ethrail.USDT} {
				ready, e := workers.eth.ready(ctx, db, method, addrB, now)
				if e != nil || !ready || workers.eth.issuing(method) {
					t.Fatalf("expected fresh alternate B readiness with issuance OFF for %s: ready=%t err=%v", method, ready, e)
				}
			}
			create(projectB, ethrail.USDC, "fixture-new-usdc-off", 503)
			create(projectB, ethrail.USDT, "fixture-new-usdt-off", 503)
		}
		for _, want := range []bool{true, false} {
			if got, e := settlement.SettleEthereumNext(ctx, db); e != nil || got != want {
				t.Fatal("settlement/replay", got, want, e)
			}
		}
		buyer(usdcTradeB, 2, nil)
		buyer(usdcTradeA, 1, nil)
		buyer(usdtTrade, 1, nil)
		paid := info(usdcTradeB)
		if paid["tx_hash"] != ethFixtureHash(789) || paid["actual_amount_raw"] != "100000" || paid["token"] != addrB || paid["token_contract"] != ethsource.USDC || paid["trade_type"] != ethrail.USDC {
			t.Fatal("paid checkout lost or changed B USDC details", paid)
		}

		shops, e := database.Open(ctx, "host=/tmp port=5544 user=eth_fixture_shop dbname=eth_shop sslmode=disable")
		if e != nil {
			t.Fatal(e)
		}
		defer shops.Close()
		if e = receiver.InstallIsolatedEthereumMerchant(ctx, shops); e != nil {
			t.Fatal(e)
		}
		site := receiver.FixedSite{ID: projectB, KeyVersion: "2", SigningMaterial: "fixture-token-" + projectB}
		shop := httptest.NewTLSServer(receiver.EthereumMerchantHandler(shops, site, addrB))
		defer shop.Close()
		transport := &ethFixtureMerchantTransport{shop: shop, dest: dest}
		deliveryStep := func(want bool) {
			t.Helper()
			// Deliberately build a fresh delivery worker, even on retry.
			w := delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: transport}
			if got, e := w.Step(ctx); e != nil || got != want {
				t.Fatal("delivery", got, want, e)
			}
		}
		event := "ethereum-mainnet:" + ethFixtureHash(789) + ":erc20_log:1"
		checkMerchant := func() {
			t.Helper()
			var total, creditedB int
			if e := shops.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE site=$1 AND trade_id=$2 AND method=$3 AND event_id=$4 AND credited_raw='100000') FROM isolated_ethereum_credit_v1`, projectB, usdcTradeB, ethrail.USDC, event).Scan(&total, &creditedB); e != nil || total != 1 || creditedB != 1 {
				t.Fatal("wrong B/foreign merchant credits", creditedB, total, e)
			}
		}
		deliveryStep(true) // real signed receiver committed but its reply was lost
		checkMerchant()
		time.Sleep(1200 * time.Millisecond) // stock first retry is due after 1s
		deliveryStep(true)
		deliveryStep(false)
		checkMerchant()
		var effects, totalEffects, outbox, ack int
		if e := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM huetix_m0.payment_effects WHERE event_id=$1 AND trade_id=$2 AND eth_event_index=1 AND eth_method=$3),
			(SELECT count(*) FROM huetix_m0.payment_effects),(SELECT count(*) FROM huetix_m0.callback_outbox),
			(SELECT count(*) FROM huetix_m0.callback_delivery WHERE event_id=$1 AND state='delivered' AND attempts=2)`, event, usdcTradeB, ethrail.USDC).Scan(&effects, &totalEffects, &outbox, &ack); e != nil || effects != 1 || totalEffects != 1 || outbox != 1 || ack != 1 || transport.attempts != 2 {
			t.Fatal("B effect/outbox/retry ACK", effects, totalEffects, outbox, ack, transport.attempts, e)
		}
		if handoff {
			t.Log("ETHEREUM_USDC_SOURCE_HANDOFF saved_numbered_anchor=PASS first_h_plus_one=PASS issuance_off=PASS b_frozen_credit_once=PASS")
		}
		t.Log("stock B USDC checkout 100000 raw: Waiting + confirming, zero provisional effects/outbox; finalized after worker restart, one Paid/effect/outbox, signed callback accepted twice after lost ACK, merchant B=1 A=0")
		return
	}
	// One provisional receipt carries both precisely scoped token transfers.
	// The B transfer is one raw unit too high and may not produce even a hint.
	rpc.unfinalized.Store(true)
	rpc.inclusion.Store(inclusion)
	if err := workers.eth.previewOnce(ctx); err != nil {
		t.Fatal("mixed-token preview", err)
	}
	if a, b, c := info(usdtTrade), info(usdcTradeA), info(usdcTradeB); a["confirmation_state"] != "confirming" || b["confirmation_state"] != "confirming" || c["confirmation_state"] != nil || a["status"] != float64(1) || b["status"] != float64(1) || c["status"] != float64(1) {
		t.Fatal("false or missing provisional token marker", a, b, c)
	}
	if rpc.receipts.Load() != 1 || rpc.mixedLogQueries.Load() != 1 {
		t.Fatal("provisional reader did not share receipt", rpc.receipts.Load(), rpc.mixedLogQueries.Load())
	}
	rpc.unfinalized.Store(false)
	rpc.receipts.Store(0)
	rpc.mixedLogQueries.Store(0)
	workers = newWorkers(true, false) // restart and pause issuance; existing orders must settle
	rpc.inclusion.Store(inclusion)
	for range 3 {
		if _, e := workers.eth.scanOnce(ctx); e != nil {
			t.Fatal("scan same receipt", e)
		}
	}
	if rpc.receipts.Load() != 1 || rpc.mixedLogQueries.Load() != 1 {
		t.Fatalf("not one combined scan and receipt: logs=%d receipt=%d", rpc.mixedLogQueries.Load(), rpc.receipts.Load())
	}
	// B's transfer is deliberately one atomic unit too high. It is durable but unpaid.
	for i := 0; i < 4; i++ {
		did, e := settlement.SettleEthereumNext(ctx, db)
		if e != nil || did != (i < 3) {
			t.Fatal("unexpected settlement/replay", i, did, e)
		}
	}
	if a, b, c := info(usdtTrade), info(usdcTradeA), info(usdcTradeB); a["status"] != float64(2) || b["status"] != float64(2) || a["tx_hash"] != b["tx_hash"] || b["tx_hash"] != ethFixtureHash(789) || c["status"] != float64(1) {
		t.Fatal("one receipt did not settle both A orders, or paid B")
	}
	shops, e := database.Open(ctx, "host=/tmp port=5544 user=eth_fixture_shop dbname=eth_shop sslmode=disable")
	if e != nil {
		t.Fatal(e)
	}
	defer shops.Close()
	if e = receiver.InstallIsolatedEthereumMerchant(ctx, shops); e != nil {
		t.Fatal(e)
	}
	site := receiver.FixedSite{ID: projectA, KeyVersion: "2", SigningMaterial: "fixture-token-" + projectA}
	shop := httptest.NewTLSServer(receiver.EthereumMerchantHandler(shops, site, addrA))
	defer shop.Close()
	deliver := delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: ethDualAssetMerchantTransport{shop, dest}}
	for i := 0; i < 3; i++ {
		ok, e := deliver.Step(ctx)
		if e != nil || ok != (i < 2) {
			t.Fatal("delivery", i, ok, e)
		}
	}
	for _, v := range []struct {
		trade, method string
		ord           int
	}{{usdtTrade, ethrail.USDT, 0}, {usdcTradeA, ethrail.USDC, 2}} {
		event := "ethereum-mainnet:" + ethFixtureHash(789) + ":erc20_log:" + strconv.Itoa(v.ord)
		var credits, effects, ack int
		e = shops.QueryRowContext(ctx, "SELECT count(*) FROM isolated_ethereum_credit_v1 WHERE site=$1 AND trade_id=$2 AND event_id=$3 AND method=$4 AND credited_raw='100000'", projectA, v.trade, event, v.method).Scan(&credits)
		if e != nil || credits != 1 {
			t.Fatal("merchant credit", v.method, credits, e)
		}
		e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects WHERE event_id=$1 AND trade_id=$2 AND eth_event_index=$3 AND eth_method=$4),
		 (SELECT count(*) FROM huetix_m0.callback_delivery WHERE event_id=$1 AND state='delivered' AND attempts=1)`, event, v.trade, v.ord, v.method).Scan(&effects, &ack)
		if e != nil || effects != 1 || ack != 1 {
			t.Fatal("wrong gateway effect/delivery", v.method, effects, ack, e)
		}
	}
	var total, effects int
	if e = shops.QueryRowContext(ctx, "SELECT count(*) FROM isolated_ethereum_credit_v1").Scan(&total); e != nil || total != 2 {
		t.Fatal("unexpected shop credits", total, e)
	}
	if e = db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.payment_effects WHERE eth_typed").Scan(&effects); e != nil || effects != 2 {
		t.Fatal("unexpected gateway effects", effects, e)
	}
	t.Log("one verified receipt (absolute positions 0 and 2), A same raw USDT+USDC both Paid, B wrong amount Waiting, one signed merchant credit per asset; paused issuance preserved settlement")
}
