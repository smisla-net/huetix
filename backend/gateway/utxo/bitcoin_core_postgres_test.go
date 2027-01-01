package utxo

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
)

const (
	btcFixtureDB       = "huetix_tg_grant_read_installed_disposable"
	btcFixtureOwner    = "tg_grant_read_installed_migrate"
	btcFixtureRuntime  = "tg_grant_read_installed_runtime"
	btcFixtureKey      = "synthetic-callback-only"
	btcFixtureEndpoint = "https://merchant.example.invalid/paid"
	btcFixtureCore     = "/runner/bitcoind"
	btcFixtureCoreSHA  = "87fc011683f72ce1113add2d2c67085ac7acbba1266a538cccbadb08b6926785"
	ltcFixtureCore     = "/runner/litecoind"
	ltcFixtureCoreSHA  = "63fb440cdc5e2e7d46144b8e3a47dab4725fa9c056a77b8b12b11854504f4838"
)

type coreFixtureProfile struct {
	name, method, network, asset, hrp string
	binary, digest                    string
	version, window                   int
	mweb                              bool
}

func TestBitcoinCorePostgres(t *testing.T) {
	if os.Getenv("HUETIX_BITCOIN_DISPOSABLE") != "regtest-installed" {
		t.Skip("requires disposable PostgreSQL with the current schema and a pinned Bitcoin Core regtest binary")
	}
	testUTXOCorePostgres(t, coreFixtureProfile{
		name: "Bitcoin", method: Bitcoin, network: btcsource.NetworkRegtest, asset: "BTC", hrp: "bcrt",
		binary: btcFixtureCore, digest: btcFixtureCoreSHA, version: 300200, window: 6,
	})
}

func TestLitecoinCorePostgres(t *testing.T) {
	if os.Getenv("HUETIX_LITECOIN_DISPOSABLE") != "regtest-installed" {
		t.Skip("requires disposable PostgreSQL with the current schema and a pinned Litecoin Core regtest binary")
	}
	testUTXOCorePostgres(t, coreFixtureProfile{
		name: "Litecoin", method: Litecoin, network: ltcsource.NetworkRegtest, asset: "LTC", hrp: "rltc",
		binary: ltcFixtureCore, digest: ltcFixtureCoreSHA, version: 210508, window: 24,
	})
}

