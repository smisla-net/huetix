package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	receiver "github.com/smisla-net/huetix/tests/pilot/epusdt_receiver"
	"golang.org/x/crypto/bcrypt"
)

type mountedDelegatedBlocks struct {
	head ethsource.Heads
	read func(ethsource.Header, ethsource.Header, int64, []string) (ethnative.DelegatedDiscovery, error)
}

func (f mountedDelegatedBlocks) Heads(context.Context) (ethsource.Heads, error) {
	return f.head, nil
}

func (f mountedDelegatedBlocks) DiscoverDelegated(_ context.Context, final, start ethsource.Header, end int64, recipients []string) (ethnative.DelegatedDiscovery, error) {
	return f.read(final, start, end, recipients)
}

type mountedDelegatedReceiptCase struct {
	event   ethnative.Event
	before  *big.Int
	after   *big.Int
	gasUsed int64
}

func newMountedDelegatedProofTLS(t *testing.T, final, latest ethsource.Header, pin string, cases []mountedDelegatedReceiptCase) (*ethnative.Client, func()) {
	t.Helper()
	beneficiary := "0x" + strings.Repeat("9", 40)
	byTx := make(map[string]int, len(cases))
	for i, c := range cases {
		if beneficiary == c.event.To || beneficiary == c.event.From {
			t.Fatal("fixture block beneficiary must be distinct from receiving and sending addresses")
		}
		byTx[c.event.TxHash] = i
	}
	receipts, traces := make([]atomic.Int32, len(cases)), make([]atomic.Int32, len(cases))
	numeric := func(n int64) string { return fmt.Sprintf("0x%x", n) }
	wantTrace := map[string]any{"tracer": "prestateTracer", "timeout": "5s",
		"tracerConfig": map[string]any{"diffMode": true, "disableStorage": true}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			JSONRPC string
			ID      int
			Method  string
			Params  []any
		}
		reject := func(why string) {
			t.Errorf("unexpected local delegated proof RPC: %s", why)
			w.WriteHeader(http.StatusBadRequest)
		}
		d := json.NewDecoder(io.LimitReader(r.Body, 8193))
		if r.TLS == nil || r.Method != http.MethodPost || r.URL.Path != "/" || r.URL.RawQuery != "" ||
			d.Decode(&call) != nil || d.Decode(new(any)) != io.EOF || call.JSONRPC != "2.0" || call.ID != 1 {
			reject("HTTP/JSON-RPC envelope")
			return
		}
		var result any
		switch call.Method {
		case "eth_chainId":
			if len(call.Params) != 0 {
				reject("chain parameters")
				return
			}
			result = "0x1"
		case "eth_getBlockByNumber":
			if len(call.Params) != 2 || call.Params[1] != false {
				reject("numbered header parameters")
				return
			}
			h := final
			switch call.Params[0] {
			case "latest":
				h = latest
			case "finalized", numeric(final.Height):
			default:
				reject("unserved block")
				return
			}
			result = map[string]any{"number": numeric(h.Height), "hash": h.Hash, "timestamp": numeric(h.Time),
				"miner": beneficiary}
		case "eth_getTransactionReceipt", "debug_traceTransaction":
			if len(call.Params) < 1 {
				reject("missing exact transaction")
				return
			}
			tx, _ := call.Params[0].(string)
			i, ok := byTx[tx]
			if !ok {
				reject("unexpected transaction")
				return
			}
			c := cases[i]
			if call.Method == "eth_getTransactionReceipt" {
				if len(call.Params) != 1 {
					reject("receipt parameters")
					return
				}
				receipts[i].Add(1)
				e := c.event
				result = map[string]any{"transactionHash": tx, "blockHash": e.BlockHash,
					"blockNumber": numeric(e.Height), "transactionIndex": numeric(e.TxIndex),
					"from": e.From, "to": e.To, "status": "0x1", "gasUsed": numeric(c.gasUsed), "logs": []any{}}
			} else {
				if len(call.Params) != 2 || !reflect.DeepEqual(call.Params[1], wantTrace) {
					reject("exact prestate diff parameters")
					return
				}
				traces[i].Add(1)
				result = map[string]any{
					"pre":  map[string]any{c.event.To: map[string]string{"balance": "0x" + c.before.Text(16), "code": pin}},
					"post": map[string]any{c.event.To: map[string]string{"balance": "0x" + c.after.Text(16)}},
				}
			}
		default:
			reject("unserved method")
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result}); err != nil {
			t.Error("local delegated proof response failed")
		}
	}))
	t.Cleanup(srv.Close)
	addr, ok := srv.Listener.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		t.Fatal("delegated proof TLS listener must be loopback only")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{addr.IP},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(10 * time.Minute),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	ca := filepath.Join(bundle, "proof.pem")
	if err = os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	// The named delegated-mounted suite runs this case as the only test in its
	// process. Configure roots before the stock client makes its first TLS call;
	// do not inject a transport, skip verification, or trust the hosted defaults.
	t.Setenv("SSL_CERT_FILE", ca)
	t.Setenv("SSL_CERT_DIR", bundle)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	client, err := ethnative.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client, func() {
		t.Helper()
		for i := range cases {
			if receipts[i].Load() != 1 || traces[i].Load() != 1 {
				t.Fatalf("expected one actual TLS receipt and trace for control %d, got %d/%d", i, receipts[i].Load(), traces[i].Load())
			}
		}
	}
}

