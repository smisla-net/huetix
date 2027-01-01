package gateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
	"golang.org/x/crypto/bcrypt"
)

func TestDisposablePostgresTONInvoiceCashflowAndRailIsolation(t *testing.T) {
	mDSN := os.Getenv("HUETIX_TON_QA_MIGRATION_DSN")
	rDSN := os.Getenv("HUETIX_TON_QA_RUNTIME_DSN")
	if mDSN == "" || rDSN == "" {
		t.Skip("disposable native TON PostgreSQL role pair is not configured")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	migrator, err := database.Open(ctx, mDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close()
	db, err := database.Open(ctx, rDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var valid bool
	var role string
	if err = migrator.QueryRowContext(ctx, `SELECT current_database()='huetix_ton_disposable' AND to_regnamespace('huetix_m0') IS NULL`).Scan(&valid); err != nil || !valid {
		t.Fatal("requires virgin huetix_ton_disposable", err)
	}
	if err = db.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	steps := gateway.Migrations()
	if len(steps) != 7 {
		t.Fatal("unexpected versions")
	}
	if err = database.Migrate(ctx, migrator, role, steps[:6]); err != nil {
		t.Fatal(err)
	}
	if err = database.CheckRuntime(ctx, db, steps[:6]); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = database.Migrate(ctx, migrator, role, steps); err != nil {
			t.Fatal(err)
		}
	}
	if err = database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}
	if err = database.CheckRuntime(ctx, db, steps[:6]); err == nil {
		t.Fatal("old binary must not be assumed rollback-compatible")
	}

	const username = "ton-fixture-owner"
	const password = "disposable-ton-password"
	pw, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	config := gateway.HTTPConfig{OwnerOrigin: ownerOrigin, CheckoutOrigin: buyerOrigin, Username: username, PasswordHash: string(pw), OwnerAssets: fstest.MapFS{
		"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
		"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture */")},
	}}
	payments := gateway.PaymentServices{TONCatalog: true, TONReady: func(string) bool { return true },
		TONQuote: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "3", SourceVersion: "fixture", ObservedAt: time.Now()}, nil
		},
		TONUSDTQuote: func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "0.8", SourceVersion: "fixture-usdt", ObservedAt: time.Now()}, nil
		}}

	c := newTONTLSClient(t, db, config, payments)
	login, cookies := c.request("POST", ownerOrigin, "/api/auth/login", map[string]string{"username": username, "password": password}, "", 200)
	c.ownerCookie = cookies[0]
	c.csrf = field(t, decode(t, login), "csrf_token")
	var refs [2]string
	var scopes [2]string
	var tokens [2]string
	var rawOwner [2]string
	var byA, byB wire
	for i, key := range []string{"a", "b"} {
		rawOwner[i] = "0:" + strings.Repeat(key, 64)
		res, _ := c.request("POST", ownerOrigin, "/api/admin/projects", map[string]string{"name": key}, "", 201)
		scopes[i] = field(t, decode(t, res), "project_id")
		p := "/api/admin/projects/" + scopes[i]
		c.request("PUT", ownerOrigin, p+"/ton-address", map[string]string{"address": rawOwner[i]}, "", 200)
		dest := map[string]string{"destination": "https://receiver-" + key + ".example.org/callback", "signing_key": "ton-test-shared-secret-" + key, "ton_contract": "epusdt-ton-memo-v1"}
		c.request("POST", ownerOrigin, p+"/callback", dest, "", 200)
		res, _ = c.request("POST", ownerOrigin, p+"/credentials", map[string]string{"label": "TON orders"}, "", 201)
		tokens[i] = field(t, decode(t, res), "secret")
		_, err = db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_watch(account_raw,last_lt,mc_seqno,source_profile,checked_at,receive_ready,source_state)
    VALUES($1,0,1,'toncenter-v3-finalized-v1',clock_timestamp(),true,'ready')`, rawOwner[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	addr, err := tonsource.ParseAddress(rawOwner[0])
	if err != nil {
		t.Fatal(err)
	}
	c.request("PUT", ownerOrigin, "/api/admin/projects/"+scopes[1]+"/ton-address", map[string]string{"address": addr.Friendly(false)}, "", 409)
	intent := map[string]string{"external_order_id": "demo-42", "trade_type": "ton.gram", "money": "10.00", "fiat": "USD"}
	res, _ := c.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 400)
	if decode(t, res).Error.Code != "memo_contract_required" {
		t.Fatal(string(res))
	}
	intent["payment_contract"] = "ton-memo-v1"
	output, _ := c.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 201)
	byA = decode(t, output)
	memo := field(t, byA, "memo")
	if !regexp.MustCompile(`^[1-9][0-9]{7}$`).MatchString(memo) || !strings.HasSuffix(field(t, byA, "payment_uri"), "&text="+memo) {
		t.Fatal("new native TON invoice must carry the same short code into the transfer")
	}
	// A matching transfer URI cannot make a prefixed comment valid.
	_, err = db.ExecContext(ctx, `INSERT INTO huetix_m0.orders (
	    trade_id,project_id,external_order_id,payable_raw,price_usd,amount_policy,quote_source_version,
	    quote_observed_at,payment_url,callback_version,created_at,expires_at,status,method,
	    ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,ton_payable_amount,
	    ton_payment_contract,ton_payment_uri,ton_start_lt,ton_start_hash)
	  SELECT repeat('X',18),project_id,'invalid-ton-comment',payable_raw,price_usd,amount_policy,quote_source_version,
	    quote_observed_at,replace(payment_url,trade_id,repeat('X',18)),callback_version,created_at,expires_at,status,method,
	    ton_owner_raw,ton_friendly,$2::text,ton_rate_usd_per_asset,ton_payable_amount,
	    ton_payment_contract,split_part(ton_payment_uri,'&text=',1)||'&text='||$2::text,ton_start_lt,ton_start_hash
	  FROM huetix_m0.orders WHERE trade_id=$1`, field(t, byA, "trade_id"), "HX-"+strings.Repeat("a", 32))
	var constraint *pgconn.PgError
	if !errors.As(err, &constraint) || constraint.Code != "23514" || constraint.ConstraintName != "m0_order_rail_shape_v2" {
		t.Fatal("expected the database to reject the prefixed TON memo", err)
	}
	again, _ := c.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 200)
	a2 := decode(t, again)
	if !reflect.DeepEqual(byA.Data, a2.Data) || byA.Data["amount_raw"] != "3333333334" || byA.Data["money"] != "10.00" {
		t.Fatal("first/replay exact quote mismatch", byA.Data, a2.Data)
	}
	output, _ = c.request("POST", buyerOrigin, merchantPath, intent, tokens[1], 201)
	byB = decode(t, output)
	if !regexp.MustCompile(`^[1-9][0-9]{7}$`).MatchString(field(t, byB, "memo")) {
		t.Fatal("second project must receive a numeric TON comment")
	}
	refs[0], refs[1] = field(t, byA, "trade_id"), field(t, byB, "trade_id")
	if byA.Data["memo"] == byB.Data["memo"] || byA.Data["address"] == byB.Data["address"] {
		t.Fatal("project coordinates collided")
	}
	buyer, _ := c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": refs[0]}, "", 200)
	p := decode(t, buyer).Data
	if !reflect.DeepEqual(p["network"], map[string]any{"network": "ton", "crypto": "GRAM", "name": "GRAM (TON)"}) ||
		p["memo"] != memo || p["token"] != byA.Data["address"] || p["created_at"] != byA.Data["created_at"] || p["expired_at"] != byA.Data["expired_at"] ||
		p["actual_amount_raw"] != byA.Data["amount_raw"] || p["actual_amount"] != byA.Data["amount"] || p["money"] != byA.Data["money"] || p["payment_uri"] != byA.Data["payment_uri"] {
		t.Fatal("producer's buyer/merchant wire divergent", p)
	}
	if _, err = db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET receive_ready=false,source_state='unsupported_wallet' WHERE account_raw=$1`, rawOwner[1]); err != nil {
		t.Fatal(err)
	}
	newIntent := map[string]string{"external_order_id": "must-not-issue", "trade_type": "ton.gram", "money": "10.00", "fiat": "USD", "payment_contract": "ton-memo-v1"}
	denied, _ := c.request("POST", buyerOrigin, merchantPath, newIntent, tokens[1], 503)
	if decode(t, denied).Error.Code != "payment_not_ready" {
		t.Fatal(string(denied))
	}
	payments.TONQuote = nil
	payments.TONUSDTQuote = nil
	payments.TONReady = nil
	c2 := newTONTLSClient(t, db, config, payments)
	off, _ := c2.request("POST", buyerOrigin, merchantPath, intent, tokens[0], 200)
	if !reflect.DeepEqual(decode(t, off).Data, byA.Data) {
		t.Fatal("disabling new TON issuance changed replay")
	}
	legacy := map[string]string{"external_order_id": "demo-42", "trade_type": "usdt.bep20", "money": "10.00", "fiat": "USD"}
	c2.request("POST", buyerOrigin, merchantPath, legacy, tokens[0], 409)

	id := bytes.Repeat([]byte{0x31}, 32)
	_, err = db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET last_lt=1,last_hash=$2,last_fingerprint=$2 WHERE account_raw=$1`, rawOwner[0], id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,inbound_hash,tx_at,mc_seqno,shard,block_seqno,raw_amount,memo,mode,review,source_profile,decoder_version,original,fingerprint)
 SELECT 'ton-mainnet',$1,$2,1,0,$2,created_at,1,'8000000000000000',1,payable_raw,convert_to(ton_memo,'UTF8'),$3,'','fixture',$4,'{}',$2
 FROM huetix_m0.orders WHERE trade_id=$5`, rawOwner[0], id, tonsource.NativeUninit, tonsource.NativeDecoderVersion, refs[0])
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,ton_network,ton_account_raw,ton_tx_hash)
 VALUES('untrusted-test',$1,$2,'ton-mainnet',$3,$4)`, scopes[1], refs[1], rawOwner[0], id)
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "23503" {
		t.Fatalf("cross-project native effect not fenced by FK: %v", err)
	}
	// A verified-shaped inbox row without a durable booking must not be
	// inferred as Paid or confirmed for this invoice.
	preBook := tonTimelineRead(t, &c, scopes[0], refs[0], "ton.gram", "waiting", "not_recorded", "not_recorded")
	if preBook["callback"] != nil {
		t.Fatal("inbox alone gained a webhook")
	}
	if ok, err := settlement.SettleTONNext(ctx, db); err != nil || !ok {
		t.Fatal("settle", ok, err)
	}
	if ok, err := settlement.SettleTONNext(ctx, db); err != nil || ok {
		t.Fatal("replayed", ok, err)
	}
	var body []byte
	var sA, sB string
	err = db.QueryRowContext(ctx, `SELECT o.signed_body,a.status,b.status FROM huetix_m0.callback_outbox o
 JOIN huetix_m0.orders a ON a.trade_id=o.trade_id JOIN huetix_m0.orders b ON b.trade_id=$2 WHERE a.trade_id=$1`, refs[0], refs[1]).Scan(&body, &sA, &sB)
	if err != nil || sA != "paid" || sB != "waiting" {
		t.Fatal(sA, sB, err)
	}
	var msg map[string]any
	if err = json.Unmarshal(body, &msg); err != nil || msg["trade_type"] != "ton.gram" || msg["memo"] != byA.Data["memo"] || msg["actual_amount_raw"] != "3333333334" ||
		msg["block_transaction_id"] != strings.Repeat("31", 32) || msg["amount"] != float64(10) || msg["signature"] == nil {
		t.Fatal("callback wire mismatch", msg, err)
	}
	login, cookies = c2.request("POST", ownerOrigin, "/api/auth/login", map[string]string{"username": username, "password": password}, "", 200)
	c2.ownerCookie = cookies[0]
	c2.csrf = field(t, decode(t, login), "csrf_token")
	prefix := "/api/admin/projects/" + scopes[0] + "/orders"
	saved, _ := c2.request("GET", ownerOrigin, prefix+"/"+refs[0], nil, "", 200)
	detail := decode(t, saved).Data
	if detail["address"] != byA.Data["address"] || detail["memo"] != byA.Data["memo"] || detail["amount_raw"] != byA.Data["amount_raw"] ||
		detail["trade_type"] != "ton.gram" || detail["network"] != "ton-mainnet" || detail["payment_state"] != "paid" ||
		detail["tx_hash"] != strings.Repeat("31", 32) || detail["checkout_url"] != byA.Data["payment_url"] {
		t.Fatal("saved own TON detail lost while offline", detail)
	}
	c2.request("GET", ownerOrigin, "/api/admin/projects/"+scopes[1]+"/orders/"+refs[0], nil, "", 404)
	list, _ := c2.request("GET", ownerOrigin, prefix, nil, "", 200)
	rows, ok := decode(t, list).Data["orders"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatal("TON invoice missing from offline project history", string(list))
	}
	if !t.Run("OwnerInvoiceDiagnosticsGRAM", func(t *testing.T) {
		local := c2
		local.t = t
		verifyTONNativeTimeline(t, ctx, db, &local, scopes, refs, tokens[0], rawOwner[0], byA.Data["memo"].(string), id, body)
	}) {
		t.Fatal("native TON timeline failed")
	}
	verifyTONUSDTStorage(t, ctx, db, rDSN, &c, &c2, config, scopes, tokens, rawOwner)

	// Keep one not-yet-covered candidate on each account. A temporary
	// missing predecessor must not write an incident or consume anything.
	newHash, bHash := bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x54}, 32)
	for _, v := range []struct {
		account string
		hash    []byte
		lt      int
	}{{rawOwner[0], newHash, 2}, {rawOwner[1], bHash, 1}} {
		_, err = db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,tx_at,mc_seqno,shard,block_seqno,raw_amount,mode,review,source_profile,decoder_version,original,fingerprint)
		    VALUES('ton-mainnet',$1,$2,$3,0,clock_timestamp(),1,'8000000000000000',1,1,'','not_internal_payment','fixture',$4,'{}',$2)`,
			v.account, v.hash, v.lt, tonsource.NativeDecoderVersion)
		if err != nil {
			t.Fatal(err)
		}
	}
	var contradict, historyFault atomic.Bool
	now := time.Now().UTC().Truncate(time.Second)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/masterchainInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"last": map[string]any{
				"global_id": -239, "gen_utime": strconv.FormatInt(now.Unix(), 10), "workchain": -1, "shard": "8000000000000000",
				"seqno": 2, "root_hash": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x53}, 32))}})
		case "/api/v3/transactions":
			if r.URL.Query().Get("account") != rawOwner[0] {
				http.Error(w, "wrong fixture account", 400)
				return
			}
			isPage := r.URL.Query().Has("end_lt") || r.URL.Query().Has("lt")
			if isPage && historyFault.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"transactions": []any{}, "error": "history temporarily unavailable"})
				return
			}
			rows := []any{}
			if !isPage || contradict.Load() {
				prev := id
				if isPage {
					prev = bytes.Repeat([]byte{0x6a}, 32)
				}
				rows = append(rows, map[string]any{"account": rawOwner[0], "hash": base64.StdEncoding.EncodeToString(newHash), "lt": "2",
					"prev_trans_lt": "1", "prev_trans_hash": base64.StdEncoding.EncodeToString(prev), "now": now.Unix(),
					"mc_block_seqno": 2, "block_ref": map[string]any{"workchain": 0, "shard": "8000000000000000", "seqno": 2},
					"emulated": false, "finality": "finalized", "orig_status": "uninit", "end_status": "uninit",
					"description": map[string]any{"type": "ord", "aborted": true, "destroyed": false},
					"in_msg":      nil, "out_msgs": []any{}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"transactions": rows})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(provider.Close)
	source, err := tonsource.NewClient(tonsource.Config{Endpoint: provider.URL + "/api/v3", PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(source.Close)
	scan, err := tonworker.New(db, source)
	if err != nil {
		t.Fatal(err)
	}
	if advanced, e := scan.Step(ctx); advanced || !errors.Is(e, tonsource.ErrHistoryGap) {
		t.Fatal("pruned gap", advanced, e)
	}
	var incidentCount int
	if e := db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.ton_incidents`).Scan(&incidentCount); e != nil || incidentCount != 0 {
		t.Fatal("temporary gap wrote incident", incidentCount, e)
	}
	// Failures may change only the diagnostic source_state. Require the
	// exact completed frontier and the still-open pinned backward scan,
	// and make sure rejected provider output never stages financial facts.
	type savedProgress struct {
		watch, backfill                   string
		inbox, effects, outbox, incidents int64
	}
	readProgress := func() (savedProgress, string) {
		t.Helper()
		var saved savedProgress
		var diagnostic string
		var exactAnchor bool
		if err := db.QueryRowContext(ctx, `SELECT
		    md5((to_jsonb(w)-'source_state')::text),md5(to_jsonb(b)::text),w.source_state,
		    w.last_lt=1 AND w.last_hash=$2 AND b.next_lt=2 AND b.next_hash=$3,
		    (SELECT count(*) FROM huetix_m0.ton_inbox),
		    (SELECT count(*) FROM huetix_m0.payment_effects),
		    (SELECT count(*) FROM huetix_m0.callback_outbox),
		    (SELECT count(*) FROM huetix_m0.ton_incidents)
		    FROM huetix_m0.ton_watch w JOIN huetix_m0.ton_backfill b USING (network,account_raw)
		    WHERE w.network='ton-mainnet' AND w.account_raw=$1`, rawOwner[0], id, newHash).
			Scan(&saved.watch, &saved.backfill, &diagnostic, &exactAnchor,
				&saved.inbox, &saved.effects, &saved.outbox, &saved.incidents); err != nil ||
			!exactAnchor || saved.watch == "" || saved.backfill == "" {
			t.Fatal("read saved progress", err)
		}
		return saved, diagnostic
	}
	beforeFault, beforeDiagnostic := readProgress()
	historyFault.Store(true)
	scan, err = tonworker.New(db, source)
	if err != nil {
		t.Fatal(err)
	}
	if advanced, e := scan.Step(ctx); advanced || !errors.Is(e, tonsource.ErrWire) {
		t.Fatal("provider fault was not separated from empty history", advanced, e)
	}
	afterFault, afterDiagnostic := readProgress()
	if afterFault != beforeFault {
		t.Fatal("provider fault changed the saved cursor, in-progress range, or financial evidence")
	}
	if beforeDiagnostic != "source_gap" || afterDiagnostic != "provider_unavailable" {
		t.Fatal("provider failure diagnostics did not reflect the distinct source errors")
	}
	historyFault.Store(false)
	contradict.Store(true)
	// New process starts at the same oldest account and reloads the
	// already persisted unfinished range rather than sampling latest.
	scan, err = tonworker.New(db, source)
	if err != nil {
		t.Fatal(err)
	}
	if advanced, e := scan.Step(ctx); advanced || !errors.Is(e, tonsource.ErrHistoryConflict) {
		t.Fatal("proof hold", advanced, e)
	}
	var heldA, heldB, affectedA, evidenceB, unresolvedA bool
	var frontier, expectedHex string
	e := db.QueryRowContext(ctx, `SELECT a.incident,b.incident,ia.incident,ib.incident,
	  NOT EXISTS(SELECT FROM huetix_m0.ton_dispositions td WHERE td.network='ton-mainnet' AND td.account_raw=a.account_raw AND td.tx_hash=$3),
	  trunc(a.last_lt)::text,ti.observed->>'saved_hash'
	  FROM huetix_m0.ton_watch a,huetix_m0.ton_watch b,huetix_m0.ton_inbox ia,huetix_m0.ton_inbox ib,huetix_m0.ton_incidents ti
	  WHERE a.account_raw=$1 AND b.account_raw=$2 AND ia.account_raw=$1 AND ia.tx_hash=$3 AND ib.account_raw=$2 AND ib.tx_hash=$4
	  AND ti.account_raw=$1 AND ti.reason='saved_stop_hash_changed'`, rawOwner[0], rawOwner[1], newHash, bHash).
		Scan(&heldA, &heldB, &affectedA, &evidenceB, &unresolvedA, &frontier, &expectedHex)
	if e != nil || !heldA || heldB || !affectedA || evidenceB || !unresolvedA || frontier != "1" || expectedHex != strings.Repeat("31", 32) {
		t.Fatal("account-local hold evidence", heldA, heldB, affectedA, evidenceB, unresolvedA, frontier, expectedHex, e)
	}
	if ok, e := settlement.SettleTONNext(ctx, db); e != nil || ok {
		t.Fatal("held or incomplete observation settled", ok, e)
	}
	var unchangedBody []byte
	e = db.QueryRowContext(ctx, `SELECT o.signed_body,a.status,b.status FROM huetix_m0.callback_outbox o
	   JOIN huetix_m0.orders a ON a.trade_id=o.trade_id JOIN huetix_m0.orders b ON b.trade_id=$2 WHERE a.trade_id=$1`,
		refs[0], refs[1]).Scan(&unchangedBody, &sA, &sB)
	if e != nil || sA != "paid" || sB != "waiting" || !bytes.Equal(body, unchangedBody) {
		t.Fatal("incident rewrote paid/outbox or foreign invoice", sA, sB, e)
	}

}

func newTONTLSClient(t *testing.T, db *sql.DB, cfg gateway.HTTPConfig, p gateway.PaymentServices) runtimeClient {
	t.Helper()
	h, err := gateway.NewHTTP(db, cfg, p)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	return runtimeClient{t: t, server: s}
}

// Exercises real scoped wire, decimal quantization and financial PG joins
// using already verified-shaped inbox facts; TON Center getters and inbound
// jetton ABI are exercised by the separate exact source/connected fixtures.
func verifyTONUSDTStorage(t *testing.T, ctx context.Context, db *sql.DB, runtimeDSN string, c, offline *runtimeClient, config gateway.HTTPConfig, projects, tokens, owners [2]string) {
	t.Helper()
	master, e := tonsource.ParseAddress(orderstore.TONUSDTMaster)
	if e != nil {
		t.Fatal(e)
	}
	var wallets, ids, memos [2]string
	authRoot := bytes.Repeat([]byte{0x61}, 32)
	for i, wallet := range []string{"0:" + strings.Repeat("c", 64), "0:" + strings.Repeat("d", 64)} {
		wallets[i] = wallet
		_, e = db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_usdt_bindings(owner_raw,wallet_raw,master_raw,lookup_mc_seqno,lookup_root,source_profile)
		 VALUES($1,$2,$3,1,$4,'toncenter-v3-finalized-v1')`, owners[i], wallet, master.Raw(), authRoot)
		if e != nil {
			t.Fatal("binding fixture", e)
		}
		_, e = db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_watch(account_raw,last_lt,mc_seqno,source_profile,checked_at,receive_ready,source_state,method,jetton_owner_raw)
		 VALUES($1,0,1,'toncenter-v3-finalized-v1',clock_timestamp(),true,'ready','usdt.ton',$2)`, wallet, owners[i])
		if e != nil {
			t.Fatal("watch fixture", e)
		}
	}
	verifyTONUSDTGetterFailureIsolation(t, ctx, db, c, config, projects, tokens, owners, wallets)
	// Return the separately injected settlement fixture to a healthy
	// stored-watch snapshot after exercising the negative source states.
	if _, e = db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET source_state='ready',checked_at=clock_timestamp()
	  WHERE method='usdt.ton' AND account_raw IN ($1,$2)`, wallets[0], wallets[1]); e != nil {
		t.Fatal(e)
	}

	intent := map[string]string{"external_order_id": "jetton-demo", "trade_type": "usdt.ton", "money": "10.00", "fiat": "USD", "payment_contract": "ton-memo-v1"}
	held := map[string]string{"external_order_id": "jetton-demo", "trade_type": "usdt.ton", "money": "10.00", "fiat": "USD"}
	out, _ := c.request("POST", buyerOrigin, merchantPath, held, tokens[0], 400)
	if decode(t, out).Error.Code != "memo_contract_required" {
		t.Fatal(string(out))
	}
	for i := range tokens {
		out, _ := c.request("POST", buyerOrigin, merchantPath, intent, tokens[i], 201)
		row := decode(t, out).Data
		ids[i], memos[i] = row["trade_id"].(string), row["memo"].(string)
		wantURI := "ton://transfer/" + row["address"].(string) + "?jetton=" + orderstore.TONUSDTMaster + "&amount=12500000&text=" + memos[i]
		if !regexp.MustCompile(`^[1-9][0-9]{7}$`).MatchString(memos[i]) || row["address_raw"] != owners[i] || row["rate_unit"] != "USD/USDT" || row["amount"] != "12.5" || row["amount_raw"] != "12500000" ||
			row["payment_uri"] != wantURI || row["token_contract"] != orderstore.TONUSDTMaster || row["network"] != "ton-mainnet" || row["decimals"] != float64(6) {
			t.Fatal("merchant USDT wire", row)
		}
		data, _ := c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": ids[i]}, "", 200)
		buyer := decode(t, data).Data
		if buyer["token"] != row["address"] || buyer["payment_uri"] != wantURI || buyer["memo"] != memos[i] ||
			buyer["actual_amount_raw"] != "12500000" || buyer["token_contract"] != orderstore.TONUSDTMaster ||
			buyer["decimals"] != float64(6) || buyer["trade_type"] != "usdt.ton" ||
			!reflect.DeepEqual(buyer["network"], map[string]any{"network": "ton", "crypto": "USDT", "name": "USDT (TON)"}) {
			t.Fatal("buyer USDT wire", buyer)
		}
		out, _ = c.request("POST", buyerOrigin, merchantPath, intent, tokens[i], 200)
		if !reflect.DeepEqual(decode(t, out).Data, row) {
			t.Fatal("USDT replay terms changed")
		}
	}
	if memos[0] == memos[1] {
		t.Fatal("USDT memo reused")
	}
	native := map[string]string{"external_order_id": "jetton-demo", "trade_type": "ton.gram", "money": "10.00", "fiat": "USD", "payment_contract": "ton-memo-v1"}
	c.request("POST", buyerOrigin, merchantPath, native, tokens[0], 409)

	stage := func(i int, mark byte) []byte {
		t.Helper()
		id := bytes.Repeat([]byte{mark}, 32)
		_, e := db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET last_lt=1,last_hash=$2,last_fingerprint=$2 WHERE account_raw=$1`,
			wallets[i], id)
		if e != nil {
			t.Fatal(e)
		}
		_, e = db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,inbound_hash,tx_at,mc_seqno,shard,block_seqno,raw_amount,memo,mode,review,source_profile,decoder_version,original,fingerprint,method,
		    jetton_owner_raw,jetton_master_raw,jetton_code_hash,jetton_verified_mc,jetton_query_id,jetton_forward_ton)
		SELECT 'ton-mainnet',$1,$2,1,0,$2,created_at,1,'8000000000000000',1,payable_raw,convert_to(ton_memo,'UTF8'),
		 'jetton_internal_transfer','','toncenter-v3-finalized-v1',$3,'{}',$2,'usdt.ton',$4,$5,$6,1,0,0
		FROM huetix_m0.orders WHERE trade_id=$7`, wallets[i], id, tonsource.USDTDecoderVersion, owners[i], master.Raw(), authRoot, ids[i])
		if e != nil {
			t.Fatal("USDT forward=0 fixture", e)
		}
		return id
	}
	aHash := stage(0, 0x81)
	_, e = db.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,ton_network,ton_account_raw,ton_tx_hash)
	 VALUES('wrong-usdt-project',$1,$2,'ton-mainnet',$3,$4)`, projects[1], ids[1], wallets[0], aHash)
	var pe *pgconn.PgError
	if !errors.As(e, &pe) || pe.Code != "23503" {
		t.Fatalf("foreign actual USDT receiving account bound to wrong project: %v", e)
	}
	if ok, e := settlement.SettleTONNext(ctx, db); !ok || e != nil {
		t.Fatal("A forward=0", ok, e)
	}
	var a, b string
	var aEvents, bEvents int
	e = db.QueryRowContext(ctx, `SELECT a.status,b.status,(SELECT count(*) FROM huetix_m0.payment_effects e WHERE e.trade_id=a.trade_id),
	  (SELECT count(*) FROM huetix_m0.payment_effects e WHERE e.trade_id=b.trade_id) FROM huetix_m0.orders a,huetix_m0.orders b
	  WHERE a.trade_id=$1 AND b.trade_id=$2`, ids[0], ids[1]).Scan(&a, &b, &aEvents, &bEvents)
	if e != nil || a != "paid" || b != "waiting" || aEvents != 1 || bEvents != 0 {
		t.Fatal("method and project isolation", a, b, aEvents, bEvents, e)
	}
	stage(1, 0x82)
	conf, e := pgx.ParseConfig(runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	var armed atomic.Bool
	armed.Store(true)
	lostReplyDB := sql.OpenDB(tonCommitAckConnector{Connector: stdlib.GetConnector(*conf), armed: &armed})
	defer lostReplyDB.Close()
	if ok, e := settlement.SettleTONNext(ctx, lostReplyDB); ok || !errors.Is(e, errTONCommitReplyLost) || armed.Load() {
		t.Fatal("B did not enter unknown COMMIT outcome", ok, e)
	}
	// A normal fresh ordinary connection reads the real PostgreSQL result.
	if e = db.QueryRowContext(ctx, `SELECT status FROM huetix_m0.orders WHERE trade_id=$1`, ids[1]).Scan(&b); e != nil || b != "paid" {
		t.Fatal("original B transaction did not durably commit", b, e)
	}
	if ok, e := settlement.SettleTONNext(ctx, db); ok || e != nil {
		t.Fatal("settlement repeated despite durable COMMIT", ok, e)
	}
	for i, id := range ids {
		var count int
		var frozen []byte
		e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects e WHERE e.trade_id=$1),signed_body
		  FROM huetix_m0.callback_outbox WHERE trade_id=$1 AND project_id=$2`, id, projects[i]).Scan(&count, &frozen)
		var body map[string]any
		if e != nil || count != 1 || json.Unmarshal(frozen, &body) != nil || body["actual_amount"] != "12.5" ||
			body["actual_amount_raw"] != "12500000" || body["trade_type"] != "usdt.ton" || body["decimals"] != float64(6) ||
			body["memo"] != memos[i] || body["network"] != "ton-mainnet" {
			t.Fatal("frozen USDT callback", count, body, e)
		}
	}
	if !t.Run("OwnerInvoiceDiagnosticsUSDT", func(t *testing.T) {
		local := *offline
		local.t = t
		for i, id := range ids {
			foreign := 1 - i
			local.request("GET", ownerOrigin, tonTimelinePath(projects[foreign], id), nil, "", 404)
			data := tonTimelineRead(t, &local, projects[i], id, "usdt.ton", "paid", "recorded", "recorded", owners[i], wallets[i], memos[i])
			if data["inclusion"].(map[string]any)["included_at"] != data["issued_at"] ||
				!reflect.DeepEqual(data["callback"], map[string]any{"state": "queued"}) {
				t.Fatal("recovered jetton booking or independent callback phase was lost while offline")
			}
		}
	}) {
		t.Fatal("USDT timeline failed")
	}
}