func testUTXOCorePostgres(t *testing.T, profile coreFixtureProfile) {
	t.Helper()
	if os.Geteuid() != 65534 {
		t.Fatal("run as the isolated fixture UID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	admin := openBitcoinFixtureDB(t, ctx, btcFixtureOwner)
	runtime := openBitcoinFixtureDB(t, ctx, btcFixtureRuntime)
	countBitcoinRows(t, ctx, admin, 0, "SELECT count(*) FROM huetix_utxo.chains")
	countBitcoinRows(t, ctx, admin, 20, "SELECT count(*) FROM huetix_utxo.identities WHERE method='existing'")
	var exactCallbacks int
	err := runtime.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.callback_versions WHERE project_id IN ($1,$2) AND version=1 AND destination=$3 AND signing_key=$4",
		fixtureProject("a"), fixtureProject("b"), btcFixtureEndpoint, btcFixtureKey).Scan(&exactCallbacks)
	if err != nil || exactCallbacks != 2 {
		t.Fatalf("prepared callback snapshots: found %d, error %v", exactCallbacks, err)
	}

	node := startCoreFixture(t, ctx, profile)
	miningTarget, coins := node.fund(t, ctx)
	bitcoinExec(t, ctx, admin, "INSERT INTO huetix_utxo.chains(method,network) VALUES ($1,$2)", profile.method, profile.network)
	reader := node.reader(t)
	if profile.method == Litecoin {
		probeLitecoinFixtureRead(t, ctx, node, reader)
	}
	rail, err := Open(ctx, runtime, profile.network, reader, true)
	bitcoinOK(t, "open rail", err)
	stepBitcoin(t, ctx, rail, false)
	wanted := []Invoice{
		{Project: fixtureProject("a"), Address: fixtureAddress(t, profile.hrp, 'a'), Atoms: 500, USD: "0.5"},
		{Project: fixtureProject("b"), Address: fixtureAddress(t, profile.hrp, 'b'), Atoms: 830, USD: "0.83"},
	}
	if profile.mweb {
		// Post-activation mining goes through the node's relay policy.
		wanted[0].Atoms, wanted[0].USD = 50000, "50"
		wanted[1].Atoms, wanted[1].USD = 83000, "83"
	}
	ref := "core-two-outputs"
	for i := range wanted {
		order := &wanted[i]
		err = saveBitcoinFixture(t, ctx, runtime, rail, order.Project, order.Address)
		bitcoinOK(t, "save project receiver", err)
	}
	if err := saveBitcoinFixture(t, ctx, runtime, rail, wanted[1].Project, wanted[0].Address); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-project receiver reuse: %v", err)
	}
	if _, created, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: wanted[0].USD},
		fixtureAuthorize(wanted[0].Project)); created || !errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatalf("issue without operator policy: created=%t error=%v", created, err)
	}
	for i := range wanted {
		order := &wanted[i]
		bitcoinExec(t, ctx, admin, "INSERT INTO huetix_utxo.policy(network,project_id,address,script,callback_version,minimum,maximum,depth,rate_usd,observed_at,valid_until,enabled) "+
			"SELECT network,project_id,address,script,1,500,100000,2,100000,clock_timestamp()-interval '1 minute',clock_timestamp()+interval '20 minutes',true "+
			"FROM huetix_utxo.receivers WHERE network=$1 AND project_id=$2", profile.network, order.Project)
		tx, err := runtime.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		bitcoinOK(t, "wallet session", err)
		wallet, readErr := rail.Wallet(ctx, tx, order.Project)
		_ = tx.Rollback()
		if readErr != nil || wallet.Address != order.Address || !wallet.Watching || !wallet.Ready || wallet.Depth != 2 {
			t.Fatalf("wallet %d: %+v, %v", i, wallet, readErr)
		}
		intent := orderstore.Intent{ExternalOrderID: ref, PriceUSD: order.USD}
		// Both stores use the same external order number. Even after staging
		// an invoice, losing approval must release its identity and amount.
		checkRevokedCreate(t, ctx, admin, rail, order.Project, intent)
		expect := ExpectedReceiver{ProjectID: order.Project, Network: profile.network, Address: order.Address, CallbackVersion: 1}
		checkReceiverConflicts(t, ctx, rail, intent, expect, wanted[1-i], 2)
		countBitcoinRows(t, ctx, admin, 0, "SELECT count(*) FROM huetix_utxo.identities WHERE project_id=$1 AND external_order_id=$2", order.Project, ref)
		var created Invoice
		var first bool
		if i == 0 {
			created, first, err = rail.CreateBound(ctx, order.Project, intent, fixtureAuthorize(order.Project), expect)
		} else {
			// An existing order without expectations can also be verified on retry.
			created, first, err = rail.Create(ctx, order.Project, intent, fixtureAuthorize(order.Project))
		}
		if err != nil || !first || created.State != "waiting" || created.Confirmations != 0 || created.CallbackVersion != 1 ||
			created.Atoms != order.Atoms || created.Address != order.Address ||
			created.Method != profile.method || created.Network != profile.network ||
			created.LastHeight-created.CheckedHeight != int64(profile.window) {
			t.Fatalf("new invoice %d: first=%t invoice=%+v error=%v", i, first, created, err)
		}
		// A replay must check the grant before revealing the saved invoice.
		other := wanted[1-i].Project
		if saved, issued, err := rail.Create(ctx, order.Project, intent, fixtureAuthorize(other)); err == nil || issued || saved != (Invoice{}) {
			t.Fatalf("another project's grant returned a saved %s invoice", profile.method)
		}
		same, second, err := rail.Create(ctx, order.Project, intent, fixtureAuthorize(order.Project))
		if err != nil || second || same.Trade != created.Trade || same.Atoms != order.Atoms || same.Address != order.Address {
			t.Fatalf("replay %d: second=%t invoice=%+v error=%v", i, second, same, err)
		}
		*order = created
	}
	// Changing both the current webhook and the approval for B must not
	// change either its original POST receipt or the later signed delivery.
	b := wanted[1]
	var nextVersion int64
	err = admin.QueryRowContext(ctx, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
 SELECT $1,max(version)+1,$2,$3 FROM huetix_m0.callback_versions WHERE project_id=$1 RETURNING version`,
		b.Project, "https://rotated.example.invalid/paid", "synthetic-rotation-only").Scan(&nextVersion)
	bitcoinOK(t, "prepare rotated callback", err)
	bitcoinExec(t, ctx, admin, "UPDATE huetix_m0.projects SET callback_version=$2 WHERE id=$1", b.Project, nextVersion)
	bitcoinExec(t, ctx, admin, "UPDATE huetix_utxo.policy SET callback_version=$3 WHERE project_id=$1 AND network=$2", b.Project, b.Network, nextVersion)
	countBitcoinRows(t, ctx, admin, 1, "SELECT count(*) FROM huetix_utxo.policy p JOIN huetix_m0.projects j ON j.id=p.project_id WHERE j.id=$1 AND p.network=$2 AND j.callback_version=p.callback_version AND p.callback_version=$3", b.Project, b.Network, nextVersion)
	for i, original := range wanted {
		expect := ExpectedReceiver{ProjectID: original.Project, Network: original.Network, Address: original.Address, CallbackVersion: 1}
		intent := orderstore.Intent{ExternalOrderID: ref, PriceUSD: original.USD}
		checkReceiverConflicts(t, ctx, rail, intent, expect, wanted[1-i], nextVersion)
		got, issued, e := rail.CreateBound(ctx, original.Project, intent, fixtureAuthorize(original.Project), expect)
		if e != nil || issued || got != original {
			t.Fatalf("expected exact saved terms for project %d after rotation: issued=%t err=%v", i, issued, e)
		}
		if got, issued, e = rail.CreateBound(ctx, original.Project, intent, fixtureAuthorize(wanted[1-i].Project), expect); e == nil || issued || got != (Invoice{}) {
			t.Fatalf("receiver checks bypassed the project grant for %d", i)
		}
	}
	countBitcoinRows(t, ctx, admin, 2, "SELECT count(*) FROM huetix_utxo.invoices WHERE external_order_id=$1", ref)
	if wanted[0].Trade == wanted[1].Trade {
		t.Fatal("projects sharing a merchant reference received one trade ID")
	}
	if _, err := rail.Get(ctx, wanted[1].Project, wanted[0].Trade, true); !errors.Is(err, orderstore.ErrMissing) {
		t.Fatalf("scoped lookup of another project's invoice: %v", err)
	}
	if _, first, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: "0.54"},
		fixtureAuthorize(wanted[0].Project)); first || !errors.Is(err, orderstore.ErrIntentConflict) {
		t.Fatalf("existing project reference with a different amount: created=%t error=%v", first, err)
	}
	if _, first, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: "demo-1", PriceUSD: "0.5"},
		fixtureAuthorize(wanted[0].Project)); first || !errors.Is(err, orderstore.ErrIntentConflict) {
		t.Fatalf("existing Installed order reference: created=%t error=%v", first, err)
	}

	spend := fixtureSpend(t, coins[0], wanted)
	if profile.method == Bitcoin {
		spend = replaceBitcoinMempoolSpend(t, ctx, node, runtime, rail, coins[0], wanted)
	}
	var encoded bytes.Buffer
	bitcoinOK(t, "serialize keyless spend", spend.Serialize(&encoded))
	raw := hex.EncodeToString(encoded.Bytes())
	txid := spend.TxHash().String()
	firstBlockInput := raw
	if profile.method == Bitcoin {
		firstBlockInput = txid // Mine the entry Core accepted into its mempool.
	}
	firstBlock := node.mine(t, ctx, miningTarget, firstBlockInput)
	if profile.mweb {
		node.checkMWEBTransparentPayment(t, ctx, reader, firstBlock, wanted, txid)
	}
	stepBitcoin(t, ctx, rail, false)
	checkBitcoinInvoices(t, ctx, rail, wanted, "waiting", "", "", 1)
	countBitcoinRows(t, ctx, runtime, 0, "SELECT count(*) FROM huetix_utxo.callback_outbox")

	node.mustRPC(t, ctx, "invalidateblock", []any{firstBlock}, nil)
	if profile.mweb {
		// The disconnected payment re-enters the mempool. Restart with
		// persistmempool=0 so the competing block genuinely omits it.
		node.stop(t)
		node.boot(t, ctx)
	}
	node.mine(t, ctx, miningTarget)
	stepBitcoin(t, ctx, rail, true)
	stepBitcoin(t, ctx, rail, false)
	checkBitcoinInvoices(t, ctx, rail, wanted, "waiting", "orphaned", "", 0)
	countBitcoinRows(t, ctx, runtime, 0, "SELECT count(*) FROM huetix_utxo.observations")

	replacement := node.mine(t, ctx, miningTarget, raw)
	if replacement == firstBlock {
		t.Fatal("payment was never moved to the replacement branch")
	}
	stepBitcoin(t, ctx, rail, false)
	checkBitcoinInvoices(t, ctx, rail, wanted, "waiting", "", "", 1)

	// Close and restart the actual node and recreate the app's reader/rail
	// from the same database. A stopped node cannot authorize a new invoice.
	node.stop(t)
	if _, err := rail.Step(ctx); !errors.Is(err, ErrChain) {
		t.Fatalf("node outage: %v", err)
	}
	checkBitcoinInvoices(t, ctx, rail, wanted, "waiting", "source_unavailable", "", 1)
	if _, first, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: "during-node-outage", PriceUSD: "0.6"},
		fixtureAuthorize(wanted[0].Project)); first || !errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatalf("issue while node is offline: created=%t error=%v", first, err)
	}
	old, created, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: ref, PriceUSD: wanted[0].USD},
		fixtureAuthorize(wanted[0].Project))
	if err != nil || created || old.Trade != wanted[0].Trade {
		t.Fatalf("outage masked saved invoice: created=%t error=%v", created, err)
	}
	node.boot(t, ctx)
	reader = node.reader(t)
	rail, err = Open(ctx, runtime, profile.network, reader, true)
	bitcoinOK(t, "reopen rail", err)
	// A persisted healthy tip must not remain usable by a new process before it has checked its own source.
	stepBitcoin(t, ctx, rail, false)
	resumed, err := Open(ctx, runtime, profile.network, reader, true)
	bitcoinOK(t, "restart with a recent stored cursor", err)
	rail = resumed
	if _, ok, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: "before-first-poll", PriceUSD: "1"}, fixtureAuthorize(wanted[0].Project)); ok || !errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatalf("startup reused stale clock: %v", err)
	}
	node.mine(t, ctx, miningTarget)
	stepBitcoin(t, ctx, rail, false)
	stepBitcoin(t, ctx, rail, false)
	checkBitcoinInvoices(t, ctx, rail, wanted, "paid", "", txid, 2)
	countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.observations")
	countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.callback_outbox WHERE txid=$1", txid)
	frozenCallbacks := checkCoreDelivery(t, ctx, runtime, rail, wanted, txid, profile.asset)

	late, first, err := rail.Create(ctx, wanted[0].Project,
		orderstore.Intent{ExternalOrderID: "late-after-cutoff", PriceUSD: wanted[0].USD}, fixtureAuthorize(wanted[0].Project))
	if err != nil || !first || late.Atoms != wanted[0].Atoms+1 {
		t.Fatalf("distinct amount for second invoice on same receiver: first=%t invoice=%+v error=%v", first, late, err)
	}
	for range profile.window {
		node.mine(t, ctx, miningTarget)
		stepBitcoin(t, ctx, rail, false)
	}
	expired, err := rail.Get(ctx, late.Project, late.Trade, true)
	if err != nil || expired.State != "expired" || expired.Confirmations != 0 {
		t.Fatalf("invoice after eligible height: %+v error=%v", expired, err)
	}
	encoded.Reset()
	bitcoinOK(t, "serialize late fixture payment", fixtureSpend(t, coins[1], []Invoice{late}).Serialize(&encoded))
	node.mine(t, ctx, miningTarget, hex.EncodeToString(encoded.Bytes()))
	stepBitcoin(t, ctx, rail, false)
	node.mine(t, ctx, miningTarget)
	stepBitcoin(t, ctx, rail, false)
	saved, err := rail.Get(ctx, late.Project, late.Trade, true)
	if err != nil || saved.State != "expired" || saved.Issue != "late" || saved.Confirmations != 2 {
		t.Fatalf("late transfer must never become paid: %+v error=%v", saved, err)
	}
	countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.callback_outbox")

	originalTip, err := reader.Position(ctx)
	bitcoinOK(t, "read tip before deep reorg", err)
	node.mustRPC(t, ctx, "invalidateblock", []any{replacement}, nil)
	divergence, err := reader.Position(ctx)
	bitcoinOK(t, "read chain fork point", err)
	if divergence.TipHeight >= originalTip.TipHeight {
		t.Fatal("deep reorg did not remove the booked payment block")
	}
	lost := originalTip.TipHeight - divergence.TipHeight
	var competingBlock string
	for i := range lost {
		block := node.mine(t, ctx, miningTarget)
		if i == 0 {
			competingBlock = block
		}
	}
	var incident bool
	for i := uint64(0); i <= lost; i++ {
		more, err := rail.Step(ctx)
		if errors.Is(err, ErrIncident) {
			incident = true
			break
		}
		if err != nil || !more {
			t.Fatalf("deep reorg step %d: more=%t error=%v", i, more, err)
		}
	}
	if !incident {
		t.Fatal("replacing a finalized payment block did not stop automatic booking")
	}
	for _, invoice := range wanted {
		retained, err := rail.Get(ctx, invoice.Project, invoice.Trade, true)
		if err != nil || retained.State != "paid" || retained.Issue != "reorg" || retained.TxID != txid || retained.Delivery != "acknowledged" {
			t.Fatalf("previous payment must remain recorded during manual review: %+v error=%v", retained, err)
		}
	}
	if _, first, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: "during-deep-reorg", PriceUSD: "0.6"},
		fixtureAuthorize(wanted[0].Project)); first || !errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatalf("issue during manual review: created=%t error=%v", first, err)
	}
	countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.callback_outbox")
	countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.callback_delivery WHERE state='delivered'")
	if profile.method == Bitcoin {
		node.mustRPC(t, ctx, "invalidateblock", []any{competingBlock}, nil)
		node.mustRPC(t, ctx, "reconsiderblock", []any{replacement}, nil)
		restored, err := reader.Position(ctx)
		if err != nil || restored.TipHash != originalTip.TipHash || restored.TipHeight != originalTip.TipHeight {
			t.Fatalf("Bitcoin Core did not restore its original chain tip: error=%v", err)
		}
		runtime = openBitcoinFixtureDB(t, ctx, btcFixtureRuntime)
		rail, err = Open(ctx, runtime, profile.network, node.reader(t), true)
		bitcoinOK(t, "reopen rail after restoring the booked Bitcoin chain", err)
		if more, err := rail.Step(ctx); more || !errors.Is(err, ErrIncident) {
			t.Fatalf("restored Bitcoin chain cleared manual review: more=%t error=%v", more, err)
		}
		if _, first, err := rail.Create(ctx, wanted[0].Project, orderstore.Intent{ExternalOrderID: "after-chain-restoration", PriceUSD: "0.6"},
			fixtureAuthorize(wanted[0].Project)); first || !errors.Is(err, orderstore.ErrPaymentNotReady) {
			t.Fatalf("issue after chain restoration: created=%t error=%v", first, err)
		}
		for i, invoice := range wanted {
			retained, err := rail.Get(ctx, invoice.Project, invoice.Trade, true)
			if err != nil || retained.State != "paid" || retained.Issue != "reorg" || retained.TxID != txid || retained.Delivery != "acknowledged" {
				t.Fatalf("restored chain changed the merchant's paid invoice: %+v error=%v", retained, err)
			}
			countBitcoinRows(t, ctx, runtime, 1, `SELECT count(*) FROM huetix_utxo.callback_outbox o
 JOIN huetix_utxo.callback_delivery d USING(event_id) JOIN huetix_utxo.observations v USING(network,txid,vout,trade_id)
 WHERE o.network=$1 AND o.txid=$2 AND o.vout=$3 AND o.trade_id=$4 AND o.project_id=$5
 AND v.hash=$6 AND o.signed_body=$7 AND d.state='delivered'`,
				profile.network, txid, i, invoice.Trade, invoice.Project, replacement, frozenCallbacks[i])
		}
		countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.callback_outbox")
		countBitcoinRows(t, ctx, runtime, 2, "SELECT count(*) FROM huetix_utxo.callback_delivery")
		t.Log("Bitcoin outpoints, signed callbacks and ACKs survived chain restoration and rail restart under manual review")
	}
	t.Logf("%s Core regtest and PostgreSQL with the current schema: one transaction paid two projects once, including reorg, outage, restart, late payment, lost ACK and manual review after a finalized reorg", profile.name)
}

func openBitcoinFixtureDB(t *testing.T, ctx context.Context, role string) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", "host=/shared/pg port=5432 dbname="+btcFixtureDB+
		" user="+role+" sslmode=disable passfile=/dev/null")
	bitcoinOK(t, "open disposable PostgreSQL", err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	var safe bool
	err = db.QueryRowContext(ctx, "SELECT inet_server_addr() IS NULL AND inet_client_addr() IS NULL "+
		"AND current_user=$1 AND session_user=$1 AND current_database()=$2 AND current_setting('server_version_num')='180006' "+
		"AND (SELECT shobj_description(oid,'pg_database') FROM pg_database WHERE datname=current_database())='huetix-test:telegram-grant-read-installed:v1' "+
		"AND (SELECT count(*) FROM pg_roles WHERE rolname IN ($3,$4) AND rolcanlogin AND NOT "+
		"(rolsuper OR rolinherit OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls))=2",
		role, btcFixtureDB, btcFixtureOwner, btcFixtureRuntime).Scan(&safe)
	if err != nil || !safe {
		t.Fatalf("disposable PostgreSQL admission for %s: %v", role, err)
	}
	return db
}

func bitcoinOK(t *testing.T, step string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}
func bitcoinExec(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(ctx, query, args...)
	bitcoinOK(t, "write synthetic fixture", err)
}
func countBitcoinRows(t *testing.T, ctx context.Context, db *sql.DB, expected int, query string, args ...any) {
	t.Helper()
	var count int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil || count != expected {
		t.Fatalf("row count %q: got %d, want %d, error %v", query, count, expected, err)
	}
}
func fixtureProject(ch string) string { return "prj_" + strings.Repeat(ch, 32) }
func fixtureAddress(t *testing.T, hrp string, seed byte) string {
	t.Helper()
	data, err := bech32.ConvertBits(bytes.Repeat([]byte{seed}, 20), 8, 5, true)
	bitcoinOK(t, "encode receiver program", err)
	out, err := bech32.Encode(hrp, append([]byte{0}, data...))
	bitcoinOK(t, "encode receiver address", err)
	return out
}
func checkReceiverConflicts(t *testing.T, ctx context.Context, rail *Rail, intent orderstore.Intent, expect ExpectedReceiver, other Invoice, differentVersion int64) {
	t.Helper()
	for _, field := range []string{"address", "version", "project"} {
		wrong := expect
		switch field {
		case "address":
			wrong.Address = other.Address
		case "version":
			wrong.CallbackVersion = differentVersion
		case "project":
			wrong.ProjectID = other.Project
		}
		got, issued, err := rail.CreateBound(ctx, expect.ProjectID, intent, fixtureAuthorize(expect.ProjectID), wrong)
		if !errors.Is(err, orderstore.ErrIntentConflict) || issued || got != (Invoice{}) {
			t.Fatalf("receiver conflict for %s: issued=%t err=%v", field, issued, err)
		}
	}
}

func checkRevokedCreate(t *testing.T, ctx context.Context, admin *sql.DB, rail *Rail, project string, intent orderstore.Intent) {
	t.Helper()
	revoked := errors.New("fixture approval withdrawn")
	var initial *sql.Tx
	calls := 0
	authorize := func(ctx context.Context, tx *sql.Tx, requested string) error {
		calls++
		if requested != project || tx == nil {
			return errors.New("unexpected project or missing transaction")
		}
		if calls == 1 {
			initial = tx
			return nil
		}
		if tx != initial {
			return errors.New("approval moved to another transaction")
		}
		var staged int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM huetix_utxo.invoices
 JOIN huetix_utxo.identities USING (trade_id,project_id,external_order_id,method)
 WHERE project_id=$1 AND external_order_id=$2`, project, intent.ExternalOrderID).Scan(&staged)
		if err != nil || staged != 1 {
			return fmt.Errorf("expected one staged invoice before revocation, saw %d: %v", staged, err)
		}
		return revoked
	}
	invoice, created, err := rail.Create(ctx, project, intent, authorize)
	if !errors.Is(err, revoked) || created || invoice != (Invoice{}) || calls != 2 {
		t.Fatalf("withdrawn approval: calls=%d created=%t err=%v", calls, created, err)
	}
	countBitcoinRows(t, ctx, admin, 0, "SELECT count(*) FROM huetix_utxo.identities WHERE project_id=$1 AND external_order_id=$2", project, intent.ExternalOrderID)
	countBitcoinRows(t, ctx, admin, 0, "SELECT count(*) FROM huetix_utxo.invoices WHERE project_id=$1 AND external_order_id=$2", project, intent.ExternalOrderID)
}