func TestEthereumDelegatedMountedPaymentPG(t *testing.T) {
	ctx, m, db := ethereumFixturePG(t)
	// crypto/x509 caches system roots for the lifetime of the process. Keep
	// the generated test CA out of any shared or grouped package test run.
	selector := flag.Lookup("test.run")
	if selector == nil || selector.Value.String() != "^TestEthereumDelegatedMountedPaymentPG$" {
		t.Fatal("use the single-case delegated-mounted lab, not a shared test process")
	}
	if e := database.Migrate(ctx, m, "eth_fixture_runtime", EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC().Truncate(time.Second)
	anchor := ethsource.Header{Height: 199, Hash: ethFixtureHash(199), Time: now.Add(-4 * time.Minute).Unix()}
	h := ethsource.Heads{Latest: ethsource.Header{Height: 200, Hash: ethFixtureHash(200), Time: now.Unix()}, Finalized: anchor}
	const enrollment = "http-delegated-fixture"
	const projectB = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	addrB := "0x" + strings.Repeat("b", 40)
	code := "0xef0100" + strings.Repeat("d", 40)
	// Neither startup nor the HTTP handlers should contact standard RPC in
	// this fixture. Control admission and a real local EVM are tested separately.
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected external-path RPC %s", r.URL)
		w.WriteHeader(503)
	}))
	defer rpc.Close()
	srcFile := filepath.Join(t.TempDir(), "source")
	if e := os.WriteFile(srcFile, []byte(rpc.URL), 0600); e != nil {
		t.Fatal(e)
	}
	makeWorkers := func(accept bool) *Workers {
		t.Helper()
		w, e := NewWorkers(db, "")
		if e != nil {
			t.Fatal(e)
		}
		if e = w.ConfigureEthereum(EthereumRuntimeConfig{Schema: true, USDC: true, Native: true, DelegatedSchema: true, SourceFile: srcFile}); e != nil {
			t.Fatal(e)
		}
		w.eth.quoteNative = func(context.Context) (orderstore.TONQuote, error) {
			return orderstore.TONQuote{RateUSDPerAsset: "2000", ObservedAt: time.Now(), SourceVersion: ethrail.NativeQuote}, nil
		}
		if accept {
			d := &delegatedRuntime{now: time.Now, active: map[string]string{nativeBoundaryProject: enrollment}, certifiedUntil: time.Now().Add(time.Minute),
				fresh: map[string]delegatedReadyRoute{nativeBoundaryProject: {progress: ethdelegated.ScopedDiscoveryProgress{
					EnrollmentID: enrollment, ProjectID: nativeBoundaryProject, Recipient: nativeBoundaryAddress, PinnedCode: code, Head: h, End: anchor,
				}, observed: time.Now()}}}
			w.eth.delegated = d
		}
		return w
	}
	// Qualify an ordinary B address through the stock V17 scanner before
	// enrolling A. A must still need no legacy native watch at its first Create.
	workers := makeWorkers(true)
	workers.eth.cfg.NativeIssuance = true
	workers.eth.nativeSource = &nativeBoundariesSource{head: h, plain: true}
	run := func(q string, a ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, a...); e != nil {
			t.Fatal(e)
		}
	}
	run(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','foreign scope')`, projectB)
	run(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,'https://receiver.example.test/hook','other-fixture-signing-secret')`, projectB)
	run(`UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1`, projectB)
	txo, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = workers.eth.setProjectEthereum(ctx, txo, projectB, addrB, true); e != nil {
		t.Fatal(e)
	}
	if e = txo.Commit(); e != nil {
		t.Fatal(e)
	}
	if _, e = workers.eth.scanNativeOnce(ctx); e != nil {
		t.Fatal("ordinary B admission", e)
	}
	setupNativeBoundaryProject(t, ctx, db, workers.eth)
	run(`INSERT INTO huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex,pinned_code) VALUES($1,$2,$3,$4)`, enrollment, nativeBoundaryProject, nativeBoundaryAddress, code)
	run(`INSERT INTO huetix_m0.eth_delegated_watch(enrollment_id,start_height,cursor_height,cursor_hash,cursor_time,checked_at)
