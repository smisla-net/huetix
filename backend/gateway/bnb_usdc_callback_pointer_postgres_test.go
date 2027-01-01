package gateway_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
	"golang.org/x/crypto/bcrypt"
)

const mixedBNBUSDCFixture = "HUETIX_BNB_USDC_POINTER_FIXTURE_SOCKET"
const mixedUSDCProfile = "epusdt-bsc-usdc-v1"

type mixedBNBPointerRPC struct {
	*joinNativeChain
	checkedCodeHash atomic.Value
}

func (f *mixedBNBPointerRPC) Call(ctx context.Context, method string, args []any) (json.RawMessage, error) {
	result, err := f.joinNativeChain.Call(ctx, method, args)
	if err == nil && method == "eth_getCode" && string(result) == `"0x"` {
		// The stock verifier still requires the canonical EIP-1898 hash.
		f.checkedCodeHash.Store(args[1].(map[string]any)["blockHash"].(string))
	}
	return result, err
}

func mixedUSDCAnchorEndpoint(t *testing.T) *httptest.Server {
	t.Helper()
	const head uint64 = 400
	anchor := map[string]string{"number": bnbQty(head), "hash": bnbWorkerHash(head), "timestamp": bnbQty(uint64(time.Now().Unix()))}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
			ID     int               `json:"id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		var out any
		switch req.Method {
		case "eth_chainId":
			out = "0x38"
		case "eth_getBlockByNumber":
			if len(req.Params) != 2 || (string(req.Params[0]) != `"finalized"` && string(req.Params[0]) != `"0x190"`) || string(req.Params[1]) != "false" {
				w.WriteHeader(400)
				return
			}
			out = anchor
		default:
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": out})
	}))
	t.Cleanup(s.Close)
	return s
}

// Default strict compatibility and one explicitly qualified USDC successor.
// Two genuine runtime lanes share the one immutable callback-version history
// and the normal owner API. Only chain data, BNB quote and egress are fixtures.
func TestStockBNBUSDCSharedCallbackPointerPostgres(t *testing.T) {
	socket := os.Getenv(mixedBNBUSDCFixture)
	if socket == "" {
		t.Skip("requires marked disposable PostgreSQL 18.6 Unix socket")
	}
	exact, err := filepath.EvalSymlinks(socket)
	if err != nil || exact != socket || !filepath.IsAbs(socket) || strings.ContainsAny(socket, " \\':=\n\r\t") ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-bnb-pointer-pg.") || filepath.Base(socket) != "socket" {
		t.Fatal("refusing non-fixture socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const name = "huetix_bnb_usdc_pointer"
	const marker = "huetix-test:bnb-usdc-pointer"
	const runtime = "bnb_pointer_runtime"
	open := func(role string) *sql.DB {
		t.Helper()
		d, err := database.Open(ctx, fmt.Sprintf("host=%s port=5432 dbname=%s user=%s sslmode=disable", socket, name, role))
		if err != nil {
			t.Fatal("fixture database unavailable", err)
		}
		t.Cleanup(func() { d.Close() })
		bnbJoinEqual(t, ctx, d, role+":"+name+":"+marker+":180006:unix", `SELECT current_user||':'||current_database()||':'||
		   coalesce(shobj_description(oid,'pg_database'),'')||':'||current_setting('server_version_num')||':'||
		   CASE WHEN inet_server_addr() IS NULL THEN 'unix' ELSE 'tcp' END
		   FROM pg_database WHERE datname=current_database()`)
		return d
	}
	mig, db := open("bnb_pointer_migrate"), open(runtime)
	bnbJoinEqual(t, ctx, mig, "true", `SELECT (to_regnamespace('huetix_m0') IS NULL)::text`)
	steps := gateway.RuntimeMigrations(true, true)
	if err := database.Migrate(ctx, mig, runtime, steps); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckRuntime(ctx, db, steps); err != nil {
		t.Fatal(err)
	}

	const nameOwner = "fixture-pointer-owner"
	const password = "fixture-only-callback-pointer-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := gateway.HTTPConfig{OwnerOrigin: ownerOrigin, CheckoutOrigin: buyerOrigin, Username: nameOwner, PasswordHash: string(hash), OwnerAssets: fstest.MapFS{
		"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
		"assets/owner-cookie-testHash01.js": {Data: []byte("/* fixture only */")},
	}}
	openOwner := func(pay gateway.PaymentServices) (*httptest.Server, runtimeClient) {
		t.Helper()
		handler, err := gateway.NewHTTP(db, cfg, pay)
		if err != nil {
			t.Fatal(err)
		}
		s := httptest.NewTLSServer(handler)
		t.Cleanup(s.Close)
		c := runtimeClient{t: t, server: s}
		raw, cookies := c.request("POST", ownerOrigin, "/api/auth/login", map[string]string{"username": nameOwner, "password": password}, "", 200)
		if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
			t.Fatal("stock owner auth did not issue the expected scope cookie")
		}
		c.ownerCookie, c.csrf = cookies[0], field(t, decode(t, raw), "csrf_token")
		return s, c
	}
	initial, base := openOwner(gateway.PaymentServices{TONCatalog: true})
	created, _ := base.request("POST", ownerOrigin, "/api/admin/projects", map[string]string{"name": "mixed pointer fixture"}, "", 201)
	project := field(t, decode(t, created), "project_id")
	const priorVersion = 1
	const reservedVersion = 4
	addr := bnbAddr("a")
	// Test-only credentials and unused route; egress is explicitly disabled
	// by the test delivery sender before starting the production workers.
	const callback = "https://fixture-both.example.org/callback"
	const key = "synthetic-bnb-usdc-callback-pointer-key"
	p := "/api/admin/projects/" + project
	base.request("PUT", ownerOrigin, p+"/address", map[string]string{"address": addr}, "", 200)
	base.request("POST", ownerOrigin, p+"/callback", map[string]string{"destination": callback, "signing_key": key, "ton_contract": "epusdt-ton-memo-v1"}, "", 200)
	initial.Close()
	// An independent rail may already have frozen newer callback history
	// without moving the shared pointer. Reserve an unused fixture version;
	// do not use the old pointer plus one as the USDC successor.
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile)
	 SELECT project_id,$2,destination,signing_key,ton_profile FROM huetix_m0.callback_versions WHERE (project_id,version)=($1,$3)`,
		project, reservedVersion, priorVersion)

	// Existing, checked BSC-ERC20 watch is an explicit prerequisite to
	// admission; the local fixture has never held any real transaction.
	bnbJoinExec(t, ctx, db, `UPDATE huetix_m0.recipients SET start_height=100 WHERE address=$1`, addr)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,100,$2,true)`, addr, bnbWorkerHash(100))

	dir := t.TempDir()
	write := func(n string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	k := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	approval, err := json.Marshal([]map[string]string{{"project_id": project, "destination": callback, "key_sha256": k}})
	if err != nil {
		t.Fatal(err)
	}
	u := mixedUSDCAnchorEndpoint(t)
	usdc := gateway.USDCRuntimeConfig{Schema: true, Issuance: true, SourceFile: write("source", []byte(u.URL+"\n")), ReceiverFile: write("receiver", approval)}
	chain := &joinNativeChain{head: 100, at: map[uint64]uint64{100: uint64(time.Now().Add(-time.Second).Unix())}, blocks: map[uint64][]joinNativeTx{}}
	recorded := &mixedBNBPointerRPC{joinNativeChain: chain}
	recorded.checkedCodeHash.Store("")
	source, err := bnbsource.NewGrossDirectVerifier(recorded, addr)
	if err != nil {
		t.Fatal(err)
	}
	pilot := bnbstore.GrossPilot{Project: project, Recipient: addr, Destination: callback, CallbackVersion: priorVersion, KeyDigest: k, SourceDigest: strings.Repeat("7", 64)}
	configuredBeforeUpdate := pilot
	configuredBeforeUpdate.USDCSuccessorCallbackVersion = reservedVersion
	// A matching current recipient and a fresh gross proof cannot use a
	// successor binding to create a virgin native lane.
	boundary, err := source.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := source.CheckGrossDirectRecipient(ctx, boundary, addr)
	if err != nil || !proof.ValidFor(source, addr) {
		t.Fatal("virgin admission fixture did not have fresh stock proof", err)
	}
	store := bnbstore.Store{DB: db}
	if err = store.AdmitGrossPilot(ctx, configuredBeforeUpdate, source, proof); !errors.Is(err, bnbstore.ErrInvalid) {
		t.Fatal("successor configuration admitted a virgin BNB lane", err)
	}
	bnbJoinEqual(t, ctx, db, "0:0:0", `SELECT (SELECT count(*) FROM huetix_m0.bnb_gross_pilot)||':'||
	 (SELECT count(*) FROM huetix_m0.bnb_scan_state)||':'||(SELECT count(*) FROM huetix_m0.bnb_watch)`)
	t.Log("fresh recipient proof cannot admit a virgin BNB lane with configured successor")

	var quoteCount atomic.Int32
	start := func(pilot bnbstore.GrossPilot) (runtimeClient, func()) {
		t.Helper()
		w, err := gateway.NewWorkers(db, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.ConfigureUSDC(usdc); err != nil {
			t.Fatal(err)
		}
		if err := w.ConfigureBNBForTest(pilot, source, true, func(context.Context) (bnbstore.NativeQuote, error) {
			quoteCount.Add(1)
			return bnbstore.NativeQuote{Method: bnbJoinNet, RateUSDPerAsset: "600", SourceVersion: bnbstore.NativeQuoteSource, ObservedAt: time.Now().UTC()}, nil
		}); err != nil {
			t.Fatal(err)
		}
		w.SetBNBDeliverySenderForTest(nativeOrdinarySenderFunc(func(context.Context, delivery.Message) delivery.Result { return delivery.TransportFailure }))
		_, c := openOwner(w.Payments())
		proc, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = w.Run(proc) }()
		return c, func() { stop(); <-done }
	}
	c, halt := start(pilot)
	defer halt()
	wait := func(reason string, f func() bool) {
		t.Helper()
		for end := time.Now().Add(8 * time.Second); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(25 * time.Millisecond) {
			if f() {
				return
			}
		}
		t.Fatal(reason)
	}
	wait("stock native runtime did not admit the isolated receipt scope", func() bool {
		return bnbJoinScan(t, ctx, db, `SELECT count(*)::text FROM huetix_m0.bnb_gross_pilot`) == "1"
	})
	chain.next()
	wait("stock BNB scope not ready on the original version", func() bool {
		raw, _ := c.request("GET", ownerOrigin, p+"/bnb", nil, "", 200)
		v := decode(t, raw).Data
		return v["enabled"] == true && v["receiving_ready"] == true && v["callback_compatible"] == true
	})
	const oldRef = "stock-bnb-before-usdc-opt-in"
	newIntent := func(ref string) map[string]string {
		return map[string]string{"external_order_id": ref, "amount": "0.01", "trade_type": bnbJoinNet}
	}
	result, _ := c.request("POST", ownerOrigin, p+"/payments", newIntent(oldRef), "", 201)
	trade := field(t, decode(t, result), "trade_id")
	bnbJoinEqual(t, ctx, db, "1:waiting", `SELECT callback_version||':'||status FROM huetix_m0.orders WHERE trade_id=$1`, trade)
	info, _ := c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": trade}, "", 200)
	value, err := strconv.ParseUint(field(t, decode(t, info), "actual_amount_raw"), 10, 64)
	if err != nil || value == 0 {
		t.Fatal("ordinary BNB checkout omitted its exact wei")
	}

	waitFresh := func(height uint64) {
		wait("native source did not prove fresh next head independently of the callback pointer", func() bool {
			return recorded.checkedCodeHash.Load().(string) == bnbWorkerHash(height) && bnbJoinScan(t, ctx, db, `SELECT
			 (height=$1 AND accepted_height=height AND accepted_hash=block_hash AND NOT probe_checking AND held_hash IS NULL
			  AND extract(epoch FROM clock_timestamp())-block_time BETWEEN 0 AND 19)::text
			 FROM huetix_m0.bnb_scan_state WHERE singleton`, height) == "true"
		})
	}
	mustDeny := func(ref, expectedCounts string) {
		t.Helper()
		cap, _ := c.request("GET", ownerOrigin, p+"/bnb", nil, "", 200)
		if s := decode(t, cap).Data; s["enabled"] != false || s["callback_compatible"] != false || s["receiving_ready"] != false {
			t.Fatal("unbound BNB callback did not block capability independently of source health")
		}
		before := quoteCount.Load()
		refused, _ := c.request("POST", ownerOrigin, p+"/payments", newIntent(ref), "", 503)
		if decode(t, refused).Error.Code != "payment_not_ready" || quoteCount.Load() != before {
			t.Fatal("unbound BNB callback attempted pricing or did not fail closed")
		}
		bnbJoinEqual(t, ctx, db, expectedCounts, `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||
		 (SELECT count(*) FROM huetix_m0.bnb_amount_reservations)`)
	}

	// The current pointer is still the original vN, and the source
	// remains healthy after a fresh process check. Configured mode cannot
	// fall back to vN even though that exact vN just issued normally.
	halt()
	recorded.checkedCodeHash.Store("")
	c, halt = start(configuredBeforeUpdate)
	defer halt()
	waitFresh(101)
	bnbJoinEqual(t, ctx, db, "1", `SELECT callback_version::text FROM huetix_m0.projects WHERE id=$1`, project)
	mustDeny("must-not-fall-back-to-vn-before-usdc-opt-in", "1:1")
	t.Log("configured successor refused new BNB while original vN remained current and source remained fresh")
	halt()
	c, halt = start(pilot)
	defer halt()

	// The ordinary stock owner transition is separately authorized by
	// the test fixture; read the committed version before making a pin.
	setUSDC := func(enabled bool) int64 {
		t.Helper()
		input := `{"enabled":false}`
		if enabled {
			input = `{"enabled":true,"callback_contract":"epusdt-bsc-usdc-v1"}`
		}
		req, err := http.NewRequestWithContext(ctx, "POST", c.server.URL+p+"/usdc", strings.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = strings.TrimPrefix(ownerOrigin, "https://")
		req.Header.Set("Origin", ownerOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Huetix-CSRF", c.csrf)
		req.AddCookie(c.ownerCookie)
		resp, err := c.server.Client().Do(req)
		if err != nil {
			t.Fatal("ordinary owner USDC transition transport", err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("ordinary owner USDC transition returned HTTP %d", resp.StatusCode)
		}
		var v int64
		if err := db.QueryRowContext(ctx, `SELECT callback_version FROM huetix_m0.projects WHERE id=$1`, project).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	nextVersion := setUSDC(true)
	if nextVersion <= reservedVersion {
		t.Fatal("owner USDC failed to advance the actual immutable history")
	}
	bnbJoinEqual(t, ctx, db, fmt.Sprintf("%d:1:true:true:true:true", nextVersion), `SELECT p.callback_version||':'||g.callback_version||':'||
	  (cur.destination=orig.destination)||':'||(cur.signing_key=orig.signing_key)||':'||
	  (cur.ton_profile IS NOT DISTINCT FROM orig.ton_profile)||':'||(cur.bsc_usdc_profile=$2)
	  FROM huetix_m0.projects p JOIN huetix_m0.bnb_gross_pilot g ON g.project_id=p.id
	  JOIN huetix_m0.callback_versions orig ON (orig.project_id,orig.version)=(p.id,g.callback_version)
	  JOIN huetix_m0.callback_versions cur ON (cur.project_id,cur.version)=(p.id,p.callback_version)
	  WHERE p.id=$1 AND p.callback_version=$3`, project, mixedUSDCProfile, nextVersion)
	usdcView, _ := c.request("GET", ownerOrigin, p+"/usdc", nil, "", 200)
	if usdcState := decode(t, usdcView).Data; usdcState["enabled"] != true || usdcState["enrolled"] != true {
		t.Fatal("actual USDC POST did not enrol the typed lane")
	}
	chain.next()
	waitFresh(102)
	mustDeny("must-not-auto-follow-usdc-version", "1:1")
	existing, _ := c.request("POST", ownerOrigin, p+"/payments", newIntent(oldRef), "", 200)
	if field(t, decode(t, existing), "trade_id") != trade {
		t.Fatal("old immutable BNB invoice could not replay")
	}

	// First prove the pre-existing immutable obligation while neither
	// runtime is allowed to mint on an unapproved shared version.
	chain.next(joinNativeTx{addr, "0x", value, "0x1"})
	assertFrozen := func(trade string, raw uint64) []byte {
		t.Helper()
		wait("previous pinned BNB order did not settle with new issuance unavailable", func() bool {
			return bnbJoinScan(t, ctx, db, `SELECT (status='paid')::text FROM huetix_m0.orders WHERE trade_id=$1`, trade) == "true"
		})
		bnbJoinEqual(t, ctx, db, "1:1:1:1", `SELECT o.callback_version||':'||b.key_version||':'||(
		 SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=o.trade_id AND bnb_typed)||':'||(
		 SELECT count(*) FROM huetix_m0.bnb_settlement_results WHERE trade_id=o.trade_id AND disposition='booked')
		 FROM huetix_m0.orders o JOIN huetix_m0.callback_outbox b USING(trade_id)
		 WHERE o.trade_id=$1 AND b.destination=$2 AND octet_length(b.signed_body)>0`, trade, callback)
		var frozen []byte
		if err := db.QueryRowContext(ctx, `SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1`, trade).Scan(&frozen); err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		dec := json.NewDecoder(bytes.NewReader(frozen))
		dec.UseNumber()
		if err := dec.Decode(&fields); err != nil {
			t.Fatal("BNB signed outbox did not contain typed JSON")
		}
		signature, ok := fields["signature"].(string)
		delete(fields, "signature")
		if !ok || !merchanttest.VerifyFlatSignature(fields, key, signature) || fields["trade_id"] != trade ||
			fields["actual_amount_raw"] != strconv.FormatUint(raw, 10) || fields["trade_type"] != bnbJoinNet {
			t.Fatal("BNB outbox lost the original version, signature or exact native facts")
		}
		return frozen
	}
	frozen := assertFrozen(trade, value)
	t.Log("strict default refused new BNB after real USDC opt-in while preserving earlier settled vN's signed bytes")

	// Stop the only runtime, then opt in using only the exact version read
	// after the stock USDC COMMIT. No durable BNB profile was edited.
	halt()
	pilot.USDCSuccessorCallbackVersion = nextVersion
	c, halt = start(pilot)
	defer halt()
	chain.next()
	waitFresh(104)
	wait("fresh authorized USDC successor never reopened BNB", func() bool {
		cap, _ := c.request("GET", ownerOrigin, p+"/bnb", nil, "", 200)
		v := decode(t, cap).Data
		return v["enabled"] == true && v["receiving_ready"] == true && v["callback_compatible"] == true
	})
	newTerms := newIntent("bnb-vn-during-exact-usdc-successor")
	newTerms["amount"] = "0.02"
	out, _ := c.request("POST", ownerOrigin, p+"/payments", newTerms, "", 201)
	newTrade := field(t, decode(t, out), "trade_id")
	bnbJoinEqual(t, ctx, db, "1:waiting", `SELECT callback_version||':'||status FROM huetix_m0.orders WHERE trade_id=$1`, newTrade)
	newInfo, _ := c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": newTrade}, "", 200)
	newValue, err := strconv.ParseUint(field(t, decode(t, newInfo), "actual_amount_raw"), 10, 64)
	if err != nil || newValue == 0 || newValue == value {
		t.Fatal("successor BNB checkout omitted its distinct exact wei")
	}
	t.Log("configured actual successor kept BNB issuing, but new BNB invoice still pinned original vN")

	offVersion := setUSDC(false)
	if offVersion <= nextVersion {
		t.Fatal("fixture USDC opt-out did not advance to a distinct version")
	}
	mustDeny("bnb-no-fallback-after-usdc-opt-out", "2:2")
	const otherKey = "synthetic-rotated-bnb-usdc-callback-key"
	for _, k := range []string{otherKey, key} {
		c.request("POST", ownerOrigin, p+"/callback", map[string]string{"destination": callback,
			"signing_key": k, "ton_contract": "epusdt-ton-memo-v1"}, "", 200)
	}
	restored := setUSDC(true)
	if restored <= offVersion || restored == nextVersion {
		t.Fatal("A-to-B-to-A fixture did not reach a newer callback version")
	}
	bnbJoinEqual(t, ctx, db, "true", `SELECT (now.destination=approved.destination AND now.signing_key=approved.signing_key
	 AND now.ton_profile IS NOT DISTINCT FROM approved.ton_profile
	 AND now.bsc_usdc_profile=approved.bsc_usdc_profile AND now.version<>approved.version)::text
	 FROM huetix_m0.projects p JOIN huetix_m0.callback_versions now ON (now.project_id,now.version)=(p.id,p.callback_version)
	 JOIN huetix_m0.callback_versions approved ON (approved.project_id,approved.version)=(p.id,$2)
	 WHERE p.id=$1 AND now.version=$3`, project, nextVersion, restored)
	chain.next()
	waitFresh(105)
	mustDeny("bnb-never-follow-equal-fields-on-another-version", "2:2")

	// The invoice issued under the compatibility window retains its own
	// vN even through opt-out and an A-to-B-to-A callback rotation.
	chain.next(joinNativeTx{addr, "0x", newValue, "0x1"})
	_ = assertFrozen(newTrade, newValue)
	again := assertFrozen(trade, value)
	if !bytes.Equal(frozen, again) {
		t.Fatal("later stock transitions rewrote the earlier frozen BNB body")
	}
	bnbJoinEqual(t, ctx, db, "1", `SELECT callback_version::text FROM huetix_m0.bnb_gross_pilot WHERE singleton`)
	t.Log("opt-out and equal-material newer rotation closed new BNB; both original vN obligations settled once without rewrites")
}