func fixtureAuthorize(expected string) Authorize {
	return func(_ context.Context, tx *sql.Tx, project string) error {
		if tx == nil || project != expected {
			return errors.New("fixture grant denied")
		}
		return nil
	}
}
func saveBitcoinFixture(t *testing.T, ctx context.Context, db *sql.DB, rail *Rail, project, address string) error {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	bitcoinOK(t, "begin receiver registration", err)
	defer tx.Rollback()
	if err := rail.Save(ctx, tx, project, address); err != nil {
		return err
	}
	return tx.Commit()
}
func stepBitcoin(t *testing.T, ctx context.Context, rail *Rail, expectedMore bool) {
	t.Helper()
	more, err := rail.Step(ctx)
	if err != nil || more != expectedMore {
		t.Fatalf("scanner step: more=%t want %t, error %v", more, expectedMore, err)
	}
}
func checkBitcoinInvoices(t *testing.T, ctx context.Context, rail *Rail, wanted []Invoice, state, issue, txid string, confirmations int) {
	t.Helper()
	for i, order := range wanted {
		got, err := rail.Get(ctx, order.Project, order.Trade, true)
		if err != nil || got.Trade != order.Trade || got.Address != order.Address || got.Atoms != order.Atoms ||
			got.TxID != txid || got.State != state || got.Confirmations != confirmations || got.Issue != issue {
			t.Fatalf("invoice %d want %s/%s with %d confirmations: %+v error=%v", i, state, issue, confirmations, got, err)
		}
	}
}
func fixtureSpend(t *testing.T, funded wire.OutPoint, invoices []Invoice) *wire.MsgTx {
	t.Helper()
	raw := wire.NewMsgTx(2)
	input := wire.NewTxIn(&funded, nil, wire.TxWitness{[]byte{0x51}})
	raw.AddTxIn(input)
	for _, invoice := range invoices {
		pkScript, err := hex.DecodeString(invoice.Script)
		bitcoinOK(t, "decode payee script", err)
		raw.AddTxOut(wire.NewTxOut(invoice.Atoms, pkScript))
	}
	return raw
}

