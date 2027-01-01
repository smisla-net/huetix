package gateway_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
	tonaddress "github.com/xssnick/tonutils-go/address"
	"golang.org/x/crypto/bcrypt"
)

const bnbJoinReference = "native-order-a-b"
const bnbJoinWei = "16670000000000"
const bnbJoinNet = "bsc.bnb"

func bnbAddr(lo string) string      { return "0x" + strings.Repeat(lo, 40) }
func bnbQty(n uint64) string        { return "0x" + strconv.FormatUint(n, 16) }
func bnbWorkerHash(n uint64) string { return fmt.Sprintf("0x%064x", n+0xb000) }
func bnbTx(n, i uint64) string      { return fmt.Sprintf("0x%064x", n*1000+i+0x15000) }

type joinNativeTx struct {
	to, input string
	value     uint64
	status    string
}
type joinNativeCodePause struct{ entered, release chan struct{} }

type joinNativeChain struct {
	pause             atomic.Pointer[joinNativeCodePause]
	mu                sync.Mutex
	codeOff           bool
	finalizedDown     bool
	finalizedFailures int
	head              uint64
	at                map[uint64]uint64
	blocks            map[uint64][]joinNativeTx
	receipts          int
}

func (f *joinNativeChain) next(rows ...joinNativeTx) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.advanceLocked(rows...)
}

