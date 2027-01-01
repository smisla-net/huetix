package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
	"golang.org/x/crypto/bcrypt"
)

// Synthetic market observation, not a provider availability claim. The actual
// Kraken adapter has its own opt-in network test.
type mountedTRXMarket struct {
	rate       string
	quoteCalls atomic.Int32
	staleReads int32
}

func (*mountedTRXMarket) Qualify(context.Context) error { return nil }
func (s *mountedTRXMarket) Quote(context.Context) (tronquote.Quote, error) {
	if s.quoteCalls.Add(1) <= s.staleReads {
		return tronquote.Quote{}, tronquote.ErrStale
	}
	return tronquote.Quote{RateUSDPerAsset: s.rate, SourceVersion: tronquote.SourceVersion, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}, nil
}

type trxLoopbackTransport struct {
	u  *url.URL
	rt http.RoundTripper
}

func (x trxLoopbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "api.trongrid.io" {
		return nil, fmt.Errorf("unexpected fixture destination: %s", req.URL.Host)
	}
	r := req.Clone(req.Context())
	r.URL.Host = x.u.Host
	r.Host = "api.trongrid.io"
	return x.rt.RoundTrip(r)
}

func TestTRXMountedTransferContractPostgres(t *testing.T) {
	migrationDSN, runtimeDSN := os.Getenv("HUETIX_TRON_TRX_TEST_MIGRATION_DSN"), os.Getenv("HUETIX_TRON_TRX_TEST_RUNTIME_DSN")
	if migrationDSN == "" || runtimeDSN == "" {
		t.Skip("requires disposable PostgreSQL with separate runtime and migration roles")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	open := func(dsn string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	m, db := open(migrationDSN), open(runtimeDSN)
	// Manual go test invocations must not migrate an arbitrary database.
	// The offline runner marks both DSNs' one known disposable fixture.
	for _, conn := range []*sql.DB{m, db} {
		var disposable bool
		err := conn.QueryRowContext(ctx, `SELECT current_database()='tron_trx_mount_fixture'
 AND coalesce(shobj_description(oid,'pg_database'),'')='huetix-test:tron-off'
 FROM pg_database WHERE datname=current_database()`).Scan(&disposable)
		if err != nil || !disposable {
			t.Fatal("refusing to migrate without the exact disposable TRX fixture marker")
		}
	}
	sqlExec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var role string
	if err := db.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx, m, role, ExtendedRuntimeMigrations(true, true, true)); err != nil {
		t.Fatal(err)
	}

	const (
		buyer        = "https://pay.fixture.example.org"
		ownerOrigin  = "https://owner.fixture.example.org"
		hook         = "https://merchant.fixture.example.org/trx"
		signatureKey = "ordinary-native-fixture-secret"
		txid         = "1111111111111111111111111111111111111111111111111111111111111111"
		genesis      = "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc"
	)
	var projects, tokens, trades [2]string
	var addresses [2]tron.Address
	for i := range projects {
		stem := string(rune('a' + i))
		projects[i] = "prj_" + strings.Repeat(stem, 32)
		tokens[i] = "hxp1_" + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{byte(80 + i)}, 32))
		tokenHash := sha256.Sum256([]byte(tokens[i]))
		a, err := tron.ParseAddress("41" + strings.Repeat(stem, 40))
		if err != nil {
			t.Fatal(err)
		}
		addresses[i] = a
		sqlExec(db, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'owner','trx fixture')`, projects[i])
		sqlExec(db, `INSERT INTO huetix_m0.merchant_credentials(id,project_id,label,token_hash,can_read,can_create) VALUES($1,$2,'fixture',$3,true,true)`, "key_"+strings.Repeat(stem, 32), projects[i], tokenHash[:])
		sqlExec(db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)`, projects[i], hook, signatureKey+stem)
		sqlExec(db, `UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1`, projects[i])
	}

	// Time and provider responses are synthetic. Real gateway TLS and real
	// PostgreSQL are used; the production TronGrid client verifies history/body/
	// receipt/block and native execution, without test-inserting any event.
	// Phase state is transmitted on HTTP in sequential calls from this test.
	type phase struct{ headN, headMS, blockMS int64 }
	phases := make(chan phase, 1)
	phases <- phase{headN: 100, headMS: time.Now().Add(-80 * time.Second).UnixMilli()}
	headerID := func(n int64) string { return fmt.Sprintf("%016x", n) + strings.Repeat("e", 48) }
	previewBody := func() map[string]any {
		return map[string]any{"txID": txid, "ret": []any{map[string]any{"contractRet": "SUCCESS"}},
			"raw_data": map[string]any{"contract": []any{map[string]any{"type": "TransferContract", "parameter": map[string]any{
				"type_url": "type.googleapis.com/protocol.TransferContract", "value": map[string]any{
					"owner_address": "41" + strings.Repeat("c", 40), "to_address": addresses[0].Hex, "amount": 400000}}}}}}
	}
	var hits atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := <-phases
		phases <- state
		input := map[string]any{}
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				http.Error(w, "fixture body", 400)
				return
			}
		}
		reject := func() {
			t.Errorf("unexpected provider request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected fixture request", 400)
		}
		var body any
		switch r.URL.Path {
		case "/wallet/getblock":
			switch input["id_or_num"] {
			case "0":
				body = map[string]any{"blockID": genesis, "block_header": map[string]any{"raw_data": map[string]any{"number": 0}}}
			case "130":
				if input["detail"] != true {
					reject()
					return
				}
				body = map[string]any{"blockID": headerID(130), "block_header": map[string]any{"raw_data": map[string]any{"number": 130, "timestamp": state.blockMS}}, "transactions": []any{previewBody()}}
			default:
				reject()
				return
			}
		case "/walletsolidity/getblock":
			if r.Method != http.MethodPost || input["detail"] != false {
				reject()
				return
			}
			n, ms := state.headN, state.headMS
			id := headerID(n)
			switch input["id_or_num"] {
			case nil:
			case "0":
				n, ms, id = 0, 0, genesis
			case "130":
				n, ms, id = 130, state.blockMS, headerID(130)
			default:
				reject()
				return
			}
			body = map[string]any{"blockID": id, "block_header": map[string]any{"raw_data": map[string]int64{"number": n, "timestamp": ms}}}
		case "/v1/accounts/" + addresses[0].Base58 + "/transactions", "/v1/accounts/" + addresses[1].Base58 + "/transactions":
			q := r.URL.Query()
			lo, e := strconv.ParseInt(q.Get("min_timestamp"), 10, 64)
			hi, e2 := strconv.ParseInt(q.Get("max_timestamp"), 10, 64)
			if r.Method != http.MethodGet || e != nil || e2 != nil || (q.Get("only_confirmed") == "true") == (q.Get("only_unconfirmed") == "true") || q.Get("only_to") != "true" || q.Get("contract_address") != "" {
				reject()
				return
			}
			rows := []any{}
			if state.blockMS > 0 && lo <= state.blockMS && state.blockMS <= hi && strings.Contains(r.URL.Path, addresses[0].Base58) {
				hits.Add(1)
				rows = append(rows, map[string]any{"txID": txid, "block_timestamp": state.blockMS, "raw_data": map[string]any{}})
			}
			body = map[string]any{"success": true, "data": rows, "meta": map[string]any{"page_size": len(rows), "at": state.headMS}}
		case "/walletsolidity/gettransactionbyid":
			if r.Method != http.MethodPost || input["value"] != txid {
				reject()
				return
			}
			body = previewBody()
		case "/walletsolidity/gettransactioninfobyid", "/wallet/gettransactioninfobyid":
			if r.Method != http.MethodPost || input["value"] != txid || state.blockMS == 0 {
				reject()
				return
			}
			body = map[string]any{"id": txid, "blockNumber": 130, "blockTimeStamp": state.blockMS,
				"receipt": map[string]any{"net_usage": 270}, "contractResult": []string{""}}
		default:
			reject()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}))
	defer provider.Close()
	u, err := url.Parse(provider.URL)
	if err != nil {
		t.Fatal(err)
	}
	// NewClient's pinned URL and ordinary request logic remain unmodified.
	// This test is not parallel, and only this test process uses the override.
	old := http.DefaultTransport
	http.DefaultTransport = trxLoopbackTransport{u, provider.Client().Transport}
	defer func() { http.DefaultTransport = old }()
	source, err := tron.NewClient("")
	if err != nil {
		t.Fatal(err)
	}
	market := &mountedTRXMarket{rate: "0.250005", staleReads: 3}
	rt := &tronRuntime{db: db, src: source, quoteTRX: market, cfg: TRONRuntimeConfig{Schema: true, TRXIssuance: true}}
	rt.preview = &tronBuyerPreview{db: db, source: source}
	for i := range projects {
		txn, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = rt.setProjectTRON(ctx, txn, projects[i], addresses[i].Base58, true); err != nil {
			txn.Rollback()
			t.Fatal(err)
		}
		if err = txn.Commit(); err != nil {
			t.Fatal(err)
		}
		if err = rt.initWatchOnce(ctx, tronrail.TRX); err != nil {
			t.Fatal(err)
		}
	}
	advance := func(p phase) { <-phases; phases <- p }
	step := func(worker *tronscan.Worker) {
		t.Helper()
		for range 24 {
			more, err := worker.Step(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				return
			}
		}
		t.Fatal("worker did not finish its bounded fixture")
	}
	advance(phase{headN: 120, headMS: time.Now().Add(-2 * time.Second).UnixMilli()})
	rt.scanner = tronscan.NewWorker(db, source)
	step(rt.scanner)

	hash, err := bcrypt.GenerateFromPassword([]byte("owner-local-trx-fixture"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	assets := fstest.MapFS{
		"owner-cookie.html":               {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)},
		"assets/owner-cookie-Test1234.js": {Data: []byte("/* mounted fixture only */")},
	}
	gateway, err := NewHTTP(db, HTTPConfig{OwnerOrigin: ownerOrigin, CheckoutOrigin: buyer, Username: "owner", PasswordHash: string(hash), OwnerAssets: assets}, PaymentServices{tron: rt})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(gateway)
	defer srv.Close()
	request := func(method, path, token string, data map[string]string, status int) ([]byte, http.Header) {
		t.Helper()
		var b []byte
		if data != nil {
			var err error
			b, err = json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
		}
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "pay.fixture.example.org"
		r.Header.Set("Origin", buyer)
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		v, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer v.Body.Close()
		body, err := io.ReadAll(v.Body)
		if err != nil || v.StatusCode != status {
			t.Fatalf("%s %s status=%d want %d (%v) %s", method, path, v.StatusCode, status, err, body)
		}
		return body, v.Header
	}
	extract := func(body []byte) map[string]any {
		t.Helper()
		var v struct{ Data map[string]any }
		if err := json.Unmarshal(body, &v); err != nil || v.Data == nil {
			t.Fatalf("missing response data %v: %s", err, body)
		}
		return v.Data
	}
	const merchant = "/api/merchant/v1/order"
	intent := map[string]string{"external_order_id": "native-local", "trade_type": "tron.trx", "money": "0.10", "fiat": "USD", "payment_contract": "tron-amount-v1"}
	// The first request exhausts both reads. Retrying the same intent
	// sees one more old trade before a fresh trade becomes available.
	checkCounts := func(want int) {
		t.Helper()
		var orders, reservations, windows int
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.orders),
		 (SELECT count(*) FROM huetix_m0.tron_amount_reservations),
		 (SELECT count(*) FROM huetix_m0.tron_scan_tracks WHERE lane='invoice')`).Scan(&orders, &reservations, &windows); err != nil || orders != want || reservations != want || windows != want {
			t.Fatalf("want %d orders, reservations and windows, got %d/%d/%d: %v", want, orders, reservations, windows, err)
		}
	}
	refused, _ := request(http.MethodPost, merchant, tokens[0], intent, 503)
	if !bytes.Contains(refused, []byte("payment_not_ready")) || market.quoteCalls.Load() != 2 {
		t.Fatal("missing stale trade refusal", market.quoteCalls.Load())
	}
	checkCounts(0)
	for i := range projects {
		b, _ := request(http.MethodPost, merchant, tokens[i], intent, 201)
		v := extract(b)
		trade, ok := v["trade_id"].(string)
		if !ok {
			t.Fatal("missing trade ID")
		}
		trades[i] = trade
		if v["network"] != tron.Network || v["trade_type"] != tronrail.TRX || v["address"] != addresses[i].Base58 || v["amount_raw"] != "400000" || v["rate"] != "0.250005" || v["quote_source"] != tronquote.SourceVersion || v["token_contract"] != nil || v["chain_id"] != nil || v["memo_required"] != false {
			t.Fatalf("invoice changed TRX coordinates: %v", v)
		}
		path := "/pay/checkout/" + trade
		if v["payment_url"] != buyer+path {
			t.Fatal("stock checkout URL absent")
		}
		page, h := request(http.MethodGet, path, "", nil, 200)
		if !bytes.Contains(page, []byte("exact-v2")) || h.Get("Cache-Control") != "no-store" {
			t.Fatal("stock checkout page absent")
		}
		b, _ = request(http.MethodGet, merchant+"?external_order_id=native-local", tokens[i], nil, 200)
		if extract(b)["trade_id"] != trade {
			t.Fatal("project readback changed trade")
		}
		b, _ = request(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trade}, 200)
		buy := extract(b)
		if buy["token"] != addresses[i].Base58 || buy["actual_amount_raw"] != "400000" || buy["trade_type"] != tronrail.TRX || buy["payment_uri"] != nil {
			t.Fatal("checkout coordinates changed")
		}
	}
	if trades[0] == trades[1] {
		t.Fatal("projects shared identity")
	}
	market.rate = "0.500000"
	b, _ := request(http.MethodPost, merchant, tokens[0], intent, 200)
	if v := extract(b); v["trade_id"] != trades[0] || v["rate"] != "0.250005" || v["amount_raw"] != "400000" || market.quoteCalls.Load() != 5 {
		t.Fatalf("replay rerated a native invoice: %v", v)
	}

	checkCounts(2)
	block := time.Now().UnixMilli()
	advance(phase{headN: 120, headMS: block - 3000, blockMS: block})
	rt.preview.step(ctx)
	rt.preview.step(ctx)
	for i := range projects {
		b, _ := request(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[i]}, 200)
		buy := extract(b)
		if (buy["confirmation_state"] == "confirming") != (i == 0) || buy["status"] != float64(1) {
			t.Fatalf("native included transfer buyer scope/status: %v", buy)
		}
	}
	// The ordinary client rejects future headers; the worker reads only to
	// 30 s behind the solidified head. Wait for that real test clock instead
	// of bypassing either time guard.
	tick := time.NewTimer(31 * time.Second)
	defer tick.Stop()
	select {
	case <-tick.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	advance(phase{headN: 160, headMS: block + 31000, blockMS: block})
	sqlExec(m, `UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE lane='forward'`)
	step(tronscan.NewWorker(db, source))
	if ok, err := settlement.SettleTRONNext(ctx, db); err != nil || !ok {
		t.Fatalf("native settlement: %t %v", ok, err)
	}
	var effects, outbox int
	var first []byte
	assertSame := func(body []byte) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects), (SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&effects, &outbox); err != nil || effects != 1 || outbox != 1 {
			t.Fatalf("effect and outbox counts %d and %d: %v", effects, outbox, err)
		}
		var statusA, statusB, project, kind, id, keyVersion, method string
		var index int
		var frozen []byte
		if err := db.QueryRowContext(ctx, `SELECT oa.status,ob.status,e.project_id,e.tron_event_kind,e.tron_tx_id,e.tron_event_index,e.tron_method,o.key_version,o.signed_body
  FROM huetix_m0.payment_effects e JOIN huetix_m0.callback_outbox o USING(event_id)
  JOIN huetix_m0.orders oa ON oa.trade_id=e.trade_id
  JOIN huetix_m0.orders ob ON ob.trade_id=$1 WHERE e.trade_id=$2`, trades[1], trades[0]).Scan(&statusA, &statusB, &project, &kind, &id, &index, &method, &keyVersion, &frozen); err != nil {
			t.Fatal(err)
		}
		if statusA != "paid" || statusB != "waiting" || project != projects[0] || kind != "native_transfer" || id != txid || index != 0 || method != tronrail.TRX || keyVersion != "2" {
			t.Fatal("cross-project credit or incorrect native event")
		}
		if body == nil {
			first = append([]byte(nil), frozen...)
		} else if !bytes.Equal(body, frozen) {
			t.Fatal("native callback changed on replay")
		}
	}
	assertSame(nil)
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(first))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		t.Fatal(err)
	}
	sig := payload["signature"]
	delete(payload, "signature")
	if !merchanttest.VerifyFlatSignature(payload, signatureKey+"a", sig) || payload["token_contract"] != "" || payload["event_index"] != "0" || payload["trade_type"] != tronrail.TRX || payload["actual_amount_raw"] != "400000" {
		t.Fatal("native frozen callback failed independent signature or typed wire")
	}
	b, _ = request(http.MethodPost, "/api/v1/pay/info", "", map[string]string{"trade_id": trades[0]}, 200)
	if v := extract(b); v["status"] != float64(2) || v["actual_amount_raw"] != "400000" {
		t.Fatal("mounted checkout did not show Paid with immutable amount")
	}
	beforeReplay := hits.Load()
	sqlExec(m, `UPDATE huetix_m0.tron_scan_tracks SET next_due=clock_timestamp() WHERE lane='overlap'`)
	step(tronscan.NewWorker(db, source))
	if ok, err := settlement.SettleTRONNext(ctx, db); err != nil || ok {
		t.Fatalf("unexpected duplicate settlement: %t %v", ok, err)
	}
	assertSame(first)
	if hits.Load() <= beforeReplay {
		t.Fatal("replay did not actually re-read the native transfer from provider history")
	}
	t.Log("mounted synthetic TRX: native history and solidified body/info/header → owner A Paid; B Waiting; one effect and frozen signed callback; forced overlap after restart unchanged")
}