func replaceBitcoinMempoolSpend(t *testing.T, ctx context.Context, node *fixtureCore, db *sql.DB, rail *Rail, funded wire.OutPoint, invoices []Invoice) *wire.MsgTx {
	t.Helper()
	// The first regtest block has a 50 BTC subsidy and no transaction fees.
	// Return the change to the public OP_TRUE witness script used by fund().
	const coinbaseSatoshis = 50 * 100_000_000
	witness := sha256.Sum256([]byte{0x51})
	changeScript := append([]byte{0x00, 0x20}, witness[:]...)
	original := fixtureSpend(t, funded, invoices)
	original.TxIn[0].Sequence = 0xfffffffd
	change := int64(coinbaseSatoshis - 1000)
	for _, out := range original.TxOut {
		change -= out.Value
	}
	original.AddTxOut(wire.NewTxOut(change, changeScript))
	replacement := original.Copy()
	replacement.TxOut[len(replacement.TxOut)-1].Value -= 1000
	if original.TxHash() == replacement.TxHash() {
		t.Fatal("higher fee did not change the transaction ID")
	}

	for _, tx := range []*wire.MsgTx{original, replacement} {
		var raw bytes.Buffer
		bitcoinOK(t, "serialize replaceable Bitcoin transaction", tx.Serialize(&raw))
		var accepted string
		node.mustRPC(t, ctx, "sendrawtransaction", []any{hex.EncodeToString(raw.Bytes())}, &accepted)
		var mempool []string
		node.mustRPC(t, ctx, "getrawmempool", nil, &mempool)
		if accepted != tx.TxHash().String() || len(mempool) != 1 || mempool[0] != accepted {
			t.Fatal("Bitcoin Core mempool did not contain only the most recently submitted spend")
		}
		stepBitcoin(t, ctx, rail, false)
		checkBitcoinInvoices(t, ctx, rail, invoices, "waiting", "", "", 0)
		countBitcoinRows(t, ctx, db, 0, "SELECT count(*) FROM huetix_utxo.observations")
		countBitcoinRows(t, ctx, db, 0, "SELECT count(*) FROM huetix_utxo.callback_outbox")
	}
	t.Log("Bitcoin Core replaced the unconfirmed transaction at a higher fee while both invoices stayed Waiting")
	return replacement
}