func tonTimelinePath(project, trade string) string {
	return "/api/admin/projects/" + project + "/orders/" + trade + "/diagnostics"
}

// The stock owner mount must expose only the scoped support projection, not
// checkout coordinates, callback secrets, or TON's compound database event ID.
func tonTimelineRead(t *testing.T, c *runtimeClient, project, trade, method, payment, booked, included string, private ...string) map[string]any {
	t.Helper()
	raw, _ := c.request("GET", ownerOrigin, tonTimelinePath(project, trade), nil, "", 200)
	for _, value := range append(private, "ton-mainnet:0:", "event_id", "signed_body", "lease_token", "receiver-", "ton-test-shared-secret", "tx_hash", "signing_key") {
		if value != "" && bytes.Contains(raw, []byte(value)) {
			t.Fatal("unexpected non-diagnostic field in TON timeline")
		}
	}
	data := decode(t, raw).Data
	inclusion, ok := data["inclusion"].(map[string]any)
	if !ok || data["trade_id"] != trade || data["method"] != method || data["payment_state"] != payment ||
		data["booking_state"] != booked || inclusion["state"] != included {
		t.Fatal("incorrect independent TON payment, booking or inclusion state")
	}
	_, hasInclusion := inclusion["included_at"]
	if hasInclusion != (included == "recorded") {
		t.Fatal("missing inclusion timestamp or unexpected stale inclusion")
	}
	return data
}

