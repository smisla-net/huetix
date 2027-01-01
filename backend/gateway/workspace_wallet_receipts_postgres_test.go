package gateway

import (
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"golang.org/x/crypto/bcrypt"
)

func TestWorkspaceWalletReceiptsMountedPostgres(t *testing.T) {
	migrate, runtime := prepareWorkspaceIssuanceDB(t)
	ctx := t.Context()
	const (
		operator = "wallet-fixture-owner"
		password = "synthetic-receipts-password"
		origin   = "https://admin.example.org"
		checkout = "https://pay.example.org"
		sink     = "https://sink.example.org/paid"
		project  = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		foreign  = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := migrate.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	evmAddress := "0x" + strings.Repeat("1", 40)
	newBSC := "0x" + strings.Repeat("2", 40)
	foreignBSC := "0x" + strings.Repeat("3", 40)
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name)
 VALUES ($1,$3,'Wallet fixture'),($2,'another-owner','Foreign fixture')`, project, foreign, operator)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile,tron_profile,eth_profile)
 SELECT id,1,$3,'synthetic-wallet-key','epusdt-ton-memo-v1','epusdt-tron-amount-v1','epusdt-ethereum-v1'
 FROM huetix_m0.projects WHERE id IN ($1,$2)`, project, foreign, sink)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES ($1,$4,100),($2,$4,100),($3,$5,100)`,
		evmAddress, newBSC, foreignBSC, project, foreign)
	exec(`UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, project, newBSC)

	// For the ordinary order store the projection input is the persisted paid
	// status and saved quote. Seed those rows under stock constraints.
	bsc := func(trade, scope, recipient, units, status string) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders(
 trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,payable_raw,price_usd,
 rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,
 payment_url,start_height,callback_version,created_at,expires_at,status)
 VALUES ($1,$2,$1,'usdt.bep20',56,$3,$4,$5::text::numeric*1000000000000000000,
 $5::text::numeric,1,$5::text::numeric,0,$5::text::numeric,'m0-usdt-cent-allocation-v1','synthetic',$6,
 $7,100,1,$6,$6::timestamptz+interval '1200 seconds',$8)`, trade, scope, orderstore.TokenContract, recipient, units,
			now, checkout+"/pay/checkout/"+trade, status)
	}
	bsc("ReceiptBSC00000001", project, evmAddress, "10.0", "paid")
	bsc("ReceiptBSC00000002", project, evmAddress, "20.00", "paid")
	bsc("ReceiptBSC00000003", project, newBSC, "40.0", "paid")
	bsc("ReceiptBSC00000004", project, evmAddress, "80.00", "waiting")
	bsc("ReceiptBSC00000005", foreign, foreignBSC, "90.0", "paid")

	tonRaw := "0:" + strings.Repeat("4", 64)
	ton, err := tonsource.ParseAddress(tonRaw)
	if err != nil {
		t.Fatal(err)
	}
	tonAddress := ton.Friendly(true)
	exec(`INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES ($1,$2,$3)`, tonRaw, project, tonAddress)
	exec(`INSERT INTO huetix_m0.orders(
 trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,
 quote_observed_at,payment_url,callback_version,created_at,expires_at,status,ton_owner_raw,ton_friendly,ton_memo,
 ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,ton_payment_uri,ton_start_lt)
 VALUES ('ReceiptTON00000001',$1,'ReceiptTON00000001','ton.gram',1000000000.00,1,'ton-invoice-exact-v1','synthetic',
 $2,$3,1,$2,$2::timestamptz+interval '1200 seconds','paid',$4,$5,'12345678',1,1,'ton-memo-v1',
 'ton://transfer/'||$5||'?amount=1000000000&text=12345678',0)`, project, now, checkout+"/pay/checkout/ReceiptTON00000001", tonRaw, tonAddress)

	exec(`INSERT INTO huetix_m0.eth_recipients(recipient_hex,project_id,recipient_display) VALUES ($1,$2,$1)`, evmAddress, project)
	exec(`INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash)
 VALUES ('ethereum.eth',$1,100,101,$2)`, evmAddress, "0x"+strings.Repeat("5", 64))
	exec(`INSERT INTO huetix_m0.orders(
 trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,
 quote_observed_at,payment_url,callback_version,created_at,expires_at,status,eth_recipient_hex,eth_recipient_display,
 eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile)
 VALUES ('ReceiptETH00000001',$1,'ReceiptETH00000001','ethereum.eth',100000000000000.000,0.10,'ethereum-native-micro-allocation-v1',
 $2,$3,$4,1,$3,$3::timestamptz+interval '1200 seconds','paid',$5,$5,100,1000,0.0001,0,0.0001,'epusdt-ethereum-v1')`,
		project, ethrail.NativeQuote, now, checkout+"/pay/checkout/ReceiptETH00000001", evmAddress)

	tronHex, tronAddress := "41"+strings.Repeat("31", 20), "TETK3PZ6nXV39WT7PwfviU9beWm95cwKRo"
	exec(`INSERT INTO huetix_m0.tron_recipients(recipient_hex,project_id,recipient_base58) VALUES ($1,$2,$3)`, tronHex, project, tronAddress)
	exec(`INSERT INTO huetix_m0.tron_scan_watch(method,recipient_hex,start_height,start_id,start_ms,frontier_ms,head_height,head_ms,head_id)
 VALUES ('tron.trx',$1,100,$2,$3,$3,100,$3,$2)`, tronHex, strings.Repeat("6", 64), now.UnixMilli())
	exec(`INSERT INTO huetix_m0.orders(
 trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,quote_source_version,
 quote_observed_at,payment_url,callback_version,created_at,expires_at,status,tron_recipient_hex,tron_recipient_base58,
 tron_start_height,tron_rate,tron_base,tron_adjustment,tron_amount,tron_callback_profile)
 VALUES ('ReceiptTRX00000001',$1,'ReceiptTRX00000001','tron.trx',130000.00,0.13,'tron-asset-cent-allocation-v1',
 'synthetic',$2,$3,1,$2,$2::timestamptz+interval '1200 seconds','paid',$4,$5,100,1,0.13,0,0.13,'epusdt-tron-amount-v1')`,
		project, now, checkout+"/pay/checkout/ReceiptTRX00000001", tronHex, tronAddress)

	// The UTXO paid marker is an outbox row backed by an observation with
	// matching invoice terms. The second invoice has no such marker.
	const paidBTC, waitingBTC = "ReceiptBTC00000001", "ReceiptBTC00000002"
	program := []byte(strings.Repeat("q", 20))
	words, err := bech32.ConvertBits(program, 8, 5, true)
	if err != nil {
		t.Fatal(err)
	}
	btcAddress, err := bech32.Encode("bc", append([]byte{0}, words...))
	if err != nil {
		t.Fatal(err)
	}
	script := "0014" + hex.EncodeToString(program)
	exec(`INSERT INTO huetix_utxo.receivers(network,project_id,address,script) VALUES ('bitcoin:main',$1,$2,$3)`, project, btcAddress, script)
	exec(`INSERT INTO huetix_utxo.identities(trade_id,project_id,external_order_id,method) VALUES
 ($1,$3,$1,'bitcoin.btc'),($2,$3,$2,'bitcoin.btc')`, paidBTC, waitingBTC, project)
	exec(`INSERT INTO huetix_utxo.invoices(trade_id,project_id,external_order_id,network,method,address,script,callback_version,
 price_usd,rate_usd,observed_at,atoms,base_atoms,depth,after_height,created_at,expires_at,market_source)
 SELECT t.trade,$3,t.trade,'bitcoin:main','bitcoin.btc',$4,$5,1,t.price,100000,$6,t.atoms,t.atoms,2,100,$6,
 $6::timestamptz+interval '1 hour','coinbase-exchange-btc-usd-ticker-v1'
 FROM (VALUES ($1::text,500,0.50),($2::text,700,0.70)) t(trade,atoms,price)`, paidBTC, waitingBTC, project, btcAddress, script, now)
	txid, blockHash := strings.Repeat("7", 64), strings.Repeat("8", 64)
	exec(`INSERT INTO huetix_utxo.blocks(network,height,hash,block_time) VALUES ('bitcoin:main',101,$1,$2)`, blockHash, now)
	exec(`INSERT INTO huetix_utxo.observations(network,txid,vout,height,hash,trade_id,script,atoms,block_time)
 SELECT network,$2,0,101,$3,trade_id,script,atoms,$4 FROM huetix_utxo.invoices WHERE trade_id=$1`, paidBTC, txid, blockHash, now)
	exec(`INSERT INTO huetix_utxo.callback_outbox(event_id,network,txid,vout,trade_id,project_id,destination,key_ref,key_version,signed_body)
 VALUES ('bitcoin:main:'||$2||':0','bitcoin:main',$2,0,$1,$3,$4,'project-callback','1',convert_to('{}','UTF8'))`,
		paidBTC, txid, project, sink)

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := owner.New(runtime, owner.Config{
		Origin: origin, CheckoutOrigin: checkout, Username: operator, PasswordHash: string(hash),
		Sources: &owner.NetworkSources{Key: make([]byte, 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	auth.Mount(router)
	var cookie *http.Cookie
	var csrf string
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
		req.TLS = &tls.ConnectionState{}
		if body != "" {
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	path := func(scope string) string { return "/api/admin/workspace/projects/" + scope + "/wallets" }
	call(http.MethodGet, path(project), "", http.StatusForbidden)
	login := call(http.MethodPost, "/api/auth/login", `{"username":"`+operator+`","password":"`+password+`"}`, http.StatusOK)
	var session struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	cookies := login.Result().Cookies()
	if err := json.Unmarshal(login.Body.Bytes(), &session); err != nil || session.Data.CSRF == "" || len(cookies) != 1 {
		t.Fatal("missing owner session", err)
	}
	cookie, csrf = cookies[0], session.Data.CSRF
	call(http.MethodGet, path(foreign), "", http.StatusNotFound)
	type receipt struct {
		Method, Address, Atomic string
		Count                   int
	}
	var reply struct{ Data []receipt }
	w := call(http.MethodGet, path(project), "", http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	want := []receipt{
		{"bitcoin.btc", btcAddress, "500", 1},
		{"ethereum.eth", evmAddress, "100000000000000", 1},
		{"ton.gram", tonAddress, "1000000000", 1},
		{"tron.trx", tronAddress, "130000", 1},
		{"usdt.bep20", evmAddress, "30000000000000000000", 2},
		{"usdt.bep20", newBSC, "40000000000000000000", 1},
	}
	if !reflect.DeepEqual(reply.Data, want) {
		t.Fatalf("receipts = %+v, want %+v", reply.Data, want)
	}
}