VALUES($1,199,199,$2,$3,clock_timestamp())`, enrollment, anchor.Hash, anchor.Time)
	const password = "disposable-only-delegated-owner"
	passHash, e := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	assets := fstest.MapFS{"owner-cookie.html": {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-Test1234.js"></script>`)}, "assets/owner-cookie-Test1234.js": {Data: []byte("/* fixture */")}}
	open := func(w *Workers) *httptest.Server {
		p, e := NewHTTP(db, HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org", Username: "fixture", PasswordHash: string(passHash), OwnerAssets: assets}, w.Payments())
		if e != nil {
			t.Fatal(e)
		}
		u := httptest.NewTLSServer(p)
		t.Cleanup(u.Close)
		return u
	}
	web := open(workers)
	var cookie *http.Cookie
	var csrf string
	req := func(method, path string, data map[string]string, expected int) map[string]any {
		t.Helper()
		var b []byte
		if data != nil {
			b, _ = json.Marshal(data)
		}
		q, e := http.NewRequestWithContext(ctx, method, web.URL+path, bytes.NewReader(b))
		if e != nil {
			t.Fatal(e)
		}
		q.Host = "pay.example.org"
		if strings.HasPrefix(path, "/api/admin/") || strings.HasPrefix(path, "/api/auth/") {
			q.Host = "owner.example.org"
			if cookie != nil {
				q.AddCookie(cookie)
				q.Header.Set("X-Huetix-CSRF", csrf)
			}
		}
		q.Header.Set("Origin", "https://"+q.Host)
		q.Header.Set("Content-Type", "application/json")
		r, e := web.Client().Do(q)
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		if r.StatusCode != expected {
			p, _ := io.ReadAll(io.LimitReader(r.Body, 512))
			t.Fatalf("%s %s status %d want %d: %s", method, path, r.StatusCode, expected, p)
		}
		if strings.HasPrefix(path, "/pay/checkout/") {
			p, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if e != nil || !bytes.Contains(p, []byte(`data-checkout-profile="gateway"`)) {
				t.Fatal("stock checkout missing")
			}
			return nil
		}
		var u struct{ Data map[string]any }
		if e = json.NewDecoder(r.Body).Decode(&u); e != nil {
			t.Fatal(e)
		}
		if path == "/api/auth/login" && len(r.Cookies()) == 1 {
			cookie = r.Cookies()[0]
		}
		return u.Data
	}
	login := func() {
		cookie = nil
		csrf = ""
		csrf, _ = req("POST", "/api/auth/login", map[string]string{"username": "fixture", "password": password}, 200)["csrf_token"].(string)
		if cookie == nil || csrf == "" {
			t.Fatal("stock owner session missing")
		}
	}
	mk := func(project, ext string, want int) map[string]any {
		return req("POST", "/api/admin/projects/"+project+"/payments", map[string]string{"external_order_id": ext, "amount": "0.10", "trade_type": "ethereum.eth", "payment_contract": "ethereum-amount-v1"}, want)
	}
	buyer := func(id string) map[string]any {
		return req("POST", "/api/v1/pay/info", map[string]string{"trade_id": id}, 200)
	}
	diagnostics := func(project, id string, want int) map[string]any {
		t.Helper()
		v := req("GET", "/api/admin/projects/"+project+"/orders/"+id+"/diagnostics", nil, want)
		if want == 200 && (len(v) != 8 || v["trade_id"] != id || v["method"] != ethrail.Native) {
			t.Fatal("wrong diagnostic scope or unexpected fields")
		}
		return v
	}
	unbooked := func(project, id, expected string) {
		t.Helper()
		v := diagnostics(project, id, 200)
		i, _ := v["inclusion"].(map[string]any)
		if v["payment_state"] != "waiting" || v["booking_state"] != "not_recorded" ||
			v["callback"] != nil || len(i) != 1 || i["state"] != expected {
			t.Fatal("wrong pending inclusion, booking or callback")
		}
	}
	login()
	checkOwner := func(project string, want bool) {
		t.Helper()
		v := req("GET", "/api/admin/projects/"+project+"/ethereum-address", nil, 200)
		method, ok := v["eth"].(map[string]any)
		if !ok || v["project_id"] != project || v["callback_compatible"] != true ||
			method["issuance_enabled"] != true || method["receiving_ready"] != want || method["quote_ready"] != want {
			t.Fatalf("unexpected native readiness for %s, want available=%t", project, want)
		}
	}
	// Keep the in-memory routing proof fresh while only A's durable watch
	// changes. B remains an ordinary direct recipient throughout.
	checkOwner(nativeBoundaryProject, true)
	run(`UPDATE huetix_m0.eth_delegated_watch SET held=true WHERE enrollment_id=$1`, enrollment)
	checkOwner(nativeBoundaryProject, false)
	mk(nativeBoundaryProject, "delegated-held-refused", 503)
	checkOwner(projectB, true)
	run(`UPDATE huetix_m0.eth_delegated_watch SET held=false WHERE enrollment_id=$1`, enrollment)
	checkOwner(nativeBoundaryProject, true)
	create := mk(nativeBoundaryProject, "delegated-mounted-order", 201)
	trade, ok := create["trade_id"].(string)
	if !ok || trade == "" {
		t.Fatal("missing stock trade identity")
	}
	partialTrade, ok := mk(nativeBoundaryProject, "delegated-partial-retained", 201)["trade_id"].(string)
	if !ok || partialTrade == "" || partialTrade == trade {
		t.Fatal("missing distinct stock partial-retained trade identity")
	}
	// Same merchant reference and same wei amount, different project and profile.
	plain, ok := mk(projectB, "delegated-mounted-order", 201)["trade_id"].(string)
	if !ok || plain == "" || plain == trade || plain == partialTrade {
		t.Fatal("missing independent ordinary B invoice")
	}
	req("GET", "/pay/checkout/"+plain, nil, 200)
	plainWaiting := buyer(plain)
	if plainWaiting["ethereum_native_payment_profile"] != "plain-direct-v1" || plainWaiting["status"] != float64(1) ||
		plainWaiting["confirmation_state"] != nil || plainWaiting["chain_id"] != float64(1) {
		t.Fatal("ordinary B profile or scope changed")
	}
	workers.eth.cfg.NativeIssuance = false
	mk(projectB, "not-permitted", 503)
	diagnostics(projectB, trade, 404)
	diagnostics(nativeBoundaryProject, plain, 404)
	unbooked(nativeBoundaryProject, trade, "not_recorded")
	unbooked(projectB, plain, "not_recorded")
	req("GET", "/pay/checkout/"+trade, nil, 200)
	waiting := buyer(trade)
	if waiting["status"] != float64(1) || waiting["ethereum_native_payment_profile"] != "eip7702-direct-v1" ||
		waiting["confirmation_state"] != nil {
		t.Fatal("preproof checkout must wait with immutable delegated gas advice")
	}
	if _, leaked := create["ethereum_native_payment_profile"]; leaked {
		t.Fatal("buyer gas advice changed the owner Create response")
	}
	loadTerms := func(id string) (string, time.Time) {
		t.Helper()
		var raw string
		var created time.Time
		var legacy int
		if err := db.QueryRowContext(ctx, `SELECT trunc(o.payable_raw)::text,o.created_at,
 (SELECT count(*) FROM huetix_m0.eth_scan_watch WHERE recipient_hex=$2)
 FROM huetix_m0.orders o JOIN huetix_m0.eth_delegated_order d USING(trade_id)
 WHERE o.trade_id=$1 AND o.eth_delegated_enrollment_id=$3`, id, nativeBoundaryAddress, enrollment).Scan(&raw, &created, &legacy); err != nil || legacy != 0 {
			t.Fatal("stock delegated Create required ordinary watch", legacy, err)
		}
		return raw, created
	}
	raw, created := loadTerms(trade)
	if raw != "50000000000000" || waiting["actual_amount_raw"] != raw || plainWaiting["actual_amount_raw"] != raw ||
		waiting["chain_id"] != float64(1) || waiting["token"] == plainWaiting["token"] {
		t.Fatal("ordinary and delegated terms did not preserve exact same wei and distinct recipients")
	}
	partialRaw, partialCreated := loadTerms(partialTrade)
	exactAmount, exactOK := new(big.Int).SetString(raw, 10)
	partialAmount, partialOK := new(big.Int).SetString(partialRaw, 10)
	if !exactOK || !partialOK || exactAmount.Sign() <= 0 || partialAmount.Cmp(big.NewInt(1)) <= 0 || raw == partialRaw {
		t.Fatal("stock amount reservations did not produce two distinct positive wei amounts")
	}
	// Restart with issuance OFF: immutable stock replay and checkout remain,
	// and already committed work still proceeds in the separate worker.
	web.Close()
	off := makeWorkers(false)
	web = open(off)
	login()
	mk(nativeBoundaryProject, "new-with-off", 503)
	if replay := mk(projectB, "delegated-mounted-order", 200); replay["trade_id"] != plain {
		t.Fatal("OFF replay changed B identity")
	}
	if replay := mk(nativeBoundaryProject, "delegated-mounted-order", 200); replay["trade_id"] != trade {
		t.Fatal("OFF replay changed identity")
	}
	end := ethsource.Header{Height: 201, Hash: ethFixtureHash(201), Time: max(created.Unix(), partialCreated.Unix()) + 1}
	latest := ethsource.Header{Height: 205, Hash: ethFixtureHash(205), Time: end.Time + 1}
	txid, partialTx := ethFixtureHash(7702), ethFixtureHash(7703)
	partial := ethnative.Event{TxHash: partialTx, From: "0x" + strings.Repeat("c", 40), To: nativeBoundaryAddress, Raw: partialRaw,
		Height: end.Height, BlockHash: end.Hash, Time: end.Time, TxIndex: 0, Type: 2, GasLimit: 45000}
	event := ethnative.Event{TxHash: txid, From: "0x" + strings.Repeat("f", 40), To: nativeBoundaryAddress, Raw: raw,
		Height: end.Height, BlockHash: end.Hash, Time: end.Time, TxIndex: 1, Type: 2, GasLimit: 45000}
	discovery, e := ethdelegated.NewDiscoveryWorker(db, mountedDelegatedBlocks{
		head: ethsource.Heads{Latest: latest, Finalized: end},
		read: func(final, start ethsource.Header, limit int64, recipients []string) (ethnative.DelegatedDiscovery, error) {
			if final != end || start != anchor || limit != end.Height || len(recipients) != 1 || recipients[0] != nativeBoundaryAddress {
				return ethnative.DelegatedDiscovery{}, ethsource.ErrEvidence
			}
			return ethnative.DelegatedDiscovery{End: end, Candidates: []ethnative.Event{partial, event}}, nil
		},
	}, delegatedPendingLimit)
	if e != nil {
		t.Fatal(e)
	}
	var effects int
	if e = db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.payment_effects").Scan(&effects); e != nil || effects != 0 {
		t.Fatal("unproved payment reached finance")
	}
	// The first successful receipt forwarded one wei; its positive retained net
	// is therefore less than its gross invoice amount. In the next transaction
	// that account starts at the same post-balance and retains the full value.
	proof, checkProofWire := newMountedDelegatedProofTLS(t, end, latest, code, []mountedDelegatedReceiptCase{
		{event: partial, before: big.NewInt(1), after: partialAmount, gasUsed: 36000},
		{event: event, before: partialAmount, after: new(big.Int).Add(partialAmount, exactAmount), gasUsed: 22000},
	})
	if heads, err := proof.Heads(ctx); err != nil || heads != (ethsource.Heads{Latest: latest, Finalized: end}) {
		t.Fatal("stock proof client failed authenticated loopback TLS/finality admission", err)
	}
	wq, e := ethdelegated.NewWorker(ethdelegated.PGProofQueue{DB: db}, proof, "fixture-local-tls-delegated-source")
	if e != nil {
		t.Fatal(e)
	}
	eventID := ethrail.Network + ":" + txid + ":native_transfer"
	shops, e := database.Open(ctx, "host=/tmp port=5544 user=eth_fixture_shop dbname=eth_shop sslmode=disable")
	if e != nil {
		t.Fatal(e)
	}
	defer shops.Close()
	if e = receiver.InstallIsolatedEthereumMerchant(ctx, shops); e != nil {
		t.Fatal(e)
	}
	shop := httptest.NewTLSServer(receiver.EthereumMerchantHandler(shops, receiver.FixedSite{ID: nativeBoundaryProject, KeyVersion: "2", SigningMaterial: "fixture-eth-merchant-secret"}, nativeBoundaryAddress))
	defer shop.Close()
	// The actual launcher owns cancellation and resumes all three delegated
	// loops with an empty issuance map. No mock path writes financial rows.
	// Ordinary B source is deliberately OFF in this restart: B demonstrates
	// tenant isolation and stable terms, not ordinary-native source recovery.
	off.eth.source, off.eth.nativeSource = nil, nil
	off.eth.delegated = &delegatedRuntime{now: time.Now, discovery: discovery, proofs: wq}
	off.delivery.Sender = ethDualAssetMerchantTransport{shop, "https://receiver.example.test/hook"}
	// Hold only the project update lock used by settlement. Discovery and
	// proof may finish in the real launcher; checkout uses a plain read.
	bookingGate, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer bookingGate.Rollback()
	var locked string
	if e = bookingGate.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR NO KEY UPDATE`,
		nativeBoundaryProject).Scan(&locked); e != nil {
		t.Fatal(e)
	}
	running, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- off.Run(running) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("workers did not stop")
		}
	})
	proofDeadline := time.Now().Add(10 * time.Second)
	for {
		var positive, negative bool
		e = db.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM huetix_m0.eth_delegated_positive WHERE (tx_id,trade_id,project_id)=($1,$3,$5)),
 EXISTS(SELECT 1 FROM huetix_m0.eth_delegated_job j JOIN huetix_m0.eth_delegated_fact f USING(tx_id)
         WHERE (j.tx_id,f.trade_id,f.project_id)=($2,$4,$5) AND j.state='negative')`,
			txid, partialTx, trade, partialTrade, nativeBoundaryProject).Scan(&positive, &negative)
		if e != nil {
			t.Fatal(e)
		}
		if positive && negative {
			break
		}
		if time.Now().After(proofDeadline) {
			t.Fatal("delegated proofs did not finish while settlement was blocked")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Only the positive, not-yet-booked proof consumes backlog capacity.
	// Test the durable predicate in isolation; issuance stays OFF.
	probe := orderstore.EthereumNativeRoute{EnrollmentID: enrollment, LatestHeight: latest.Height, LatestTime: latest.Time,
		FinalizedHeight: end.Height, FinalizedTime: end.Time, PendingLimit: 1}
	if probe.DurableReadyForOwner(ctx, db, nativeBoundaryProject, nativeBoundaryAddress) {
		t.Fatal("positive proof awaiting settlement did not exhaust its scoped limit")
	}
	probe.PendingLimit = 2
	if !probe.DurableReadyForOwner(ctx, db, nativeBoundaryProject, nativeBoundaryAddress) {
		t.Fatal("negative proof or ordinary B incorrectly consumed A's remaining capacity")
	}
	// Reopen the buyer reader with no delegated runtime or preview memory.
	// The positive receipt remains useful without any fresh provider call.
	web.Close()
	web = open(makeWorkers(false))
	login()
	proved, rejected := buyer(trade), buyer(partialTrade)
	if proved["status"] != float64(1) || proved["confirmation_state"] != "network_confirmed" ||
		proved["ethereum_native_payment_profile"] != "eip7702-direct-v1" ||
		proved["tx_hash"] != nil || proved["trade_url"] != nil ||
		rejected["status"] != float64(1) || rejected["confirmation_state"] != nil {
		t.Fatal("reopened buyer did not distinguish exact proof from uncredited or partial transfer")
	}
	unbooked(nativeBoundaryProject, trade, "network_confirmed")
	unbooked(nativeBoundaryProject, partialTrade, "not_recorded")
	unbooked(projectB, plain, "not_recorded")
	if e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects)
 + (SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&effects); e != nil || effects != 0 {
		t.Fatal("displaying finalized proof changed settlement or outbox")
	}
	if e = bookingGate.Rollback(); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var sent int
		if e = shops.QueryRowContext(ctx, "SELECT count(*) FROM isolated_ethereum_credit_v1").Scan(&sent); e != nil {
			t.Fatal(e)
		}
		var resolved bool
		if e = db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM huetix_m0.eth_delegated_job j JOIN huetix_m0.eth_delegated_fact f USING(tx_id)
 WHERE f.tx_id=$1 AND f.trade_id=$2 AND f.project_id=$3 AND j.state='negative'
  AND j.last_error='outside_profile' AND j.attempts=1 AND j.lease_until IS NULL)`,
			partialTx, partialTrade, nativeBoundaryProject).Scan(&resolved); e != nil {
			t.Fatal(e)
		}
		var acknowledged bool
		if e = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.callback_delivery
 WHERE event_id=$1 AND state='delivered' AND attempts=1 AND delivered_at IS NOT NULL)`, eventID).Scan(&acknowledged); e != nil {
			t.Fatal(e)
		}
		if sent == 1 && resolved && acknowledged {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("OFF workers did not discover, prove, settle and notify")
		}
		time.Sleep(20 * time.Millisecond)
	}
	checkProofWire()
	// Merchant credit, the durable gateway ACK and owner diagnostics must
	// agree. The merchant check below remains independent from notification.
	detail := req("GET", "/api/admin/projects/"+nativeBoundaryProject+"/orders/"+trade, nil, 200)
	if detail["project_id"] != nativeBoundaryProject || detail["trade_id"] != trade ||
		detail["trade_type"] != ethrail.Native || detail["payment_state"] != "paid" ||
		detail["amount_raw"] != raw || detail["tx_hash"] != txid {
		t.Fatal("saved order detail not bound to the settled transfer")
	}
	paidOwner := diagnostics(nativeBoundaryProject, trade, 200)
	inc, _ := paidOwner["inclusion"].(map[string]any)
	ack, _ := paidOwner["callback"].(map[string]any)
	if paidOwner["payment_state"] != "paid" || paidOwner["booking_state"] != "recorded" ||
		len(inc) != 2 || inc["state"] != "recorded" || inc["included_at"] != time.Unix(end.Time, 0).UTC().Format(time.RFC3339) ||
		len(ack) != 3 || ack["state"] != "acknowledged" || ack["claim_count"] != float64(1) || ack["acknowledged_at"] == nil {
		t.Fatal("owner diagnostics did not bind the exact inclusion second, booking and ACK")
	}
	diagnostics(projectB, trade, 404)
	unbooked(projectB, plain, "not_recorded")
	unbooked(nativeBoundaryProject, partialTrade, "not_recorded")
	if b := buyer(plain); b["status"] != float64(1) || b["tx_hash"] != nil || b["confirmation_state"] != nil {
		t.Fatal("A proof appeared on same-amount ordinary B")
	}
	var financeBoundary bool
	if e = db.QueryRowContext(ctx, `SELECT
 EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_positive p JOIN huetix_m0.eth_delegated_job j USING(tx_id)
  WHERE p.tx_id=$1 AND p.trade_id=$2 AND p.project_id=$5 AND p.recipient_hex=$6 AND p.raw=$7::text::numeric
   AND p.pinned_code=$8 AND p.pre_wei=$9::text::numeric AND p.post_wei=p.pre_wei+p.raw AND p.gas_used=22000
   AND j.state='positive' AND j.attempts=1)
 AND (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$2 AND project_id=$5 AND eth_delegated_tx_id=$1)=1
 AND (SELECT count(*) FROM huetix_m0.callback_outbox
      WHERE trade_id=$2 AND project_id=$5 AND event_id=$10 AND octet_length(signed_body)>0)=1
 AND (SELECT count(*) FROM huetix_m0.payment_effects)=1
 AND (SELECT count(*) FROM huetix_m0.callback_outbox)=1
 AND (SELECT count(*) FROM huetix_m0.callback_delivery)=1
 AND NOT EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_positive WHERE tx_id=$3 OR trade_id=$4)
 AND NOT EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_disposition WHERE tx_id=$3 OR trade_id=$4)
 AND NOT EXISTS (SELECT 1 FROM huetix_m0.payment_effects WHERE eth_delegated_tx_id=$3 OR trade_id=$4)
 AND NOT EXISTS (SELECT 1 FROM huetix_m0.callback_outbox WHERE trade_id=$4)`,
		txid, trade, partialTx, partialTrade, nativeBoundaryProject, nativeBoundaryAddress, raw, code, partialRaw, eventID).Scan(&financeBoundary); e != nil || !financeBoundary {
		t.Fatal("retained/partial financial boundary was not exact", e)
	}
	if still := buyer(partialTrade); still["status"] != float64(1) {
		t.Fatal("partial retained value is not Paid")
	}
	if paid := buyer(trade); paid["status"] != float64(2) || paid["tx_hash"] != txid ||
		paid["confirmation_state"] != nil || paid["ethereum_native_payment_profile"] != waiting["ethereum_native_payment_profile"] {
		t.Fatal("paid buyer readback", paid)
	}
	if ok, e := settlement.SettleEthereumDelegatedNext(ctx, db); ok || e != nil {
		t.Fatal("unexpected replay credit", ok, e)
	}
	var credits, foreign int
	if e = shops.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE site=$1 AND event_id=$2 AND trade_id=$3 AND credited_raw=$4),