type bitcoinTestSender func(context.Context, delivery.Message) delivery.Result

func (s bitcoinTestSender) Send(ctx context.Context, m delivery.Message) delivery.Result {
	return s(ctx, m)
}

// Each merchant keeps its credited event as a single immutable file. The
// process state and TLS listener can be discarded after losing an ACK.
type bitcoinFixtureMerchant struct {
	server *httptest.Server
	client *http.Client
	ledger string
	calls  atomic.Int32
}

func newCoreFixtureMerchant(t *testing.T, invoice Invoice, asset, txid, vout, dir string, loseFirstACK bool) *bitcoinFixtureMerchant {
	t.Helper()
	eventID := invoice.Network + ":" + txid + ":" + vout
	path := fmt.Sprintf("%x.json", sha256.Sum256([]byte(eventID)))
	m := &bitcoinFixtureMerchant{ledger: filepath.Join(dir, path)}
	m.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.calls.Add(1)
		if r.TLS == nil || r.Method != http.MethodPost || r.Host != "merchant.example.invalid" ||
			r.URL.RequestURI() != "/paid" || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil ||
			body["event_id"] != eventID || body["vout"] != vout ||
			body["network"] != invoice.Network || body["crypto"] != asset || body["trade_type"] != invoice.Method ||
			body["trade_id"] != invoice.Trade || body["project_id"] != invoice.Project ||
			body["tx_hash"] != txid || body["actual_amount_raw"] != strconv.FormatInt(invoice.Atoms, 10) ||
			body["actual_amount"] != invoice.Amount() || !merchanttest.VerifyFlatSignature(body, btcFixtureKey, body["signature"]) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		first, err := storeBitcoinCallback(m.ledger, raw)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if first && loseFirstACK {
			panic(http.ErrAbortHandler) // the HTTPS stream closes after durable credit, before sending status
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(m.server.Close)
	base := m.server.Client().Transport.(*http.Transport).Clone()
	base.Proxy = nil
	base.DisableKeepAlives = true
	t.Cleanup(base.CloseIdleConnections)
	target, err := url.Parse(m.server.URL + "/paid")
	bitcoinOK(t, "parse local merchant fixture URL", err)
	m.client = &http.Client{Timeout: 3 * time.Second, Transport: bitcoinFixtureTransport{base: base, target: target},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return m
}

type bitcoinFixtureTransport struct {
	base   *http.Transport
	target *url.URL
}

func (t bitcoinFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != btcFixtureEndpoint || r.Method != http.MethodPost ||
		r.Host != "merchant.example.invalid" || r.Header.Get("Content-Type") != "application/json" {
		return nil, errors.New("refused unexpected merchant request")
	}
	local := r.Clone(r.Context())
	local.URL = t.target
	return t.base.RoundTrip(local)
}

func storeBitcoinCallback(path string, raw []byte) (bool, error) {
	dir := filepath.Dir(path)
	scratch, err := os.CreateTemp(dir, ".credit-")
	if err != nil {
		return false, err
	}
	defer os.Remove(scratch.Name())
	_, writeErr := scratch.Write(raw)
	syncErr := scratch.Sync()
	closeErr := scratch.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return false, err
	}
	// Atomically publish only a complete, synced receipt. A retry cannot
	// overwrite an existing credit with different body bytes.
	err = os.Link(scratch.Name(), path)
	first := err == nil
	if errors.Is(err, os.ErrExist) {
		previous, readErr := os.ReadFile(path)
		if readErr != nil || !bytes.Equal(previous, raw) {
			return false, errors.New("stored receipt differs from the retried callback")
		}
	} else if err != nil {
		return false, err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer parent.Close()
	return first, parent.Sync()
}

func checkCoreDelivery(t *testing.T, ctx context.Context, db *sql.DB, rail *Rail, invoices []Invoice, txid, asset string) [2][]byte {
	t.Helper()
	dirs := [2]string{t.TempDir(), t.TempDir()}
	merchants := []*bitcoinFixtureMerchant{
		newCoreFixtureMerchant(t, invoices[0], asset, txid, "0", dirs[0], true),
		newCoreFixtureMerchant(t, invoices[1], asset, txid, "1", dirs[1], false),
	}
	merchantIndex := map[string]int{invoices[0].Project: 0, invoices[1].Project: 1}
	sender := bitcoinTestSender(func(ctx context.Context, m delivery.Message) delivery.Result {
		i, ok := merchantIndex[m.ProjectID]
		if !ok || m.TradeID != invoices[i].Trade || m.Destination != btcFixtureEndpoint || m.KeyVersion != "1" {
			t.Fatalf("callback delivery mismatch for %s", m.ProjectID)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Destination, bytes.NewReader(m.Body))
		bitcoinOK(t, "prepare merchant HTTPS request", err)
		req.GetBody = nil
		req.Header.Set("Content-Type", "application/json")
		resp, err := merchants[i].client.Do(req)
		if err != nil {
			return delivery.TransportFailure
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("merchant %s rejected its callback with HTTP %d", m.ProjectID, resp.StatusCode)
			return delivery.Rejected
		}
		return delivery.ACK
	})
	run := func(worker delivery.Worker, maxSteps int) {
		t.Helper()
		for range maxSteps {
			worked, err := worker.Step(ctx)
			bitcoinOK(t, "deliver signed callback", err)
			if !worked {
				return
			}
		}
	}
	run(delivery.Worker{Queue: delivery.UTXOQueue{DB: db}, Sender: sender}, 2)
	if merchants[0].calls.Load() != 1 || merchants[1].calls.Load() != 1 {
		t.Fatal("the initial HTTPS callbacks must each reach their merchant once")
	}
	countBitcoinRows(t, ctx, db, 1, "SELECT count(*) FROM huetix_utxo.callback_delivery WHERE state='retry' AND last_error='transport_error'")
	countBitcoinRows(t, ctx, db, 1, "SELECT count(*) FROM huetix_utxo.callback_delivery WHERE state='delivered'")
	firstA, err := os.ReadFile(merchants[0].ledger)
	bitcoinOK(t, "read merchant A credit before restart", err)
	merchants[0].server.Close()
	merchants[0] = newCoreFixtureMerchant(t, invoices[0], asset, txid, "0", dirs[0], true)
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		run(delivery.Worker{Queue: delivery.UTXOQueue{DB: db}, Sender: sender}, 2)
		if merchants[0].calls.Load() > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if merchants[0].calls.Load() != 1 || merchants[1].calls.Load() != 1 {
		t.Fatal("the retried callback must reach reopened merchant A only")
	}
	countBitcoinRows(t, ctx, db, 2, "SELECT count(*) FROM huetix_utxo.callback_delivery WHERE state='delivered'")
	var callbacks [2][]byte
	for i, invoice := range invoices {
		saved, err := rail.Get(ctx, invoice.Project, invoice.Trade, true)
		if err != nil || saved.State != "paid" || saved.Delivery != "acknowledged" {
			t.Fatalf("paid invoice after merchant ACK: %+v error=%v", saved, err)
		}
		entries, err := os.ReadDir(dirs[i])
		if err != nil || len(entries) != 1 {
			t.Fatalf("merchant %d must have exactly one durable effect, got %d, error %v", i, len(entries), err)
		}
		var frozen []byte
		err = db.QueryRowContext(ctx, "SELECT signed_body FROM huetix_utxo.callback_outbox WHERE trade_id=$1", invoice.Trade).Scan(&frozen)
		bitcoinOK(t, "read frozen callback", err)
		credited, err := os.ReadFile(merchants[i].ledger)
		bitcoinOK(t, "reopen durable merchant credit", err)
		if !bytes.Equal(frozen, credited) || i == 0 && !bytes.Equal(firstA, credited) {
			t.Fatalf("merchant %d credit differs from the original frozen callback bytes", i)
		}
		callbacks[i] = frozen
	}
	return callbacks
}

type fixtureCore struct {
	profile                         coreFixtureProfile
	dir, config, endpoint           string
	scannerPassword, driverPassword string
	http                            *http.Client
	command                         *exec.Cmd
	exited                          chan error
}

func startCoreFixture(t *testing.T, ctx context.Context, profile coreFixtureProfile) *fixtureCore {
	t.Helper()
	exe, err := os.Open(profile.binary)
	bitcoinOK(t, "open pinned Core executable", err)
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(exe, 64<<20+1))
	_ = exe.Close()
	if err != nil || n > 64<<20 || hex.EncodeToString(sum.Sum(nil)) != profile.digest {
		t.Fatalf("unexpected %s Core executable digest", profile.name)
	}
	dir := t.TempDir()
	bitcoinOK(t, "create regtest directory", os.Mkdir(filepath.Join(dir, "regtest"), 0700))
	loopback, err := net.Listen("tcp4", "127.0.0.1:0")
	bitcoinOK(t, "select regtest loopback port", err)
	addr := loopback.Addr().String()
	bitcoinOK(t, "release test port", loopback.Close())
	node := &fixtureCore{
		profile:         profile,
		dir:             dir,
		config:          filepath.Join(dir, "fixture.conf"),
		endpoint:        "http://" + addr + "/",
		scannerPassword: rand.Text(),
		driverPassword:  rand.Text(),
		http: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 4 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	base := "regtest=1\ndisablewallet=1\nnetworkactive=0\nlisten=0\nlistenonion=0\ndiscover=0\ndnsseed=0\nfixedseeds=0\nserver=1\nprinttoconsole=0\ndbcache=16\nmaxmempool=5\ntxindex=0\nrpcwhitelistdefault=1\n[regtest]\nconnect=0\nrpcallowip=127.0.0.1\nrpcbind=" + addr + "\n"
	methods := "getblockchaininfo,getnetworkinfo,generateblock,getblock,invalidateblock,stop"
	if profile.method == Litecoin {
		base += "rpcserialversion=2\npersistmempool=0\n"
		methods += ",generatetoaddress,getblockhash"
	} else {
		methods += ",getdescriptorinfo,generatetodescriptor,sendrawtransaction,getrawmempool,reconsiderblock"
	}
	if profile.mweb {
		node.activateMWEB(t, ctx, base)
		methods += ",sendrawtransaction"
	}
	base += fixtureRPCConfig("fixture_reader", node.scannerPassword, "getblockchaininfo,getblockhash,getblock")
	base += fixtureRPCConfig("fixture_driver", node.driverPassword, methods)
	bitcoinOK(t, "write offline Core config", os.WriteFile(node.config, []byte(base), 0600))
	t.Cleanup(func() { node.stop(t) })
	node.boot(t, ctx)
	return node
}

func fixtureRPCConfig(name, password, methods string) string {
	salt := rand.Text()
	mac := hmac.New(sha256.New, []byte(salt))
	_, _ = io.WriteString(mac, password)
	return fmt.Sprintf("rpcauth=%s:%s$%s\nrpcwhitelist=%s:%s\n", name, salt, hex.EncodeToString(mac.Sum(nil)), name, methods)
}

func (n *fixtureCore) boot(t *testing.T, ctx context.Context) {
	t.Helper()
	n.command = exec.Command(n.profile.binary, "-datadir="+n.dir, "-conf="+n.config)
	n.command.Env = []string{"HOME=" + n.dir, "LC_ALL=C", "PATH=/usr/bin:/bin"}
	n.command.Dir = n.dir
	n.command.Stdout, n.command.Stderr = io.Discard, io.Discard
	bitcoinOK(t, "start offline Core", n.command.Start())
	n.exited = make(chan error, 1)
	cmd, exited := n.command, n.exited
	go func() { exited <- cmd.Wait() }()
	deadline := time.Now().Add(7 * time.Second)
	for time.Now().Before(deadline) {
		var verify struct {
			Chain string
		}
		if n.rpc(ctx, "getblockchaininfo", nil, &verify) == nil {
			if verify.Chain != "regtest" {
				t.Fatal("Core is on the wrong chain")
			}
			var netInfo struct {
				Version       int
				Networkactive bool
				Connections   int
			}
			n.mustRPC(t, ctx, "getnetworkinfo", nil, &netInfo)
			if netInfo.Version != n.profile.version || netInfo.Networkactive || netInfo.Connections != 0 {
				t.Fatalf("Core version/network scope mismatch: %+v", netInfo)
			}
			return
		}
		select {
		case e := <-exited:
			n.command = nil
			t.Fatalf("offline Core exited during startup: %v", e)
		case <-ctx.Done():
			t.Fatal("timed out waiting for offline Core")
		case <-time.After(30 * time.Millisecond):
		}
	}
	t.Fatal("offline Core did not start")
}

func (n *fixtureCore) stop(t *testing.T) {
	t.Helper()
	if n.command == nil {
		return
	}
	limit := 3 * time.Second
	var stopErr error
	if n.profile.method == Litecoin {
		// The stock Litecoin fixture signals its own pinned child and
		// allows time for the chainstate flush before killing it.
		limit = 18 * time.Second
		stopErr = n.command.Process.Signal(syscall.SIGTERM)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		stopErr = n.rpc(ctx, "stop", nil, nil)
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case exited := <-n.exited:
		if stopErr != nil || exited != nil {
			t.Errorf("Core shutdown: stop=%v process=%v", stopErr, exited)
		}
	case <-timer.C:
		_ = n.command.Process.Kill()
		<-n.exited
		t.Error("Core needed forced shutdown")
	}
	n.command = nil
	if n.profile.method == Litecoin {
		n.checkLitecoinWalletless(t)
		return
	}
	if _, err := os.Lstat(filepath.Join(n.dir, "regtest", "wallets")); !errors.Is(err, os.ErrNotExist) {
		t.Error("wallet directory appeared in the keyless fixture")
	}
}

func (n *fixtureCore) checkLitecoinWalletless(t *testing.T) {
	t.Helper()
	// Litecoin Core may create an empty wallets directory even with the
	// wallet disabled. Check both locations and forbid symlinks or contents.
	for _, base := range []string{n.dir, filepath.Join(n.dir, "regtest")} {
		if _, err := os.Lstat(filepath.Join(base, "wallet.dat")); !errors.Is(err, os.ErrNotExist) {
			t.Error("wallet database appeared in the isolated Litecoin fixture")
		}
		dir := filepath.Join(base, "wallets")
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			t.Error("invalid wallet directory in the isolated Litecoin fixture")
			continue
		}
		wallets, err := os.ReadDir(dir)
		if err != nil || len(wallets) != 0 {
			t.Error("unexpected wallet contents in the isolated Litecoin fixture")
		}
	}
}

func (n *fixtureCore) reader(t *testing.T) Source {
	t.Helper()
	cfg := btcsource.ClientConfig{
		Endpoint: n.endpoint, Username: "fixture_reader", Password: n.scannerPassword, Timeout: 3 * time.Second,
	}
	if n.profile.method == Litecoin {
		r, err := ltcsource.NewRegtest(cfg)
		bitcoinOK(t, "connect read-only Litecoin Core client", err)
		t.Cleanup(r.CloseIdleConnections)
		return r
	}
	r, err := btcsource.NewRegtest(cfg)
	bitcoinOK(t, "connect read-only Bitcoin Core client", err)
	t.Cleanup(r.CloseIdleConnections)
	return r
}

// Report the first failed source boundary without logging any RPC arguments,
// response values or credentials. The additional read is confined to this
// pinned local regtest and is only used to describe the failed wire shape.
func probeLitecoinFixtureRead(t *testing.T, ctx context.Context, node *fixtureCore, reader Source) {
	t.Helper()
	if _, err := reader.HashAt(ctx, 0); err != nil {
		t.Fatalf("Litecoin Core genesis lookup: %v", err)
	}
	position, err := reader.Position(ctx)
	if err != nil {
		var raw json.RawMessage
		probeErr := node.rpc(ctx, "getblockchaininfo", nil, &raw)
		t.Fatalf("Litecoin Core position: %v; driver read=%v; shape=%v", err, probeErr, fixtureJSONShape(raw))
	}
	if position.InitialDownload || position.TipHeight < 1 || position.TipHeight != position.HeaderHeight || position.Network != ltcsource.NetworkRegtest {
		t.Fatalf("Litecoin Core position refused: network=%s height=%d headers=%d initial_download=%t",
			position.Network, position.TipHeight, position.HeaderHeight, position.InitialDownload)
	}
	if _, err := reader.ReadBlock(ctx, position.TipHeight); err != nil {
		var raw json.RawMessage
		probeErr := node.rpc(ctx, "getblock", []any{position.TipHash, 2}, &raw)
		var block struct {
			Transactions []struct {
				Inputs  []json.RawMessage `json:"vin"`
				Outputs []json.RawMessage `json:"vout"`
			} `json:"tx"`
		}
		_ = json.Unmarshal(raw, &block)
		var input, output []string
		if len(block.Transactions) != 0 {
			coinbase := block.Transactions[0]
			if len(coinbase.Inputs) != 0 {
				input = fixtureJSONShape(coinbase.Inputs[0])
			}
			if len(coinbase.Outputs) != 0 {
				output = fixtureJSONShape(coinbase.Outputs[0])
			}
		}
		t.Fatalf("Litecoin Core full block at height %d: %v; driver read=%v; body_bytes=%d; block=%v; coinbase input=%v output=%v",
			position.TipHeight, err, probeErr, len(raw), fixtureJSONShape(raw), input, output)
	}
}

func fixtureJSONShape(raw json.RawMessage) []string {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || len(object) > 48 {
		return nil
	}
	fields := make([]string, 0, len(object))
	for key, value := range object {
		value = bytes.TrimSpace(value)
		if len(key) > 40 || len(value) == 0 || strings.ContainsAny(key, "\t\r\n") {
			continue
		}
		kind := "number"
		switch value[0] {
		case '"':
			kind = "string"
		case '[':
			kind = "array"
		case '{':
			kind = "object"
		case 't', 'f':
			kind = "bool"
		case 'n':
			kind = "null"
		}
		fields = append(fields, key+"="+kind)
	}
	sort.Strings(fields)
	return fields
}

func (n *fixtureCore) mustRPC(t *testing.T, ctx context.Context, method string, args []any, dst any) {
	t.Helper()
	bitcoinOK(t, "Core "+method, n.rpc(ctx, method, args, dst))
}

func (n *fixtureCore) rpc(ctx context.Context, method string, args []any, dst any) error {
	if args == nil {
		args = []any{}
	}
	input := map[string]any{"id": "utxo-core-test", "method": method, "params": args}
	if n.profile.method == Bitcoin {
		input["jsonrpc"] = "2.0"
	}
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("fixture_driver", n.driverPassword)
	resp, err := n.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusInternalServerError {
		return fmt.Errorf("RPC status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		return errors.New("invalid bounded RPC response")
	}
	var envelope struct {
		ID     string
		Result json.RawMessage
		Error  *struct {
			Code    int
			Message string
		}
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if envelope.Error != nil {
		return fmt.Errorf("regtest RPC error %d: %s", envelope.Error.Code, envelope.Error.Message)
	}
	if envelope.ID != "utxo-core-test" || len(envelope.Result) == 0 {
		return errors.New("RPC response did not match the fixture call")
	}
	if dst == nil {
		return nil
	}
	return json.Unmarshal(envelope.Result, dst)
}

func (n *fixtureCore) fund(t *testing.T, ctx context.Context) (string, [2]wire.OutPoint) {
	t.Helper()
	witness := sha256.Sum256([]byte{0x51})
	var target string
	var blocks []string
	if n.profile.method == Litecoin {
		target = litecoinMiningAddress(t, n.profile.hrp)
		if n.profile.mweb {
			// The one-off miner already laid down the two keyless coinbases.
			blocks = make([]string, 2)
			for i := range blocks {
				n.mustRPC(t, ctx, "getblockhash", []any{i + 1}, &blocks[i])
			}
		} else {
			n.mustRPC(t, ctx, "generatetoaddress", []any{102, target}, &blocks)
		}
	} else {
		script := "0020" + hex.EncodeToString(witness[:])
		var result struct {
			Descriptor     string
			Hasprivatekeys bool
		}
		n.mustRPC(t, ctx, "getdescriptorinfo", []any{"raw(" + script + ")"}, &result)
		if result.Hasprivatekeys || !strings.HasPrefix(result.Descriptor, "raw("+script+")#") {
			t.Fatal("fixture needs a public OP_TRUE witness descriptor")
		}
		target = result.Descriptor
		n.mustRPC(t, ctx, "generatetodescriptor", []any{102, target}, &blocks)
	}
	expectedBlocks := 102
	if n.profile.mweb {
		expectedBlocks = 2
	}
	if len(blocks) != expectedBlocks {
		t.Fatalf("expected mature coinbase UTXO, got %d blocks", len(blocks))
	}
	var outpoints [2]wire.OutPoint
	for i := range outpoints {
		var coin struct {
			Height int
			Tx     []string
		}
		n.mustRPC(t, ctx, "getblock", []any{blocks[i], 1}, &coin)
		if coin.Height != i+1 || len(coin.Tx) != 1 {
			t.Fatal("fixture block did not contain the expected coinbase")
		}
		hash, err := chainhash.NewHashFromStr(coin.Tx[0])
		bitcoinOK(t, "decode mature coinbase outpoint", err)
		outpoints[i] = wire.OutPoint{Hash: *hash, Index: 0}
	}
	return target, outpoints
}

func (n *fixtureCore) mine(t *testing.T, ctx context.Context, miningTarget string, raw ...string) string {
	t.Helper()
	if raw == nil {
		raw = []string{}
	}
	if n.profile.mweb {
		// generateblock assumes a single coinbase in the Core 0.21.5.8
		// template. Active MWEB adds HogEx, so mine via the actual mempool.
		for _, tx := range raw {
			var id string
			n.mustRPC(t, ctx, "sendrawtransaction", []any{tx, 0}, &id)
			if !hashRE.MatchString(id) {
				t.Fatal("invalid isolated transaction id")
			}
		}
		return n.generateLitecoinBlocks(t, ctx, miningTarget, 1)
	}
	var result struct{ Hash string }
	n.mustRPC(t, ctx, "generateblock", []any{miningTarget, raw}, &result)
	if !hashRE.MatchString(result.Hash) {
		t.Fatal("invalid generated block hash")
	}
	return result.Hash
}