func (f *joinNativeChain) advanceLocked(rows ...joinNativeTx) {
	f.head++
	f.at[f.head] = uint64(time.Now().Unix())
	f.blocks[f.head] = rows
}
func (f *joinNativeChain) Call(ctx context.Context, method string, args []any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out any
	bad := func() (json.RawMessage, error) {
		return nil, fmt.Errorf("unexpected scoped synthetic native RPC %s: %w", method, bnbsource.ErrEvidence)
	}
	switch method {
	case "eth_chainId":
		if len(args) != 0 {
			return bad()
		}
		out = "0x38"
	case "eth_getBlockByNumber":
		if len(args) != 2 {
			return bad()
		}
		tag, ok := args[0].(string)
		full, fOK := args[1].(bool)
		if !ok || !fOK {
			return bad()
		}
		if tag == "finalized" && f.finalizedDown {
			f.finalizedFailures++
			return nil, bnbsource.ErrUnavailable
		}
		n := f.head
		if tag != "finalized" {
			var err error
			n, err = strconv.ParseUint(strings.TrimPrefix(tag, "0x"), 16, 64)
			if err != nil || n < 100 || n > f.head {
				return bad()
			}
		}
		h := map[string]any{"number": bnbQty(n), "hash": bnbWorkerHash(n), "parentHash": bnbWorkerHash(n - 1), "timestamp": bnbQty(f.at[n])}
		if full {
			rows := make([]map[string]any, 0, len(f.blocks[n]))
			for i, row := range f.blocks[n] {
				rows = append(rows, map[string]any{"hash": bnbTx(n, uint64(i)), "from": bnbAddr("d"), "to": row.to,
					"value": bnbQty(row.value), "input": row.input, "blockNumber": bnbQty(n), "blockHash": bnbWorkerHash(n),
					"transactionIndex": bnbQty(uint64(i)), "chainId": "0x38", "type": "0x0", "gas": "0x5208", "v": "0x93"})
			}
			h["transactions"] = rows
		}
		out = h
	case "eth_getBlockTransactionCountByHash":
		if len(args) != 1 {
			return bad()
		}
		for n := uint64(101); n <= f.head; n++ {
			if args[0] == bnbWorkerHash(n) {
				out = bnbQty(uint64(len(f.blocks[n])))
				break
			}
		}
		if out == nil {
			return bad()
		}
	case "eth_getTransactionReceipt":
		if len(args) != 1 {
			return bad()
		}
		for n := uint64(101); n <= f.head; n++ {
			for i, row := range f.blocks[n] {
				if args[0] != bnbTx(n, uint64(i)) {
					continue
				}
				if row.input != "0x" || row.to == bnbAddr("e") || row.value == 0 {
					return bad()
				}
				out = map[string]any{"transactionHash": args[0], "blockHash": bnbWorkerHash(n), "blockNumber": bnbQty(n),
					"transactionIndex": bnbQty(uint64(i)), "from": bnbAddr("d"), "to": row.to, "gasUsed": "0x5208",
					"status": row.status, "logs": []any{}, "contractAddress": nil, "type": "0x0"}
			}
		}
		if out == nil {
			return bad()
		}
		f.receipts++
	case "eth_getCode":
		if len(args) != 2 || (args[0] != bnbAddr("a") && args[0] != bnbAddr("b")) {
			return bad()
		}
		at, ok := args[1].(map[string]any)
		if !ok || at["requireCanonical"] != true {
			return bad()
		}
		if at["blockHash"] != bnbWorkerHash(f.head) {
			return bad()
		} // Near-current single proof only.
		if p := f.pause.Swap(nil); p != nil {
			close(p.entered)
			select {
			case <-p.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if f.codeOff {
			return nil, bnbsource.ErrUnavailable
		}
		out = "0x"
	default:
		return bad() // Includes history, traces, and ERC20 source calls.
	}
	return json.Marshal(out)
}

func bnbJoinExec(t *testing.T, ctx context.Context, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, q, args...); err != nil {
		t.Fatalf("fixture SQL: %v; %s", err, q)
	}
}
func bnbJoinScan(t *testing.T, ctx context.Context, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	if err := db.QueryRowContext(ctx, q, args...).Scan(&s); err != nil {
		t.Fatalf("fixture read: %v; %s", err, q)
	}
	return s
}
func bnbJoinEqual(t *testing.T, ctx context.Context, db *sql.DB, want, q string, args ...any) {
	t.Helper()
	if got := bnbJoinScan(t, ctx, db, q, args...); got != want {
		t.Fatalf("expected %s got %s; %s", want, got, q)
	}
}

type bnbJoinProject struct{ id, address, token, trade, dest, key string }

func (p bnbJoinProject) path() string { return "/api/admin/projects/" + p.id }

type bnbJoinHTTPSender struct {
	server   *httptest.Server
	projects map[string]bnbJoinProject
}

func (s bnbJoinHTTPSender) Send(ctx context.Context, msg delivery.Message) delivery.Result {
	p, ok := s.projects[msg.ProjectID]
	if !ok || msg.Destination != p.dest || msg.TradeID != p.trade || msg.KeyRef != "project-callback" || msg.KeyVersion != "1" {
		return delivery.PolicyFailure
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.server.URL+"/merchant/"+p.id, bytes.NewReader(msg.Body))
	if err != nil {
		return delivery.TransportFailure
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.server.Client().Do(req)
	if err != nil {
		return delivery.TransportFailure
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 32))
	if err == nil && res.StatusCode == 200 && string(body) == "ok" {
		return delivery.ACK
	}
	return delivery.TransportFailure
}

// Receiver credits in a separate marked merchant database and compares the
// frozen raw body on duplicates. A's first committed credit intentionally
// gets a 503 instead of an ACK; the stock DB queue must retry identical bytes.
func newBNBJoinMerchant(t *testing.T, merchant *sql.DB, projects map[string]bnbJoinProject, pA string) *httptest.Server {
	t.Helper()
	var firstA atomic.Bool
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := projects[strings.TrimPrefix(r.URL.Path, "/merchant/")]
		if !ok || r.TLS == nil || r.Method != http.MethodPost || r.URL.RawQuery != "" {
			w.WriteHeader(404)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		var wire map[string]any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err != nil || dec.Decode(&wire) != nil {
			w.WriteHeader(400)
			return
		}
		_, hasContract := wire["token_contract"]
		event, eventOK := wire["event_id"].(string)
		txHash, hashOK := wire["block_transaction_id"].(string)
		if !eventOK || !hashOK || event != "bsc.bnb:56:"+txHash || hasContract || wire["network"] != "bsc" ||
			wire["order_id"] != bnbJoinReference || wire["trade_id"] != p.trade || wire["token"] != p.address ||
			wire["trade_type"] != bnbJoinNet || wire["crypto"] != "BNB" || wire["chain_id"] != json.Number("56") ||
			wire["decimals"] != json.Number("18") || wire["status"] != json.Number("2") ||
			wire["actual_amount"] != "0.00001667" || wire["actual_amount_raw"] != bnbJoinWei || wire["amount"] != json.Number("0.01") ||
			!merchanttest.VerifyFlatSignature(wire, p.key, wire["signature"]) {
			w.WriteHeader(422)
			return
		}
		ctx := r.Context()
		tx, err := merchant.BeginTx(ctx, nil)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `INSERT INTO credits(event_id,project_id,trade_id,body) VALUES($1,$2,$3,$4) ON CONFLICT(event_id) DO NOTHING`, event, p.id, p.trade, body)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		var stored []byte
		var recordedProject, recordedTrade string
		if err = tx.QueryRowContext(ctx, `SELECT project_id,trade_id,body FROM credits WHERE event_id=$1`, event).
			Scan(&recordedProject, &recordedTrade, &stored); err != nil || recordedProject != p.id || recordedTrade != p.trade || !bytes.Equal(stored, body) {
			w.WriteHeader(409)
			return
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO attempts(event_id,project_id,body) VALUES($1,$2,$3)`, event, p.id, body); err != nil ||
			tx.Commit() != nil {
			w.WriteHeader(503)
			return
		}
		if p.id == pA && firstA.CompareAndSwap(false, true) {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, "ok")
	}))
	t.Cleanup(s.Close)
	return s
}

type bnbJoinFrozen struct{ event, digest, delivery string }

func seedBNBJoinLegacy(t *testing.T, ctx context.Context, db *sql.DB, a, b bnbJoinProject) []bnbJoinFrozen {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	const bscTrade = "LegacyBSCPaid00001"
	const bscRef = "legacy-bsc-frozen"
	bscTx := bnbWorkerHash(9000)
	bscEvent, err := (settlement.Key{ChainID: 56, TxHash: bscTx, Ordinal: 0}).ID()
	if err != nil {
		t.Fatal(err)
	}
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.orders
	  (trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,price_usd,rate_usd_per_usdt,base_usdt,
	   adjustment_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status)
	  VALUES($1,$2,$3,56,$4,$5,1000000000000000000,1,1,1,0,1,$6,'fixture-usdt',$7,'/fixture/legacy',101,1,$7,$8,'paid')`,
		bscTrade, a.id, bscRef, settlement.USDT, a.address, settlement.CentPolicy, at, at.Add(20*time.Minute))
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.inbox
	  (chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,state)
	  VALUES(56,$1,0,$2,'[]','0x',$3,$4,1000000000000000000,$5,101,$6,0,0,'settled')`, bscTx, settlement.USDT, bnbAddr("d"), a.address, bnbWorkerHash(9100), at.Unix())
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
	  VALUES($1,56,$2,0,$3,$4)`, bscEvent, bscTx, a.id, bscTrade)
	msg, err := delivery.Freeze(delivery.Snapshot{ProjectID: a.id, TradeID: bscTrade, OrderID: bscRef, Destination: a.dest, KeyRef: "project-callback",
		KeyVersion: "1", USD: "1", USDT: "1", Recipient: a.address}, bscTx,
		delivery.SigningKey{ProjectID: a.id, Ref: "project-callback", Version: "1", Secret: []byte(a.key)})
	if err != nil {
		t.Fatal(err)
	}
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
	  VALUES($1,$2,$3,$4,'project-callback','1',$5)`, bscEvent, a.id, bscTrade, a.dest, msg.Body)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_delivery(event_id,state,attempts,due_at)
	  VALUES($1,'retry',2,clock_timestamp()+interval '1 day')`, bscEvent)

	const tonEvent = "fixture-bnb-joined-historical-ton"
	const tonTrade = "LegacyTONPaid00001"
	const tonRef = "legacy-ton-frozen"
	account := "0:" + strings.Repeat("77", 32)
	digest := bytes.Repeat([]byte{0x77}, 32)
	friendly := tonaddress.NewAddress(0, 0, digest).Bounce(false).String()
	memo := "35291608"
	tonTx := bytes.Repeat([]byte{0x66}, 32)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)`, account, b.id, friendly)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile)
	  VALUES($1,5,$2,$3,'epusdt-ton-memo-v1')`, b.id, b.dest, b.key)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.orders
	  (trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,quote_observed_at,
	   payment_url,callback_version,created_at,expires_at,status,ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,
	   ton_payable_amount,ton_payment_contract,ton_payment_uri,ton_start_lt)
	  VALUES($1,$2,$3,'ton.gram',1000000000,1,'ton-invoice-exact-v1','fixture-ton',$4,'/fixture/ton',5,$4,$5,
	   'paid',$6,$7,$8,1,1,'ton-memo-v1',$9,0)`, tonTrade, b.id, tonRef, at, at.Add(20*time.Minute), account, friendly, memo,
		"ton://transfer/"+friendly+"?amount=1000000000&text="+memo)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.ton_watch(account_raw,last_lt,last_hash,last_fingerprint,mc_seqno,source_profile,checked_at)
	  VALUES($1,1,$2,$3,100,'fixture-profile',$4)`, account, tonTx, digest, at)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,tx_at,mc_seqno,shard,block_seqno,
	  raw_amount,memo,mode,review,source_profile,decoder_version,fingerprint,original)
	  VALUES('ton-mainnet',$1,$2,1,0,$3,100,'fixture-shard',100,1000000000,$4,'active_wallet','','fixture-profile','fixture-version',$5,'{}')`,
		account, tonTx, at, []byte(memo), digest)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,ton_network,ton_account_raw,ton_tx_hash)
	  VALUES($1,$2,$3,'ton-mainnet',$4,$5)`, tonEvent, b.id, tonTrade, account, tonTx)
	tmsg, err := delivery.FreezeTON(delivery.TONSnapshot{ProjectID: b.id, TradeID: tonTrade, OrderID: tonRef, Destination: b.dest, KeyRef: "project-callback",
		KeyVersion: "5", USD: "1", Amount: "1", AmountRaw: "1000000000", Recipient: friendly, Memo: memo}, strings.Repeat("66", 32),
		delivery.SigningKey{ProjectID: b.id, Ref: "project-callback", Version: "5", Secret: []byte(b.key)})
	if err != nil {
		t.Fatal(err)
	}
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
	  VALUES($1,$2,$3,$4,'project-callback','5',$5)`, tonEvent, b.id, tonTrade, b.dest, tmsg.Body)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.callback_delivery(event_id,state,due_at)
	  VALUES($1,'pending',clock_timestamp()+interval '1 day')`, tonEvent)
	bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id,paid_event_id)
	  VALUES('ton-mainnet',$1,$2,'booked',$3,$4,$5)`, account, tonTx, b.id, tonTrade, tonEvent)
	return []bnbJoinFrozen{{bscEvent, fmt.Sprintf("%x", sha256.Sum256(msg.Body)), "retry:2"},
		{tonEvent, fmt.Sprintf("%x", sha256.Sum256(tmsg.Body)), "pending:0"}}
}
func bnbJoinUnchanged(t *testing.T, ctx context.Context, db *sql.DB, old []bnbJoinFrozen) {
	t.Helper()
	for _, o := range old {
		bnbJoinEqual(t, ctx, db, o.digest, `SELECT encode(sha256(signed_body),'hex') FROM huetix_m0.callback_outbox WHERE event_id=$1`, o.event)
		bnbJoinEqual(t, ctx, db, o.delivery, `SELECT state||':'||attempts::text FROM huetix_m0.callback_delivery WHERE event_id=$1`, o.event)
	}
}

type nativeOrdinarySenderFunc func(context.Context, delivery.Message) delivery.Result

func (f nativeOrdinarySenderFunc) Send(ctx context.Context, msg delivery.Message) delivery.Result {
	return f(ctx, msg)
}

// No test routes: the production NewHTTP, schema profile, background
// Workers, resolved real merchant TLS and PostgreSQL queues do the work.
// Only chain RPC, market data and destination DNS/network are fixtures.
// Provider faults stay outside the application: primary and reserve use
// different Client objects and both verify against the same synthetic chain.
type bnbLanes struct {
	chain                                             *joinNativeChain
	fail, divergent                                   atomic.Bool
	primaryFailures, reserveRefusals, reserveReceipts atomic.Uint64
	primaryDown                                       atomic.Bool
	divergentHeight                                   atomic.Uint64
}

type bnbLane struct {
	fixture *bnbLanes
	reserve bool
}

func (r bnbLane) Call(ctx context.Context, method string, params []any) (json.RawMessage, error) {
	f := r.fixture
	if !r.reserve && (f.primaryDown.Load() || f.fail.Load() && method == "eth_getTransactionReceipt") {
		f.primaryFailures.Add(1)
		return nil, bnbsource.ErrRateLimited
	}
	raw, err := f.chain.Call(ctx, method, params)
	if err != nil {
		return raw, err
	}
	if r.reserve && method == "eth_getTransactionReceipt" {
		f.reserveReceipts.Add(1)
	}
	if r.reserve && method == "eth_getBlockByNumber" && len(params) == 2 && params[0] == bnbQty(f.divergentHeight.Load()) && params[1] == false && f.divergent.Load() {
		var header map[string]json.RawMessage
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, err
		}
		hash, _ := json.Marshal(bnbWorkerHash(660))
		header["hash"] = hash
		f.reserveRefusals.Add(1)
		return json.Marshal(header)
	}
	return raw, nil
}

func TestStockBNBOrdinaryPostgres(t *testing.T) { testStockBNBOrdinaryPostgres(t, false, false) }
func TestStockBNBReservePostgres(t *testing.T)  { testStockBNBOrdinaryPostgres(t, true, false) }

func TestStockBNBReserveRestartPostgres(t *testing.T) {
	testStockBNBOrdinaryPostgres(t, true, true)
}

func testStockBNBOrdinaryPostgres(t *testing.T, withReserve, duringReserveRestart bool) {
	runStockBNBOrdinaryFixture(t, withReserve, duringReserveRestart, nil)
}

func runStockBNBOrdinaryFixture(t *testing.T, withReserve, duringReserveRestart bool, backlogCase bnbBacklogCase) {
	socket := os.Getenv("HUETIX_BNB_ORDINARY_FIXTURE_SOCKET")
	if socket == "" {
		t.Skip("requires marked disposable Unix-only PostgreSQL 18.6")
	}
	clean, err := filepath.EvalSymlinks(socket)
	if err != nil || clean != socket || !filepath.IsAbs(socket) || strings.ContainsAny(socket, " \\':=\n\r\t") ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-bnb-ordinary-pg.") || filepath.Base(socket) != "socket" {
		t.Fatal("refusing non-owned native fixture socket")
	}
	ctx, stop := context.WithTimeout(context.Background(), 75*time.Second)
	defer stop()
	open := func(role, name, marker string) *sql.DB {
		db, e := database.Open(ctx, fmt.Sprintf("host=%s port=5432 user=%s dbname=%s sslmode=disable", socket, role, name))
		if e != nil {
			t.Fatal("open disposable fixture", e)
		}
		t.Cleanup(func() { db.Close() })
		bnbJoinEqual(t, ctx, db, role+`:`+name+`:`+marker+`:180006:unix`,
			`SELECT current_user||':'||current_database()||':'||COALESCE(shobj_description(oid,'pg_database'),'')||':'||
		   current_setting('server_version_num')||':'||CASE WHEN inet_server_addr() IS NULL THEN 'unix' ELSE 'tcp' END
		   FROM pg_database WHERE datname=current_database()`)
		return db
	}
	const dbName = "huetix_bnb_ordinary"
	const mark = "huetix-test:bnb-ordinary"
	const runtimeRole = "bnb_ordinary_runtime"
	mig := open("bnb_ordinary_migrate", dbName, mark)
	db := open(runtimeRole, dbName, mark)
	merchant := open("bnb_ordinary_merchant", "huetix_bnb_ordinary_merchant", "huetix-test:bnb-ordinary-merchant")
	bnbJoinEqual(t, ctx, mig, "true", `SELECT (to_regnamespace('huetix_m0') IS NULL)::text`)
	bnbJoinExec(t, ctx, merchant, `CREATE TABLE credits(event_id text PRIMARY KEY,project_id text NOT NULL,trade_id text NOT NULL,body bytea NOT NULL)`)
	bnbJoinExec(t, ctx, merchant, `CREATE TABLE attempts(event_id text NOT NULL,project_id text NOT NULL,body bytea NOT NULL)`)
	if e := database.Migrate(ctx, mig, runtimeRole, gateway.RuntimeMigrations(false, false)); e != nil {
		t.Fatal(e)
	}

	const uname = "fixture-stock-bnb-owner"
	const pword = "fixture-only-stock-bnb-owner-password"
	pass, err := bcrypt.GenerateFromPassword([]byte(pword), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := gateway.HTTPConfig{OwnerOrigin: ownerOrigin, CheckoutOrigin: buyerOrigin, Username: uname, PasswordHash: string(pass), OwnerAssets: fstest.MapFS{
		"owner-cookie.html":                 {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-cookie-testHash01.js"></script>`)},
		"assets/owner-cookie-testHash01.js": {Data: []byte("/* test-only owner asset; use genuine HTTP routes */")},
	}}
	login := func(s *httptest.Server) runtimeClient {
		c := runtimeClient{t: t, server: s}
		out, cookies := c.request(http.MethodPost, ownerOrigin, "/api/auth/login", map[string]string{"username": uname, "password": pword}, "", 200)
		if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
			t.Fatal("missing cookie")
		}
		c.ownerCookie, c.csrf = cookies[0], field(t, decode(t, out), "csrf_token")
		return c
	}
	oldH, e := gateway.NewHTTP(db, cfg, gateway.PaymentServices{TONCatalog: true})
	if e != nil {
		t.Fatal(e)
	}
	oldS := httptest.NewTLSServer(oldH)
	defer oldS.Close()
	c := login(oldS)
	projects := [2]bnbJoinProject{}
	for i, v := range []string{"a", "b"} {
		p := bnbJoinProject{address: bnbAddr(v), dest: "https://fixture-" + v + ".example.org/callback", key: "synthetic-gross-bnb-fixture-" + v + "-key"}
		out, _ := c.request("POST", ownerOrigin, "/api/admin/projects", map[string]string{"name": "synthetic project " + v}, "", 201)
		p.id = field(t, decode(t, out), "project_id")
		c.request("PUT", ownerOrigin, p.path()+"/address", map[string]string{"address": p.address}, "", 200)
		c.request("POST", ownerOrigin, p.path()+"/callback", map[string]string{"destination": p.dest, "signing_key": p.key}, "", 200)
		out, _ = c.request("POST", ownerOrigin, p.path()+"/credentials", map[string]string{"label": "native demo"}, "", 201)
		p.token = field(t, decode(t, out), "secret")
		projects[i] = p
	}
	a, b := projects[0], projects[1]
	ownerIntent := func(ref, method string) map[string]string {
		return map[string]string{"external_order_id": ref, "amount": "0.01", "trade_type": method}
	}
	c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 404)
	c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent(bnbJoinReference, bnbJoinNet), "", 400)
	old := seedBNBJoinLegacy(t, ctx, db, a, b)
	for _, p := range projects {
		bnbJoinExec(t, ctx, db, `UPDATE huetix_m0.recipients SET start_height=100 WHERE address=$1`, p.address)
		bnbJoinExec(t, ctx, db, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,100,$2,true)`, p.address, bnbWorkerHash(100))
	}
	oldS.Close()
	for _, plusBNB := range []bool{false, true} {
		steps := gateway.RuntimeMigrations(true, plusBNB)
		if e := database.Migrate(ctx, mig, runtimeRole, steps); e != nil {
			t.Fatal("compatible migrated profile", e)
		}
		if e := database.CheckRuntime(ctx, db, steps); e != nil {
			t.Fatal("normal app schema check", e)
		}
		bnbJoinUnchanged(t, ctx, db, old)
	}
	if database.CheckRuntime(ctx, db, gateway.RuntimeMigrations(true, false)) == nil {
		t.Fatal("mismatched 9-step reader accepted the 12-step schema")
	}

	if backlogCase != nil {
		// This scenario admits B only; A stays the isolation control.
		a, b = b, a
	}
	srcRPC := &joinNativeChain{head: 100, at: map[uint64]uint64{100: uint64(time.Now().Add(-time.Second).Unix())}, blocks: map[uint64][]joinNativeTx{}}
	lanes := &bnbLanes{chain: srcRPC}
	lanes.divergentHeight.Store(102)
	var rpc bnbsource.RPC = srcRPC
	var backup *bnbsource.Client
	if withReserve {
		rpc = bnbLane{fixture: lanes}
		var reserveErr error
		backup, reserveErr = bnbsource.NewGrossDirectVerifier(bnbLane{fixture: lanes, reserve: true}, a.address)
		if reserveErr != nil {
			t.Fatal(reserveErr)
		}
	}
	src, e := bnbsource.NewGrossDirectVerifier(rpc, a.address)
	if e != nil {
		t.Fatal(e)
	}
	scope := bnbstore.GrossPilot{Project: a.id, Recipient: a.address, Destination: a.dest, CallbackVersion: 1,
		KeyDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(a.key))), SourceDigest: strings.Repeat("7", 64)}
	var actor sync.Map
	receiverProjects := map[string]bnbJoinProject{}
	// A full signed, deduplicating HTTPS receiver is introduced before any
	// RPC receipt can be published. Only A's protected callback is routed.
	var receiver *httptest.Server
	sender := nativeOrdinarySenderFunc(func(x context.Context, m delivery.Message) delivery.Result {
		v, okay := actor.Load("sender")
		if !okay {
			return delivery.TransportFailure
		}
		return v.(bnbJoinHTTPSender).Send(x, m)
	})

	var previewOwner *gateway.Workers
	start := func(issue bool, configured bnbstore.GrossPilot) (runtimeClient, context.CancelFunc, <-chan struct{}) {
		w, e := gateway.NewWorkers(db, "")
		if e != nil {
			t.Fatal(e)
		}
		if e = w.ConfigureUSDC(gateway.USDCRuntimeConfig{Schema: true}); e != nil {
			t.Fatal(e)
		}
		startPrimary, startReserve := src, backup
		if duringReserveRestart {
			startPrimary, e = bnbsource.NewGrossDirectVerifier(bnbLane{fixture: lanes}, a.address)
			if e != nil {
				t.Fatal(e)
			}
			startReserve, e = bnbsource.NewGrossDirectVerifier(bnbLane{fixture: lanes, reserve: true}, a.address)
			if e != nil {
				t.Fatal(e)
			}
		}
		if e = w.ConfigureBNBForTest(configured, startPrimary, issue, func(context.Context) (bnbstore.NativeQuote, error) {
			return bnbstore.NativeQuote{Method: bnbJoinNet, RateUSDPerAsset: "600", SourceVersion: bnbstore.NativeQuoteSource, ObservedAt: time.Now().UTC()}, nil
		}); e != nil {
			t.Fatal(e)
		}
		if startReserve != nil {
			w.SetBNBReserveForTest(startReserve)
			w.SetBNBParallelCatchupForTest()
		}
		previewOwner = w
		w.SetBNBDeliverySenderForTest(sender)
		handler, e := gateway.NewHTTP(db, cfg, w.Payments())
		if e != nil {
			t.Fatal(e)
		}
		srv := httptest.NewTLSServer(handler)
		t.Cleanup(srv.Close)
		proc, halt := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = w.Run(proc) }()
		t.Cleanup(func() { halt(); <-done })
		c := login(srv)
		return c, halt, done
	}
	c, halt, done := start(true, scope)
	c.request("GET", ownerOrigin, "/readyz", nil, "", 200)
	c.request("GET", ownerOrigin, b.path()+"/bnb", nil, "", 404)
	wait := func(reason string, f func() bool) {
		t.Helper()
		deadline := time.Now().Add(18 * time.Second)
		for time.Now().Before(deadline) {
			if f() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal(reason)
	}
	wait("stock startup did not bind one qualified BNB wallet", func() bool {
		return bnbJoinScan(t, ctx, db, `SELECT count(*)::text FROM huetix_m0.bnb_gross_pilot`) == "1"
	})
	srcRPC.next()
	wait("stock source did not certify the approved A wallet", func() bool {
		out, _ := c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 200)
		d := decode(t, out).Data
		return len(d) == 7 && d["receiving_ready"] == true && d["issuance_enabled"] == true && d["enabled"] == true && d["callback_compatible"] == true && d["address"] == a.address
	})
	if backlogCase != nil {
		backlogCase(t, ctx, db, merchant, &c, srcRPC, a, b)
		bnbJoinUnchanged(t, ctx, db, old)
		return
	}
	c.request("POST", ownerOrigin, b.path()+"/payments", ownerIntent(bnbJoinReference, bnbJoinNet), "", 503)
	// Reproduce the actual operator race: a healthy worker has revoked
	// its old proof and is about to publish a new same-project ticket.
	inFlightProbe := &joinNativeCodePause{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(inFlightProbe.release) })
	defer release()
	srcRPC.pause.Store(inFlightProbe)
	select {
	case <-inFlightProbe.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("ordinary recipient probe did not reach its test barrier")
	}
	during, _ := c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 200)
	if decode(t, during).Data["receiving_ready"] != false {
		t.Fatal("prior proof was treated as ready while the new ticket was checking")
	}
	payload, err := json.Marshal(ownerIntent(bnbJoinReference, bnbJoinNet))
	if err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	postCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
		wrote <- i.Err
	}})
	req, err := http.NewRequestWithContext(postCtx, "POST", c.server.URL+a.path()+"/payments", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(ownerOrigin, "https://")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", ownerOrigin)
	req.Header.Set("X-Huetix-CSRF", c.csrf)
	req.AddCookie(c.ownerCookie)
	type result struct {
		code int
		body []byte
		err  error
	}
	response := make(chan result, 1)
	go func() {
		res, err := c.server.Client().Do(req)
		if err != nil {
			response <- result{err: err}
			return
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		response <- result{res.StatusCode, raw, err}
	}()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("did not send the one owner POST")
	}
	select {
	case got := <-response:
		t.Fatalf("owner POST finished before the fresh proof: HTTP %d transport %v", got.code, got.err)
	case <-time.After(180 * time.Millisecond):
	}
	bnbJoinEqual(t, ctx, db, "0", `SELECT count(*)::text FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`, a.id, bnbJoinReference)
	bnbJoinEqual(t, ctx, db, "0", `SELECT count(*)::text FROM huetix_m0.bnb_amount_reservations WHERE project_id=$1`, a.id)
	release()
	var out []byte
	select {
	case got := <-response:
		if got.err != nil || got.code != 201 {
			t.Fatalf("one POST after healthy refresh: HTTP %d transport %v", got.code, got.err)
		}
		out = got.body
	case <-time.After(3 * time.Second):
		t.Fatal("one POST did not finish promptly after the fresh proof")
	}
	a.trade = field(t, decode(t, out), "trade_id")
	bnbJoinEqual(t, ctx, db, "1", `SELECT count(*)::text FROM huetix_m0.bnb_amount_reservations WHERE project_id=$1 AND trade_id=$2`, a.id, a.trade)
	t.Log("owner Create during an actual checking ticket waited, then created exactly one order/reservation")
	if len(decode(t, out).Data) != 2 || field(t, decode(t, out), "checkout_url") != buyerOrigin+"/pay/checkout/"+a.trade {
		t.Fatal("wrong scoped checkout receipt")
	}
	c.request("POST", ownerOrigin, a.path()+"/payments", map[string]string{"external_order_id": bnbJoinReference, "amount": "0.01"}, "", 409)
	merchantInput := map[string]string{"external_order_id": bnbJoinReference, "money": "0.01", "fiat": "USD", "trade_type": bnbJoinNet}
	c.request("POST", buyerOrigin, merchantPath, merchantInput, a.token, 200)
	page, _ := c.request("GET", buyerOrigin, "/pay/checkout/"+a.trade, nil, "", 200)
	assertCompatibleCheckout(t, c, page, "bsc.bnb")
	info, _ := c.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": a.trade}, "", 200)
	if got := decode(t, info).Data; got["trade_type"] != bnbJoinNet || got["token_contract"] != nil || got["actual_amount_raw"] != bnbJoinWei {
		t.Fatal("standard BNB Info did not preserve exact wei or native identity")
	}
	// Test the stock checkout against an actually issued PG order; the hit
	// is synthetic. HTTP cannot start a probe or produce any financial writes.
	var probes int
	var minted time.Time
	var startH int64
	if err := db.QueryRowContext(ctx, `SELECT created_at,start_height FROM huetix_m0.orders WHERE trade_id=$1`, a.trade).Scan(&minted, &startH); err != nil {
		t.Fatal(err)
	}
	stamp := minted.Truncate(time.Second).Add(time.Second)
	if d := time.Until(stamp); d > 0 {
		time.Sleep(d)
	}
	previewSvc, pollPreview := previewOwner.BNBPreviewFixtureForTest(func(_ context.Context, allowed map[string]bool) (bnbsource.PreviewHit, error) {
		probes++
		if !allowed[bnbJoinWei] || len(allowed) != 1 {
			t.Fatalf("preview scope: %v", allowed)
		}
		return bnbsource.PreviewHit{Height: uint64(startH), Timestamp: uint64(stamp.Unix()), RawAmount: bnbJoinWei}, nil
	})
	hp, err := gateway.NewHTTP(db, cfg, previewSvc)
	if err != nil {
		t.Fatal(err)
	}
	previewSrv := httptest.NewTLSServer(hp)
	defer previewSrv.Close()
	check := login(previewSrv)
	readHint := func() map[string]any {
		v, _ := check.request("POST", buyerOrigin, "/api/v1/pay/info", map[string]string{"trade_id": a.trade}, "", 200)
		return decode(t, v).Data
	}
	if readHint()["confirmation_state"] != nil || probes != 0 {
		t.Fatal("buyer started a probe")
	}
	pollPreview(ctx)
	for i := 0; i < 3; i++ {
		if v := readHint(); v["confirmation_state"] != "confirming" || v["status"] != float64(1) || probes != 1 {
			t.Fatalf("nonfinancial buyer projection: %v calls=%d", v, probes)
		}
	}
	bnbJoinEqual(t, ctx, db, "waiting:0:0", `SELECT status||':'||(SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1)||':'||(SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1) FROM huetix_m0.orders WHERE trade_id=$1`, a.trade)
	t.Log("ordinary HTTP/PG native hint, exact frozen invoice, repeated checkout reads zero RPC, zero payment effects/outbox")
	c.request("GET", ownerOrigin, b.path()+"/orders/"+a.trade, nil, "", 404)

	// Freeze the issued application's last successful gross certificate
	// without rewriting the readiness table. A wrong-loaded successor must
	// reject issuance while the previous durable certificate is still fresh.
	halt()
	<-done
	preserved, _ := c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 200)
	if decode(t, preserved).Data["receiving_ready"] != true {
		t.Fatal("test did not retain a fresh warmed witness before the cold restart")
	}
	bnbJoinEqual(t, ctx, db, "true", `SELECT (r.state='ready' AND NOT s.probe_checking
	   AND s.probe_ticket=r.probe_ticket AND extract(epoch FROM clock_timestamp())-s.block_time BETWEEN 0 AND 19)::text
	  FROM huetix_m0.bnb_issuance_readiness r CROSS JOIN huetix_m0.bnb_scan_state s WHERE r.project_id=$1 AND s.singleton`, a.id)
	wrong := scope
	wrong.SourceDigest = strings.Repeat("8", 64)
	cold, coldHalt, coldDone := start(true, wrong)
	cold.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent("wrong-source-after-restart", bnbJoinNet), "", 503)
	cold.request("POST", buyerOrigin, merchantPath, map[string]string{
		"external_order_id": "wrong-source-merchant", "trade_type": bnbJoinNet, "fiat": "USD", "money": "0.01"}, a.token, 503)
	replay, _ := cold.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent(bnbJoinReference, bnbJoinNet), "", 200)
	if field(t, decode(t, replay), "trade_id") != a.trade {
		t.Fatal("wrong-source starter disturbed exact replay")
	}
	bnbJoinEqual(t, ctx, db, "1:1", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||
	  (SELECT count(*) FROM huetix_m0.bnb_amount_reservations)`)
	coldHalt()
	<-coldDone

	// The prior process's genuine proof has a hard lifetime even when its
	// scheduler cannot run. The 7→9 / other rails and valid old replay are
	// not affected. This is actual time on disposable PostgreSQL, not a
	// mutated timestamp or a fabricated ready fixture.
	var block int64
	if err = db.QueryRowContext(ctx, `SELECT block_time FROM huetix_m0.bnb_scan_state WHERE singleton`).Scan(&block); err != nil {
		t.Fatal(err)
	}
	due := time.Unix(block, 0).Add(bnbstore.GrossProofLifetime + time.Second)
	if delay := time.Until(due); delay > 0 {
		time.Sleep(delay)
	}
	bnbJoinEqual(t, ctx, db, "true", `SELECT (r.state='ready' AND extract(epoch FROM clock_timestamp())-s.block_time > 20
	  AND extract(epoch FROM clock_timestamp())-s.block_time < 60)::text
	  FROM huetix_m0.bnb_issuance_readiness r CROSS JOIN huetix_m0.bnb_scan_state s WHERE r.project_id=$1 AND s.singleton`, a.id)
	stale, _ := c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 200)
	if decode(t, stale).Data["receiving_ready"] != false {
		t.Fatal("stale code witness remained ready")
	}
	c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent("stale-proof", bnbJoinNet), "", 503)
	bnbJoinEqual(t, ctx, db, "1:1", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb')||':'||
	  (SELECT count(*) FROM huetix_m0.bnb_amount_reservations)`)
	c, halt, done = start(true, scope)

	receiverProjects[a.id] = a
	receiver = newBNBJoinMerchant(t, merchant, receiverProjects, a.id)
	actor.Store("sender", bnbJoinHTTPSender{server: receiver, projects: receiverProjects})
	value, _ := strconv.ParseUint(bnbJoinWei, 10, 64)
	srcRPC.mu.Lock()
	srcRPC.codeOff = true
	srcRPC.mu.Unlock()
	if withReserve {
		lanes.divergent.Store(true)
		lanes.fail.Store(true)
	}
	paymentBlock := []joinNativeTx{{a.address, "0x", value + 1, "0x1"}, {b.address, "0x", value, "0x1"}, {a.address, "0x", value, "0x0"}, {a.address, "0x", value, "0x1"}}
	var restoredAt uint64
	if withReserve {
		// Publish the whole wave atomically; the failed second block
		// must fence its already prefetched suffix before any commit.
		srcRPC.mu.Lock()
		srcRPC.advanceLocked()
		srcRPC.advanceLocked(paymentBlock...)
		srcRPC.advanceLocked()
		srcRPC.advanceLocked()
		srcRPC.advanceLocked()
		srcRPC.mu.Unlock()
	} else {
		// A routine source outage is not an orphan takeover. The same
		// production observer owns Arm and Finish. Hold its single source
		// at finalized while a payable block becomes visible, then resume
		// through the same observer and verifier, with no reserve.
		store := bnbstore.Store{DB: db}
		saved, err := store.Snapshot(ctx)
		if err != nil || saved.Held {
			t.Fatal("could not pin the existing native cursor", err)
		}
		priorTicket := bnbJoinScan(t, ctx, db, `SELECT coalesce(probe_ticket,'') FROM huetix_m0.bnb_scan_state WHERE singleton`)
		restoredAt = saved.Anchor.Height + 1
		srcRPC.mu.Lock()
		startFailures := srcRPC.finalizedFailures
		srcRPC.finalizedDown = true
		srcRPC.advanceLocked(paymentBlock...)
		paymentHeight := srcRPC.head
		srcRPC.mu.Unlock()
		if paymentHeight != restoredAt {
			t.Fatal("payment must be the first block after the saved cursor")
		}
		wait("stock worker did not close its failed finalized probe without acceptance", func() bool {
			srcRPC.mu.Lock()
			failed := srcRPC.finalizedFailures > startFailures
			srcRPC.mu.Unlock()
			return failed && bnbJoinScan(t, ctx, db, `SELECT (probe_ticket IS NOT NULL AND probe_ticket<>$1
			  AND NOT probe_checking AND held_hash IS NULL AND accepted_height IS NULL AND accepted_hash IS NULL
			  AND accepted_time IS NULL)::text FROM huetix_m0.bnb_scan_state WHERE singleton`, priorTicket) == "true"
		})
		bnbJoinEqual(t, ctx, db, fmt.Sprintf("%d:%s:%d:%d", saved.Anchor.Height, saved.Anchor.Hash, saved.BlockTime, saved.Generation),
			`SELECT height||':'||block_hash||':'||block_time||':'||watch_generation FROM huetix_m0.bnb_scan_state WHERE singleton`)
		bnbJoinEqual(t, ctx, db, "waiting:0:0:0", `SELECT status||':'||
		  (SELECT count(*) FROM huetix_m0.bnb_observations WHERE block_height >= $2)||':'||
		  (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1)||':'||
		  (SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1)
		  FROM huetix_m0.orders WHERE trade_id=$1`, a.trade, restoredAt)
		bnbJoinEqual(t, ctx, merchant, "0", `SELECT count(*)::text FROM credits`)
	}
	if withReserve {
		wait("primary 429 did not trigger full reserve admission", func() bool {
			return lanes.primaryFailures.Load() > 0 && lanes.reserveRefusals.Load() > 0
		})
		bnbJoinEqual(t, ctx, db, "102:0:0", `SELECT height||':'||(SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed)||':'||(SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1) FROM huetix_m0.bnb_scan_state WHERE singleton`, a.trade)
		if lanes.reserveReceipts.Load() != 0 {
			t.Fatal("mismatching reserve reached a receipt")
		}
		lanes.divergent.Store(false)
	}
	wait("a fresh recipient-code outage did not close new issuing", func() bool {
		out, _ := c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 200)
		return decode(t, out).Data["receiving_ready"] == false
	})
	c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent("must-block-during-recipient-outage", bnbJoinNet), "", 503)
	if !withReserve {
		srcRPC.mu.Lock()
		srcRPC.finalizedDown = false
		srcRPC.mu.Unlock()
	}
	wait("real native worker/receiver did not credit A", func() bool { return bnbJoinScan(t, ctx, merchant, `SELECT count(*)::text FROM credits`) == "1" })
	if !withReserve {
		bnbJoinEqual(t, ctx, db, fmt.Sprintf("%d:%s", restoredAt, bnbWorkerHash(restoredAt)),
			`SELECT height||':'||block_hash FROM huetix_m0.bnb_scan_state WHERE singleton`)
		bnbJoinEqual(t, ctx, db, "1", `SELECT count(*)::text FROM huetix_m0.bnb_settlement_results
		  WHERE trade_id=$1 AND tx_hash=$2 AND paid_event_id=$3`, a.trade, bnbTx(restoredAt, 3), "bsc.bnb:56:"+bnbTx(restoredAt, 3))
		t.Log("single-source finalized failure closed without cursor advance; the same stock observer resumed the exact next block")
	}
	if withReserve {
		if lanes.reserveReceipts.Load() == 0 {
			t.Fatal("payment was not confirmed by reserve")
		}
		c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent("reserve-must-not-issue", bnbJoinNet), "", 503)
		t.Log("parallel primary receipt 429 committed only the verified prefix, wrong reserve rejected at durable block, corrected reserve covered and credited old order without authorizing new orders")
	}
	halt()
	<-done
	lanes.fail.Store(false)
	if duringReserveRestart {
		lanes.primaryDown.Store(true)
		lanes.divergentHeight.Store(106)
		lanes.divergent.Store(true)
		beforeRejected := lanes.reserveRefusals.Load()
		srcRPC.next(joinNativeTx{a.address, "0x", value, "0x1"})
		c, halt, done = start(true, scope)
		wait("fresh reserve attempted a cursor-crossing disagreement", func() bool {
			return lanes.reserveRefusals.Load() > beforeRejected
		})
		bnbJoinEqual(t, ctx, db, "106:1", `SELECT height||':'||(SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed) FROM huetix_m0.bnb_scan_state WHERE singleton`)
		bnbJoinEqual(t, ctx, merchant, "1", `SELECT count(*)::text FROM credits`)
		c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent("restart-still-on-reserve", bnbJoinNet), "", 503)
		lanes.divergent.Store(false)
		wait("fresh worker did not continue from the exact durable reserve cursor", func() bool {
			return bnbJoinScan(t, ctx, db, `SELECT height::text FROM huetix_m0.bnb_scan_state WHERE singleton`) == "107"
		})
		wait("fresh worker did not disposition duplicate", func() bool {
			return bnbJoinScan(t, ctx, db, `SELECT count(*)::text FROM huetix_m0.bnb_settlement_results WHERE trade_id=$1 AND disposition='already_paid'`, a.trade) == "1"
		})
		t.Log("restarted stock worker and both verifier objects with primary still unavailable: mismatching reserve refused at 106; corrected reserve commits 107, duplicate is not credited and new invoice remains unavailable")
		halt()
		<-done
		lanes.primaryDown.Store(false)
	}
	c, halt, done = start(false, scope)
	pause, _ := c.request("GET", ownerOrigin, a.path()+"/bnb", nil, "", 200)
	if decode(t, pause).Data["issuance_enabled"] != false {
		t.Fatal("shutdown did not pause new obligations")
	}
	c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent("paused-native-bnb", bnbJoinNet), "", 503)
	out, _ = c.request("POST", ownerOrigin, a.path()+"/payments", ownerIntent(bnbJoinReference, bnbJoinNet), "", 200)
	if field(t, decode(t, out), "trade_id") != a.trade {
		t.Fatal("restart minted a replacement")
	}
	wait("ordinary outbox did not retry the exact lost ACK", func() bool {
		return bnbJoinScan(t, ctx, db, `SELECT count(*)::text FROM huetix_m0.callback_delivery d JOIN huetix_m0.callback_outbox o USING(event_id) WHERE o.trade_id=$1 AND d.state='delivered'`, a.trade) == "1"
	})
	if !duringReserveRestart {
		srcRPC.next(joinNativeTx{a.address, "0x", value, "0x1"})
		wait("duplicate native receipt was not dispositioned", func() bool {
			return bnbJoinScan(t, ctx, db, `SELECT count(*)::text FROM huetix_m0.bnb_settlement_results WHERE trade_id=$1 AND disposition='already_paid'`, a.trade) == "1"
		})
	}
	bnbJoinEqual(t, ctx, db, "1:1:1", `SELECT (SELECT count(*) FROM huetix_m0.orders WHERE method='bsc.bnb' AND project_id=$1 AND status='paid') || ':' ||
	 (SELECT count(*) FROM huetix_m0.payment_effects WHERE bnb_typed) || ':' ||
	 (SELECT count(*) FROM huetix_m0.callback_outbox WHERE event_id LIKE 'bsc.bnb:56:%')`, a.id)
	bnbJoinEqual(t, ctx, db, "0", `SELECT count(*)::text FROM huetix_m0.orders WHERE project_id=$1 AND method='bsc.bnb'`, b.id)
	bnbJoinEqual(t, ctx, db, "1:1", `SELECT count(*)::text||':'||min(callback_version)::text FROM huetix_m0.projects WHERE id=$1`, a.id)
	bnbJoinEqual(t, ctx, merchant, "1:2:1", `SELECT (SELECT count(*) FROM credits)||':'||count(*)||':'||count(DISTINCT body) FROM attempts`)
	bnbJoinUnchanged(t, ctx, db, old)
	c.request("GET", ownerOrigin, a.path()+"/orders/"+a.trade, nil, "", 200)
	first, _ := c.request("GET", ownerOrigin, a.path()+"/orders?limit=1", nil, "", 200)
	var grouped struct {
		Data struct {
			Orders []map[string]any `json:"orders"`
			Next   string           `json:"next_cursor"`
		} `json:"data"`
	}
	if json.Unmarshal(first, &grouped) != nil || len(grouped.Data.Orders) != 1 || grouped.Data.Orders[0]["trade_id"] != a.trade ||
		grouped.Data.Orders[0]["trade_type"] != bnbJoinNet || grouped.Data.Next == "" {
		t.Fatal("mixed history omitted BNB or lost keyset")
	}
	other, _ := c.request("GET", ownerOrigin, b.path()+"/orders", nil, "", 200)
	if bytes.Contains(other, []byte(a.trade)) {
		t.Fatal("mixed history leaked another project")
	}
	halt()
	<-done
	t.Log("ordinary HTTP and real PG, wrong-source cold restart and >20s proof fail closed, qualified A owner Create and merchant replay, native buyer/wei, A only credit, exact signed ACK retry across restart, preserved legacy BSC/TON")
	if duringReserveRestart {
		// An abrupt stop can leave precisely this durable checking ticket.
		// Create it through the production store; no raw mutation or cleanup
		// can hide the restart semantics, even with an available reserve.
		store := bnbstore.Store{DB: db}
		snap, err := store.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ArmFrontierProbe(ctx, snap); err != nil {
			t.Fatal(err)
		}
		worker, err := gateway.NewBNBObservationWorker(db, src, gateway.BNBObservationConfig{Enabled: true, Reserve: backup})
		if err != nil {
			t.Fatal(err)
		}
		lanes.primaryDown.Store(true)
		failures := lanes.primaryFailures.Load()
		if err = worker.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := worker.Step(ctx); n != 0 || !errors.Is(err, bnbstore.ErrFrontierProbePending) {
			t.Fatalf("unresolved checking treated as benign: n=%d err=%v", n, err)
		}
		same, err := store.Snapshot(ctx)
		if err != nil || !same.ProbePending || same.Anchor != snap.Anchor || lanes.primaryFailures.Load() != failures {
			t.Fatalf("restart crossed the durable unresolved probe: %+v %v", same, err)
		}
		t.Log("known crash boundary: restarting with unresolved checking ticket retains the safety hold and makes no RPC; operator recovery remains required")
		return
	}
	if withReserve {
		t.Log("primary recovered across restart; same credit and exact signed callback replay, no duplicate effect")
		return
	}
	fixtureDSN := fmt.Sprintf("host=%s port=5432 user=%s dbname=%s sslmode=disable", socket, runtimeRole, dbName)
	testStockBNBCommitAmbiguity(t, ctx, db, fixtureDSN, cfg, login, a, scope, src, srcRPC)
	bnbJoinUnchanged(t, ctx, db, old)
}