count(*) FILTER(WHERE site<>$1) FROM isolated_ethereum_credit_v1`, nativeBoundaryProject, eventID, trade, raw).Scan(&credits, &foreign); e != nil || credits != 1 || foreign != 0 {
		t.Fatal("isolated exact merchant credits", credits, foreign, e)
	}
	plainAfter := buyer(plain)
	for _, key := range []string{"trade_id", "trade_type", "network", "chain_id", "status", "address", "address_raw", "token",
		"amount", "actual_amount", "amount_raw", "actual_amount_raw", "created_at", "expired_at", "created_at_utc", "expired_at_utc",
		"ethereum_native_payment_profile"} {
		first, before := plainWaiting[key]
		last, after := plainAfter[key]
		if !before || !after || !reflect.DeepEqual(first, last) {
			t.Fatal("ETH_PROFILE_PLAIN_SIBLING_TERMS_CHANGED", key)
		}
	}
	var plainUnaffected bool
	if err := db.QueryRowContext(ctx, `SELECT
	 NOT EXISTS (SELECT 1 FROM huetix_m0.payment_effects WHERE trade_id=$1 OR project_id=$2)
	 AND NOT EXISTS (SELECT 1 FROM huetix_m0.callback_outbox WHERE trade_id=$1 OR project_id=$2)`,
		plain, projectB).Scan(&plainUnaffected); err != nil || !plainUnaffected {
		t.Fatal("ETH_PROFILE_PLAIN_SIBLING_FINANCIAL_MUTATION")
	}
	var signed, merchantHash []byte
	if err := db.QueryRowContext(ctx, `SELECT b.signed_body FROM huetix_m0.callback_outbox b
	 JOIN huetix_m0.callback_delivery d USING(event_id)
	 WHERE b.event_id=$1 AND b.project_id=$2 AND b.trade_id=$3 AND d.state='delivered' AND d.delivered_at IS NOT NULL`,
		eventID, nativeBoundaryProject, trade).Scan(&signed); err != nil || len(signed) == 0 {
		t.Fatal("ETH_PROFILE_ACKED_FROZEN_BODY")
	}
	if err := shops.QueryRowContext(ctx, `SELECT body_sha256 FROM isolated_ethereum_credit_v1
	 WHERE site=$1 AND event_id=$2 AND trade_id=$3 AND credited_raw=$4`,
		nativeBoundaryProject, eventID, trade, raw).Scan(&merchantHash); err != nil {
		t.Fatal("ETH_PROFILE_MERCHANT_FROZEN_DIGEST")
	}
	exactSignedHash := sha256.Sum256(signed)
	if !bytes.Equal(merchantHash, exactSignedHash[:]) {
		t.Fatal("ETH_PROFILE_MERCHANT_BODY_NOT_FROZEN_GATEWAY_BYTES")
	}
	t.Log("ETH_DELEGATED_TLS_PROOF_VERDICTS: exact retained Paid once; partial retained durable outside_profile, Waiting and zero effect/outbox")
	t.Log("stock owner Create → checkout → OFF restart and replay → running scoped discovery and proof → Paid with tx hash → standard signed TLS callback → one merchant credit; same-reference ordinary B stayed Waiting and isolated")
}
