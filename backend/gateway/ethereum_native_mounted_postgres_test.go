//go:build linux

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"io"
	"math/big"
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
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	receiver "github.com/smisla-net/huetix/tests/pilot/epusdt_receiver"
	"golang.org/x/crypto/bcrypt"
)

const etherMain = "ethereum.eth"
const etherAlias = "ethereum.erc20"
const nativeFixtureAmount int64 = 50_000_000_000_000 // $0.10 at fixture $2000/ETH

type ethereumNativeFixtureRPC struct {
	*ethereumFixtureRPC
	addressB                                string
	fullMatched, latestCode, nativeReceipts atomic.Int64
	bHasCode                                atomic.Bool
	badFinalTime                            atomic.Bool
	orphan                                  atomic.Bool
	fullCalls                               atomic.Int64
}

func (f *ethereumNativeFixtureRPC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	payload, e := io.ReadAll(io.LimitReader(r.Body, 32768))
	if e != nil || r.Method != "POST" || len(payload) == 0 {
		http.Error(w, "bad synthetic RPC", 400)
		return
	}
	process := func(raw json.RawMessage) (json.RawMessage, bool) {
		var q struct {
			ID     int
			Method string
			Params []json.RawMessage
		}
		if json.Unmarshal(raw, &q) != nil {
			return nil, false
		}
		resp := func(v any) (json.RawMessage, bool) {
			b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": v})
			return b, err == nil
		}
		const height int64 = 107
		sender := "0x" + strings.Repeat("3", 40)
		inc := f.inclusion.Load()
		to := func(i int64) string {
			if i == 0 {
				return f.recipient
			}
			return f.addressB
		}
		number := func(i int64) string { return fmt.Sprintf("0x%x", i) }
		switch q.Method {
		case "eth_getCode":
			var addr, tag string
			if len(q.Params) != 2 || json.Unmarshal(q.Params[0], &addr) != nil || json.Unmarshal(q.Params[1], &tag) != nil ||
				(addr != f.recipient && addr != f.addressB) || (tag != "latest" && tag != "0x69" && tag != "0x6d") {
				return nil, false
			}
			f.latestCode.Add(1)
			if addr == f.addressB && f.bHasCode.Load() {
				return resp("0x6000")
			}
			return resp("0x")
		case "eth_getBlockByNumber":
			if len(q.Params) != 2 {
				return nil, false
			}
			var tag string
			if json.Unmarshal(q.Params[0], &tag) != nil {
				return nil, false
			}
			if f.badFinalTime.Load() && string(q.Params[1]) == "false" && (tag == "finalized" || tag == "0x64") {
				return resp(map[string]string{"number": number(100), "hash": ethFixtureHash(100), "timestamp": number(inc)})
			}
			if f.unfinalized.Load() && string(q.Params[1]) == "false" && tag == "latest" {
				return resp(map[string]string{"number": number(108), "hash": ethFixtureHash(108), "timestamp": number(inc + 1)})
			}
			if f.orphan.Load() && string(q.Params[1]) == "false" && tag == "0x6b" {
				return resp(map[string]string{"number": number(107), "hash": ethFixtureHash(997), "timestamp": number(inc)})
			}
			if string(q.Params[1]) == "true" {
				f.fullCalls.Add(1)
				// The native source must request a numbered finalized range, not
				// a moving full latest block or one range per project or invoice.
				n, e := strconv.ParseInt(tag, 0, 64)
				if e != nil || inc == 0 || n < 101 || n > 109 {
					return nil, false
				}
				ts := f.origin + (n-105)*12
				if n >= height {
					ts = inc + n - height
				}
				txs := []map[string]any{}
				if n == height {
					f.fullMatched.Add(1)
					for i := int64(0); i < 3; i++ {
						gas := "0x5208"
						if i == 1 {
							gas = "0x7530"
						} // same value to B, padded limit => unsupported, never check a receipt
						txs = append(txs, map[string]any{"hash": ethFixtureHash(790 + i), "blockHash": ethFixtureHash(height), "blockNumber": number(height), "transactionIndex": number(i),
							"from": sender, "to": to(i), "input": "0x", "type": "0x2", "chainId": "0x1", "v": "0x0", "gas": gas, "value": number(nativeFixtureAmount), "accessList": []any{}})
					}
				}
				return resp(map[string]any{"number": number(n), "timestamp": number(ts), "hash": ethFixtureHash(n), "parentHash": ethFixtureHash(n - 1), "gasUsed": number(int64(len(txs)) * 21000), "transactions": txs})
			}
		case "eth_getTransactionReceipt":
			var hash string
			if len(q.Params) != 1 || inc == 0 || json.Unmarshal(q.Params[0], &hash) != nil {
				return nil, false
			}
			i, status := int64(0), "0x1"
			switch hash {
			case ethFixtureHash(790):
			case ethFixtureHash(792):
				i, status = 2, "0x0" // same value to B, real ordinary revert => nonpayable
			default:
				return nil, false
			}
			f.nativeReceipts.Add(1)
			return resp(map[string]any{"transactionHash": hash, "blockHash": ethFixtureHash(height), "blockNumber": number(height), "transactionIndex": number(i), "from": sender, "to": to(i), "status": status, "gasUsed": "0x5208", "logs": []any{}})
		}
		cp := r.Clone(r.Context())
		cp.Body = io.NopCloser(bytes.NewReader(raw))
		out := httptest.NewRecorder()
		f.ethereumFixtureRPC.ServeHTTP(out, cp)
		return out.Body.Bytes(), out.Code == 200
	}
	w.Header().Set("Content-Type", "application/json")
	if payload[0] == '[' {
		var qs []json.RawMessage
		if json.Unmarshal(payload, &qs) != nil || len(qs) < 1 || len(qs) > 10 {
			http.Error(w, "bad synthetic batch", 400)
			return
		}
		rs := make([]json.RawMessage, len(qs))
		for i, q := range qs {
			b, ok := process(q)
			if !ok {
				http.Error(w, "unexpected synthetic batch call", 400)
				return
			}
			rs[len(qs)-1-i] = b
		}
		_ = json.NewEncoder(w).Encode(rs)
		return
	}
	b, ok := process(payload)
	if !ok {
		http.Error(w, "unexpected synthetic RPC call", 400)
		return
	}
	_, _ = w.Write(b)
}