func verifyTONNativeTimeline(t *testing.T, ctx context.Context, db *sql.DB, c *runtimeClient,
	projects, ids [2]string, bearer, account, memo string, hash, frozen []byte) {
	t.Helper()
	const method = "ton.gram"
	project, trade := projects[0], ids[0]
	read := func(inclusion string) map[string]any {
		return tonTimelineRead(t, c, project, trade, method, "paid", "recorded", inclusion,
			account, memo, strings.Repeat("31", 32))
	}
	path := tonTimelinePath(project, trade)
	missing := *c
	missing.ownerCookie = nil
	missing.request("GET", ownerOrigin, path, nil, "", 403)
	missing.request("GET", ownerOrigin, path, nil, bearer, 403)
	c.request("GET", buyerOrigin, path, nil, "", 404)
	c.request("GET", ownerOrigin, tonTimelinePath(projects[1], trade), nil, "", 404)
	c.request("GET", ownerOrigin, path+"?extra=1", nil, "", 400)
	data := read("recorded")
	if !reflect.DeepEqual(data["callback"], map[string]any{"state": "queued"}) ||
		data["inclusion"].(map[string]any)["included_at"] != data["issued_at"] || data["booked_at"] != nil {
		t.Fatal("verified inclusion, internal booking and frozen-but-unclaimed outbox were conflated")
	}
	assertUnchanged := func(claims int, state string) {
		t.Helper()
		var ok bool
		rows := 0
		if state != "" {
			rows = 1
		}
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects)=1
 AND (SELECT count(*)=1 AND bool_and(project_id=$1 AND trade_id=$2 AND signed_body=$3) FROM huetix_m0.callback_outbox)
 AND (SELECT count(*)=$4 AND coalesce(bool_and(state=$5 AND attempts=$6),true) FROM huetix_m0.callback_delivery)`,
			project, trade, frozen, rows, state, claims).Scan(&ok); err != nil || !ok {
			t.Fatal("diagnostics changed saved bytes, effect count or queue")
		}
	}
	assertUnchanged(0, "")
	q := delivery.PGQueue{DB: db}
	first, found, err := q.ClaimDue(ctx, 30*time.Second)
	if err != nil || !found || first.Attempt != 1 || first.Message.ProjectID != project || first.Message.TradeID != trade ||
		!bytes.Equal(first.Message.Body, frozen) {
		t.Fatal("actual stock queue did not claim the exact A outbox")
	}
	if err := q.Finish(ctx, first, delivery.TransportFailure, time.Minute); err != nil {
		t.Fatal("fixture queue could not record a missing ACK")
	}
	callback := read("recorded")["callback"].(map[string]any)
	if callback["state"] != "retry" || callback["claim_count"] != float64(1) || callback["last_recorded_failure"] != "transport_error" ||
		callback["scheduled_retry_at"] == nil || callback["acknowledged_at"] != nil {
		t.Fatal("retry and no ACK misreported")
	}
	assertUnchanged(1, "retry")
	if retried, err := q.Retry(ctx, project, first.EventID); err != nil || !retried {
		t.Fatal("exact fixture retry could not be scheduled")
	}
	second, found, err := q.ClaimDue(ctx, 30*time.Second)
	if err != nil || !found || second.Attempt != 2 || second.EventID != first.EventID || !bytes.Equal(second.Message.Body, frozen) {
		t.Fatal("retry changed the signed message")
	}
	// A recorded queue ACK, not a network send or merchant credit.
	if err := q.Finish(ctx, second, delivery.ACK, 0); err != nil {
		t.Fatal("fixture ACK was not recorded")
	}
	callback = read("recorded")["callback"].(map[string]any)
	if callback["state"] != "acknowledged" || callback["claim_count"] != float64(2) || callback["acknowledged_at"] == nil ||
		callback["last_recorded_failure"] != nil || callback["scheduled_retry_at"] != nil {
		t.Fatal("delivery ACK was not kept separate from booking")
	}
	mustWrite := func(query string, args ...any) {
		t.Helper()
		res, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal("private fixture state could not be staged")
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatal("private fixture state did not target one row")
		}
	}
	const incidentSQL = "UPDATE huetix_m0.ton_inbox SET incident=$3 WHERE network='ton-mainnet' AND account_raw=$1 AND tx_hash=$2"
	mustWrite(incidentSQL, account, hash, true)
	if !reflect.DeepEqual(read("unavailable")["callback"], callback) {
		t.Fatal("a disputed inclusion erased a saved booking or callback ACK")
	}
	mustWrite(incidentSQL, account, hash, false)
	b := tonTimelineRead(t, c, projects[1], ids[1], method, "waiting", "not_recorded", "not_recorded")
	if b["callback"] != nil {
		t.Fatal("A evidence reached B")
	}
	const statusSQL = "UPDATE huetix_m0.orders SET status=$3 WHERE project_id=$1 AND trade_id=$2"
	mustWrite(statusSQL, projects[1], ids[1], "paid")
	if raw, _ := c.request("GET", ownerOrigin, tonTimelinePath(projects[1], ids[1]), nil, "", 503); decode(t, raw).Error.Code != "order_diagnostics_unavailable" {
		t.Fatal("Paid bit without linked evidence was accepted")
	}
	mustWrite(statusSQL, projects[1], ids[1], "waiting")
	assertUnchanged(2, "delivered")
}

var errTONCommitReplyLost = errors.New("test: PostgreSQL COMMIT acknowledgement lost to application")

type tonCommitAckConnector struct {
	driver.Connector
	armed *atomic.Bool
}

func (c tonCommitAckConnector) Connect(ctx context.Context) (driver.Conn, error) {
	v, e := c.Connector.Connect(ctx)
	if e != nil {
		return nil, e
	}
	conn, ok := v.(*stdlib.Conn)
	if !ok {
		_ = v.Close()
		return nil, errors.New("test connector not PostgreSQL")
	}
	return tonCommitAckConn{Conn: conn, armed: c.armed}, nil
}

type tonCommitAckConn struct {
	*stdlib.Conn
	armed *atomic.Bool
}

func (c tonCommitAckConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, e := c.Conn.BeginTx(ctx, opts)
	if e != nil {
		return nil, e
	}
	return tonCommitAckTx{Tx: tx, armed: c.armed}, nil
}

type tonCommitAckTx struct {
	driver.Tx
	armed *atomic.Bool
}

func (t tonCommitAckTx) Commit() error {
	if e := t.Tx.Commit(); e != nil {
		return e
	}
	if t.armed.Swap(false) {
		return errTONCommitReplyLost
	}
	return nil
}

type tonGetterFaultSource struct {
	cut                    tonsource.Boundary
	getterErr, boundaryErr error
}

func (s *tonGetterFaultSource) Boundary(context.Context) (tonsource.Boundary, error) {
	return s.cut, s.boundaryErr
}
func (*tonGetterFaultSource) Head(context.Context, tonsource.Address, tonsource.Boundary) (tonsource.Transaction, bool, error) {
	return tonsource.Transaction{}, false, nil
}
func (*tonGetterFaultSource) Page(context.Context, tonsource.Address, tonsource.Boundary, tonsource.Cursor, tonsource.Cursor) (tonsource.Page, error) {
	return tonsource.Page{}, tonsource.ErrHistoryGap
}
func (*tonGetterFaultSource) Exact(context.Context, tonsource.Address, tonsource.Boundary, tonsource.Cursor) (tonsource.Transaction, error) {
	return tonsource.Transaction{}, tonsource.ErrHistoryGap
}
func (*tonGetterFaultSource) VerifyUninitialized(context.Context, tonsource.Address, tonsource.Boundary) (bool, error) {
	return true, nil
}
func (s *tonGetterFaultSource) ResolveUSDTWallet(context.Context, tonsource.Address, tonsource.Boundary) (tonsource.JettonBinding, error) {
	return tonsource.JettonBinding{}, s.getterErr
}
func (s *tonGetterFaultSource) VerifyUSDTWallet(context.Context, tonsource.JettonBinding, tonsource.Boundary) (tonsource.JettonWalletProof, error) {
	return tonsource.JettonWalletProof{}, s.getterErr
}

// Real PG/merchant HTTP after a per-getter failure on the same worker.
// The source port is an isolated deterministic fixture, not a live provider.
func verifyTONUSDTGetterFailureIsolation(t *testing.T, ctx context.Context, db *sql.DB, owner *runtimeClient, config gateway.HTTPConfig, projects, tokens, owners, wallets [2]string) {
	t.Helper()
	legacy := "0x" + strings.Repeat("79", 20)
	owner.request("PUT", ownerOrigin, "/api/admin/projects/"+projects[1]+"/address", map[string]string{"address": legacy}, "", 200)
	if _, e := db.ExecContext(ctx, `UPDATE huetix_m0.recipients SET start_height=100 WHERE address=$1`, legacy); e != nil {
		t.Fatal(e)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked)
		VALUES($1,100,$2,true)`, legacy, "0x"+strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	quote := func(context.Context) (orderstore.TONQuote, error) {
		return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: "getter-isolation-fixture", ObservedAt: time.Now()}, nil
	}
	bscQuote := func(context.Context) (orderstore.Quote, error) {
		return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "getter-isolation-fixture", ObservedAt: time.Now()}, nil
	}
	for _, code := range []int{429, 503} {
		source := &tonGetterFaultSource{cut: tonsource.Boundary{Profile: tonsource.ProfileFinalized, MCSeqno: 2, Time: time.Now()},
			getterErr: &tonsource.HTTPError{Status: code, RetryAfter: 7 * time.Second, HasRetryAfter: true}}
		w, e := tonworker.New(db, source)
		if e != nil {
			t.Fatal(e)
		}
		// A has an earlier completed native receipt and the local fake
		// account history is empty; B's own verified native stream is healthy.
		if _, e = w.Step(ctx); !errors.Is(e, tonsource.ErrHistoryGap) {
			t.Fatal("expected isolated old A gap", e)
		}
		if _, e = w.Step(ctx); e != nil || !w.Ready(owners[1]) {
			t.Fatal("B GRAM readiness", e)
		}
		_, e = w.Step(ctx)
		var typed *tonsource.HTTPError
		if !errors.As(e, &typed) || typed.Status != code || !w.Ready(owners[1]) || w.Ready(wallets[0]) {
			t.Fatal("jetton-only getter error closed native or opened USDT", e)
		}
		live := newTONTLSClient(t, db, config, gateway.PaymentServices{TONCatalog: true, TONReady: w.Ready, TONQuote: quote, TONUSDTQuote: quote,
			Quote: bscQuote, Ready: func(context.Context, string) (bool, error) { return true, nil }})
		suffix := strconv.Itoa(code)
		intent := func(method, id string) map[string]string {
			p := map[string]string{"external_order_id": id, "trade_type": method, "money": "10.00", "fiat": "USD"}
			if method != "usdt.bep20" {
				p["payment_contract"] = "ton-memo-v1"
			}
			return p
		}
		live.request("POST", buyerOrigin, merchantPath, intent("ton.gram", "healthy-gram-"+suffix), tokens[1], 201)
		live.request("POST", buyerOrigin, merchantPath, intent("usdt.ton", "blocked-ton-usdt-"+suffix), tokens[0], 503)
		live.request("POST", buyerOrigin, merchantPath, intent("usdt.bep20", "healthy-bsc-"+suffix), tokens[1], 201)
		source.boundaryErr = &tonsource.HTTPError{Status: 503, RetryAfter: 5 * time.Second, HasRetryAfter: true}
		if _, e = w.Step(ctx); e == nil || w.Ready(owners[1]) {
			t.Fatal("genuine shared boundary failure did not revoke TON readiness", e)
		}
		live.request("POST", buyerOrigin, merchantPath, intent("ton.gram", "blocked-shared-gram-"+suffix), tokens[1], 503)
		live.request("POST", buyerOrigin, merchantPath, intent("usdt.ton", "blocked-shared-usdt-"+suffix), tokens[0], 503)
		live.request("POST", buyerOrigin, merchantPath, intent("usdt.bep20", "still-healthy-bsc-"+suffix), tokens[1], 201)
	}
}