func TestEthereumNativeMountedPaymentPG(t *testing.T) {
	ctx, m, db := ethereumFixturePG(t)
	const (
		role       = "eth_fixture_runtime"
		projectA   = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		projectB   = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		dest       = "https://merchant.example.org/callback"
		fixtureKey = "fixture-native-signing-key"
	)
	prev := EthereumUSDCRuntimeMigrations(true, true, true, true, true)
	next := EthereumNativeRuntimeMigrations(true, true, true, true, true, true)
	if len(prev) != 15 || len(next) != 16 {
		t.Fatal("native migration must append exactly one step")
	}
	if e := database.Migrate(ctx, m, role, prev); e != nil {
		t.Fatal(e)
	}
	if e := database.Migrate(ctx, m, role, next); e != nil {
		t.Fatal("15->16 migration", e)
	}
	if e := database.CheckRuntime(ctx, db, next); e != nil {
		t.Fatal(e)
	}
	addrA, addrB := "0x"+strings.Repeat("1", 40), "0x"+strings.Repeat("2", 40)
	for _, p := range []string{projectA, projectB} {
		for i, q := range []string{"INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','fixture')", "INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)", "UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1"} {
			args := []any{p}
			if i == 1 {
				args = append(args, dest, fixtureKey)
			}
			if _, e := db.ExecContext(ctx, q, args...); e != nil {
				t.Fatal(e)
			}
		}
	}
	rpc := &ethereumNativeFixtureRPC{ethereumFixtureRPC: &ethereumFixtureRPC{origin: time.Now().Unix() - 26, recipient: addrA}, addressB: addrB}
	node := httptest.NewServer(rpc)
	defer node.Close()
	file := filepath.Join(t.TempDir(), "rpc")
	if e := os.WriteFile(file, []byte(node.URL), 0600); e != nil {
		t.Fatal(e)
	}
	newWorkers := func(issuing bool) *Workers {
		t.Helper()
		w, e := NewWorkers(db, "")
		if e != nil {
			t.Fatal(e)
		}
		if e = w.ConfigureEthereum(EthereumRuntimeConfig{Schema: true, USDC: true, Native: true, NativeIssuance: issuing, SourceFile: file}); e != nil {
			t.Fatal(e)
		}
		w.eth.quoteNative = func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "2000", SourceVersion: "kraken-spot-eth-usd-eth-v1", ObservedAt: time.Now().UTC()}, nil
		}
		return w
	}
	workers := newWorkers(true)
	const pwd = "only-disposable-native-eth-fixture"
	pw, e := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	assets := fstest.MapFS{"owner-cookie.html": {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)}, "assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")}}
	open := func() *httptest.Server {
		t.Helper()
		h, e := NewHTTP(db, HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org", Username: "owner", PasswordHash: string(pw), OwnerAssets: assets}, workers.Payments())
		if e != nil {
			t.Fatal(e)
		}
		s := httptest.NewTLSServer(h)
		t.Cleanup(s.Close)
		return s
	}
	web := open()
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, body map[string]string, want int) map[string]any {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req, e := http.NewRequestWithContext(ctx, method, web.URL+path, bytes.NewReader(raw))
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
			p, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			t.Fatalf("%s %s got %d want %d: %s", method, path, resp.StatusCode, want, p)
		}
		if strings.HasPrefix(path, "/pay/checkout/") {
			p, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if e != nil || !bytes.Contains(p, []byte(`data-checkout-profile="gateway"`)) {
				t.Fatal("stock buyer checkout missing")
			}
			return nil
		}
		var out struct{ Data map[string]any }
		if e = json.NewDecoder(resp.Body).Decode(&out); e != nil {
			t.Fatal(e)
		}
		if path == "/api/auth/login" && len(resp.Cookies()) == 1 {
			cookie = resp.Cookies()[0]
		}
		return out.Data
	}
	login := func() {
		t.Helper()
		cookie = nil
		csrf = ""
		csrf, _ = request("POST", "/api/auth/login", map[string]string{"username": "owner", "password": pwd}, 200)["csrf_token"].(string)
		if csrf == "" || cookie == nil {
			t.Fatal("missing owner session")
		}
	}
	admin := func(p string) string { return "/api/admin/projects/" + p }
	create := func(p, method, id string, status int) map[string]any {
		t.Helper()
		return request("POST", admin(p)+"/payments", map[string]string{"external_order_id": id, "amount": "0.10", "trade_type": method, "payment_contract": "ethereum-amount-v1"}, status)
	}
	buyer := func(trade string) map[string]any {
		return request("POST", "/api/v1/pay/info", map[string]string{"trade_id": trade}, 200)
	}
	login()
	rpc.bHasCode.Store(true)
	for _, v := range []struct{ p, addr string }{{projectA, addrA}, {projectB, addrB}} {
		request("PUT", admin(v.p)+"/ethereum-address", map[string]string{"address": v.addr, "callback_contract": "epusdt-ethereum-v1"}, 200)
	}
	// The new native rail must qualify both current addresses and their own
	// coverage before ordinary Create. Token sources do not prequalify native.
	for range 2 {
		if _, e := workers.eth.scanNativeOnce(ctx); e != nil {
			t.Fatal("qualify native", e)
		}
	}
	const externalID = "fixture-plain-eth"
	a := create(projectA, etherMain, externalID, 201)
	create(projectB, etherMain, externalID, 503) // current nonempty code is not an ordinary destination
	rpc.bHasCode.Store(false)
	web.Close()
	workers = newWorkers(true)
	web = open()
	login()
	for range 2 {
		if _, e := workers.eth.scanNativeOnce(ctx); e != nil {
			t.Fatal("requalify native B", e)
		}
	}
	b := create(projectB, etherAlias, externalID, 201)
	tradeA, okA := a["trade_id"].(string)
	tradeB, okB := b["trade_id"].(string)
	if !okA || !okB || tradeA == tradeB || tradeA == "" || tradeB == "" {
		t.Fatal("native project identity missing")
	}
	if rpc.latestCode.Load() < 2 {
		t.Fatal("ordinary address qualification missing")
	}
	if replay := create(projectA, etherAlias, externalID, 200); replay["trade_id"] != tradeA || replay["trade_type"] != etherMain {
		t.Fatal("alias minted or leaked as output", replay)
	}
	if replay := create(projectB, etherMain, externalID, 200); replay["trade_id"] != tradeB || replay["trade_type"] != etherMain {
		t.Fatal("canonical replay did not reuse alias intent", replay)
	}
	raw := strconv.FormatInt(nativeFixtureAmount, 10)
	var inclusion int64
	for _, v := range []struct{ trade, addr string }{{tradeA, addrA}, {tradeB, addrB}} {
		info := buyer(v.trade)
		if info["ethereum_native_payment_profile"] != "plain-direct-v1" {
			t.Fatal("plain ETH checkout lacks explicit fixed gas advice")
		}
		actual, _ := info["actual_amount"].(string)
		display, exact := new(big.Rat).SetString(actual)
		if !exact || display.Cmp(big.NewRat(1, 20_000)) != 0 {
			t.Fatal("inexact ETH display", actual)
		}
		if info["status"] != float64(1) || info["network"] != "ethereum-mainnet" || info["trade_type"] != etherMain || info["token"] != v.addr ||
			info["actual_amount_raw"] != raw || info["amount_policy"] != "ethereum-native-micro-allocation-v1" || info["token_contract"] != nil || info["decimals"] != float64(18) || info["chain_id"] != float64(1) {
			t.Fatal("wrong immutable native checkout", info)
		}
		inclusion = max(inclusion, int64(info["created_at"].(float64)))
		request("GET", "/pay/checkout/"+v.trade, nil, 200)
	}
	// Only the optional buyer reader looks ahead; finalized stays at 100.
	rpc.inclusion.Store(inclusion)
	rpc.unfinalized.Store(true)
	var st nativeBuyerPass
	if err := workers.eth.nativePreviewOnce(ctx, &st); err != nil || rpc.fullCalls.Load() != 0 || buyer(tradeA)["confirmation_state"] != nil {
		t.Fatal("native preview default OFF", err)
	}
	workers.eth.cfg.NativeBuyerPreview = true
	if e = workers.eth.nativePreviewOnce(ctx, &st); e != nil {
		t.Fatal("native preview", e)
	}
	if pa, pb := buyer(tradeA), buyer(tradeB); pa["status"] != float64(1) || pa["confirmation_state"] != "confirming" || pb["confirmation_state"] != nil || rpc.fullCalls.Load() != 1 || rpc.nativeReceipts.Load() != 2 {
		t.Fatal("native exact preview isolation", pa, pb, rpc.fullCalls.Load(), rpc.nativeReceipts.Load())
	}
	if n, err := settlement.SettleEthereumNativeNext(ctx, db); err != nil || n {
		t.Fatal("native preview leaked into settlement", n, err)
	}
	for range 2 {
		if err := workers.eth.nativePreviewOnce(ctx, &st); err != nil {
			t.Fatal(err)
		}
	}
	if rpc.fullCalls.Load() != 2 || buyer(tradeA)["confirmation_state"] != "confirming" {
		t.Fatal("repeated poll duplicated full reads or lost positive")
	}
	// The cached hit is higher than finalized but the provider claims
	// both blocks have the same timestamp. A fresh matching hash alone is
	// not evidence of a coherent unfinalized transfer on that chain.
	rpc.badFinalTime.Store(true)
	if err := workers.eth.nativePreviewOnce(ctx, &st); !errors.Is(err, ethsource.ErrEvidence) || buyer(tradeA)["confirmation_state"] != nil || rpc.fullCalls.Load() != 2 {
		t.Fatal("cached native hit with contradictory finalized time", err)
	}
	rpc.badFinalTime.Store(false)
	st.last = 106
	if err := workers.eth.nativePreviewOnce(ctx, &st); err != nil || buyer(tradeA)["confirmation_state"] != "confirming" {
		t.Fatal("restore coherent native hint", err)
	}
	st.last = 108
	rpc.orphan.Store(true)
	if e = workers.eth.nativePreviewOnce(ctx, &st); e != nil || buyer(tradeA)["confirmation_state"] != nil || rpc.fullCalls.Load() != 3 {
		t.Fatal("changed canonical hash did not retract native hint", e)
	}
	rpc.orphan.Store(false)
	// A cycle starting after a missed tick may reacquire the real transfer;
	// once finalized, the slow buyer row is not "waiting for the network".
	st.last = 106
	if e = workers.eth.nativePreviewOnce(ctx, &st); e != nil || buyer(tradeA)["confirmation_state"] != "confirming" {
		t.Fatal("reacquire", e)
	}
	rpc.unfinalized.Store(false)
	if e = workers.eth.nativePreviewOnce(ctx, &st); e != nil || buyer(tradeA)["confirmation_state"] != nil || buyer(tradeA)["status"] != float64(1) {
		t.Fatal("finalized but not yet settled native hint", e)
	}
	rpc.fullMatched.Store(0)
	rpc.nativeReceipts.Store(0)
	// Restart paused. Previously issued invoices retain a working checkout and
	// the valid receipt can still settle, while new native invoices are refused.
	web.Close()
	workers = newWorkers(false)
	web = open()
	login()
	create(projectA, etherMain, "must-not-issue", 503)
	if replay := create(projectA, etherAlias, externalID, 200); replay["trade_id"] != tradeA {
		t.Fatal("OFF changed already issued intent")
	}
	rpc.inclusion.Store(inclusion)
	for range 3 {
		if _, e := workers.eth.scanNativeOnce(ctx); e != nil {
			t.Fatal("discover native", e)
		}
	}
	if rpc.fullMatched.Load() != 1 || rpc.nativeReceipts.Load() != 2 {
		t.Fatalf("native A/B duplicated block lookup, or requested unsupported receipt: block=%d receipts=%d", rpc.fullMatched.Load(), rpc.nativeReceipts.Load())
	}
	for _, v := range []struct {
		n                        int64
		recipient, state, reason string
	}{
		{790, addrA, "verified", ""},
		{791, addrB, "unsupported", "nonordinary_gas_limit"},
		{792, addrB, "reverted", "failed_receipt"},
	} {
		var r, state, reason, amount string
		e := db.QueryRowContext(ctx, `SELECT recipient_hex,disposition,coalesce(reason,''),trunc(amount_raw)::text
            FROM huetix_m0.eth_native_inbox WHERE tx_id=$1`, ethFixtureHash(v.n)).Scan(&r, &state, &reason, &amount)
		if e != nil || r != v.recipient || state != v.state || reason != v.reason || amount != raw {
			t.Fatal("native durable classification", v.n, state, reason, e)
		}
	}
	for i := 0; i < 2; i++ {
		worked, e := settlement.SettleEthereumNativeNext(ctx, db)
		if e != nil || worked != (i == 0) {
			t.Fatal("unexpected settlement/replay", i, worked, e)
		}
	}
	if pa, pb := buyer(tradeA), buyer(tradeB); pa["status"] != float64(2) || pa["tx_hash"] != ethFixtureHash(790) || pb["status"] != float64(1) {
		t.Fatal("ordinary transaction not Paid, or unsupported/reverted B credited", pa, pb)
	}
	event := "ethereum-mainnet:" + ethFixtureHash(790) + ":native_transfer"
	var body []byte
	if e = db.QueryRowContext(ctx, "SELECT signed_body FROM huetix_m0.callback_outbox WHERE event_id=$1 AND trade_id=$2", event, tradeA).Scan(&body); e != nil {
		t.Fatal(e)
	}
	var signed map[string]json.RawMessage
	if e = json.Unmarshal(body, &signed); e != nil || string(signed["token_contract"]) != "null" || signed["event_index"] != nil || string(signed["decimals"]) != "18" || string(signed["actual_amount_raw"]) != strconv.Quote(raw) {
		t.Fatal("native signed body wrong domain", e)
	}
	shops, e := database.Open(ctx, "host=/tmp port=5544 user=eth_fixture_shop dbname=eth_shop sslmode=disable")
	if e != nil {
		t.Fatal(e)
	}
	defer shops.Close()
	if e = receiver.InstallIsolatedEthereumMerchant(ctx, shops); e != nil {
		t.Fatal(e)
	}
	site := receiver.FixedSite{ID: projectA, KeyVersion: "2", SigningMaterial: fixtureKey}
	shop := httptest.NewTLSServer(receiver.EthereumMerchantHandler(shops, site, addrA))
	defer shop.Close()
	queue := delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: ethDualAssetMerchantTransport{shop, dest}}
	for i := 0; i < 2; i++ {
		worked, e := queue.Step(ctx)
		if e != nil || worked != (i == 0) {
			t.Fatal("unexpected callback", i, worked, e)
		}
	}
	var credits, effects, acked, other int
	if e = shops.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE site=$1 AND event_id=$2 AND trade_id=$3 AND method='ethereum.eth' AND credited_raw=$4),
	 count(*) FILTER (WHERE site<>$1 OR event_id<>$2 OR trade_id<>$3) FROM isolated_ethereum_credit_v1`, projectA, event, tradeA, raw).Scan(&credits, &other); e != nil || credits != 1 || other != 0 {
		t.Fatal("merchant credit must be one for A and none for B", credits, other, e)
	}
	if e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),(SELECT count(*) FROM huetix_m0.callback_delivery WHERE event_id=$1 AND state='delivered' AND attempts=1)`, event).Scan(&effects, &acked); e != nil || effects != 1 || acked != 1 {
		t.Fatal("wrong gateway effect or ACK", effects, acked, e)
	}
	t.Log("ordinary native 21000-gas receipt Paid once; padded/reverted B stayed Waiting; stock alias and OFF/restart preserve immutable order; merchant awarded one 18-decimal credit")
}
