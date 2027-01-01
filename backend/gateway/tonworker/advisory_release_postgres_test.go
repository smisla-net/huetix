package tonworker_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
	pilot "github.com/smisla-net/huetix/tests/gateway/ton-pilot"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const releaseDB = "huetix_ton_release_qa"
const releaseStockRole = "ton_release_qa_stock"
const releaseMigrateRole = "ton_release_qa_migrator"

var lostReleaseACK = errors.New("fixture release COMMIT acknowledgement unavailable")

type releaseAckConnector struct {
	driver.Connector
	lose atomic.Bool
}

type releaseAckConn struct {
	*stdlib.Conn
	fault  *releaseAckConnector
	active *releaseAckTx
}

type releaseAckTx struct {
	driver.Tx
	conn    *releaseAckConn
	release bool
}

func (c *releaseAckConnector) Connect(ctx context.Context) (driver.Conn, error) {
	sc, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &releaseAckConn{Conn: sc.(*stdlib.Conn), fault: c}, nil
}

func (c *releaseAckConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.active = &releaseAckTx{Tx: tx, conn: c}
	return c.active, nil
}

func (c *releaseAckConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	res, err := c.Conn.ExecContext(ctx, q, args)
	if c.active != nil && err == nil && strings.Contains(q, "UPDATE huetix_m0.ton_watch SET last_lt=") {
		c.active.release = true
	}
	return res, err
}

func (tx *releaseAckTx) Commit() error {
	defer func() { tx.conn.active = nil }()
	err := tx.Tx.Commit() // Real PostgreSQL commit first; omit only its acknowledgement.
	if err == nil && tx.release && tx.conn.fault.lose.Swap(false) {
		return lostReleaseACK
	}
	return err
}

func (tx *releaseAckTx) Rollback() error {
	defer func() { tx.conn.active = nil }()
	return tx.Tx.Rollback()
}

func TestPostgresTONCommittedNativeReceiptHandoff(t *testing.T) {
	if os.Getenv("HUETIX_TON_ADVISORY_RELEASE_QA") != "1" {
		t.Skip("explicit virgin local PostgreSQL 18.6 fixture only")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 27*time.Second)
	defer cancel()
	dsn := func(role string) string {
		return "host=/var/run/postgresql dbname=" + releaseDB + " user=" + role + " sslmode=disable"
	}
	connect := func(role string) *sql.DB {
		t.Helper()
		db, err := database.Open(ctx, dsn(role))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var virgin bool
		err = db.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND inet_server_addr() IS NULL
		 AND current_setting('server_version_num')='180006' AND to_regnamespace('huetix_m0') IS NULL AND to_regnamespace('huetix_ton_advisory') IS NULL`,
			releaseDB, role).Scan(&virgin)
		if err != nil || !virgin {
			t.Fatal("requires virgin disposable PostgreSQL and exact local roles", err)
		}
		return db
	}
	mig, stock := connect(releaseMigrateRole), connect(releaseStockRole)
	steps := gateway.EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true)
	if err := database.Migrate(ctx, mig, releaseStockRole, steps); err != nil {
		t.Fatal(err)
	}
	exec := func(db *sql.DB, q string, params ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, params...); err != nil {
			t.Fatal(err)
		}
	}
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	exec(stock, "INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','synthetic')", project)
	exec(stock, "INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)",
		pilot.ActiveOwner, project, pilot.Friendly(pilot.ActiveOwner, false))
	exec(stock, "UPDATE huetix_m0.projects SET current_ton_owner_raw=$2 WHERE id=$1", project, pilot.ActiveOwner)

	history := pilot.NewHistory()
	at := time.Now().UTC().Truncate(time.Second)
	anchor := history.Append(pilot.Input{Account: pilot.ActiveOwner, Variant: pilot.Service, At: at.Add(-time.Minute)})
	mockAppend := func() pilot.Ref {
		return history.Append(pilot.Input{Account: pilot.ActiveOwner, Variant: pilot.Active, At: at, Body: cell.BeginCell().EndCell()})
	}
	const fixtureAuth = "synthetic-ton-native-release-handoff"
	var makeStale, replaceBoundary atomic.Bool
	var replacements atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Header.Get("X-API-Key") != fixtureAuth {
			t.Error("expected authenticated synthetic TON source")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v3/transactions" && r.URL.Query().Get("end_lt") != "" && makeStale.Swap(false) {
			res, err := mig.ExecContext(r.Context(), `UPDATE huetix_m0.ton_backfill SET next_hash=decode(repeat('7a',32),'hex')
			  WHERE network='ton-mainnet' AND account_raw=$1`, pilot.ActiveOwner)
			if err != nil {
				t.Error("cannot create controlled stale CAS fixture", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if n, e := res.RowsAffected(); e != nil || n != 1 {
				t.Error("expected one existing fixture backfill row", n, e)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		if r.URL.Path != "/api/v3/masterchainInfo" {
			history.ServeHTTP(w, r)
			return
		}
		reply := httptest.NewRecorder()
		history.ServeHTTP(reply, r)
		var envelope map[string]map[string]any
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &envelope) != nil || envelope["last"] == nil {
			t.Error("bad fixture boundary")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		envelope["last"]["gen_utime"] = strconv.FormatInt(at.Unix(), 10)
		if replaceBoundary.Swap(false) {
			// Same synthetic MC/time; new valid nonzero 32-byte encodings.
			// This is not a claim of a real source fork.
			digests := map[string][32]byte{"root_hash": {0x6e}, "file_hash": {0xe6}}
			for key, hash := range digests {
				encoded := base64.StdEncoding.EncodeToString(hash[:])
				old, ok := envelope["last"][key].(string)
				if !ok || old == encoded {
					t.Error("fixture expected two different source anchors", key)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				envelope["last"][key] = encoded
			}
			replacements.Add(1)
		}
		_ = json.NewEncoder(w).Encode(envelope)
	}))
	t.Cleanup(server.Close)
	ca := filepath.Join(t.TempDir(), "release-fixture.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", ca)
	source, err := tonsource.NewClient(tonsource.Config{Endpoint: server.URL + "/api/v3", APIKey: fixtureAuth, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(source.Close)

	step := func(worker *tonworker.Worker, advances bool, wantErr error, requests int) {
		t.Helper()
		small, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		before := len(history.Calls())
		got, err := worker.Step(small)
		if got != advances || !errors.Is(err, wantErr) || len(history.Calls())-before != requests {
			t.Fatal("ordinary stock result or provider call count changed", got, err, len(history.Calls())-before)
		}
	}
	watch := func(ref pilot.Ref, backfilled bool) {
		t.Helper()
		var hash string
		var ongoing bool
		err := stock.QueryRowContext(ctx, `SELECT encode(w.last_hash,'hex'),
		   EXISTS(SELECT FROM huetix_m0.ton_backfill b WHERE (b.network,b.account_raw)=(w.network,w.account_raw))
		   FROM huetix_m0.ton_watch w WHERE w.network='ton-mainnet' AND w.account_raw=$1`,
			pilot.ActiveOwner).Scan(&hash, &ongoing)
		if err != nil || hash != ref.HexHash() || ongoing != backfilled {
			t.Fatal("independent connection did not see the expected committed watch/backfill", hash, ongoing, err)
		}
	}
	empty := func(receipts <-chan tonsource.NativeReceiptWitness) {
		t.Helper()
		select {
		case <-receipts:
			t.Fatal("unexpected optional release")
		default:
		}
	}
	take := func(receipts <-chan tonsource.NativeReceiptWitness, ref pilot.Ref) {
		t.Helper()
		select {
		case message := <-receipts:
			item, meta, ok := message.CanonicalMaterial()
			if !ok || item.Raw != nil || item.Cursor.LT != ref.LT || item.Cursor.Hash != meta.Receiving.Hash || hex.EncodeToString(item.Cursor.Hash[:]) != ref.HexHash() || !message.MatchesReceiver(pilot.ActiveOwner) {
				t.Fatal("handoff did not carry the exact optional source witness")
			}
		default:
			t.Fatal("no nonblocking handoff for verified stock commit")
		}
		empty(receipts)
	}

	off, err := tonworker.New(stock, source)
	if err != nil {
		t.Fatal(err)
	}
	step(off, true, nil, 2)
	watch(anchor, false)
	offHead := mockAppend()
	step(off, true, nil, 4)
	watch(offHead, false)

	cfg, err := pgx.ParseConfig(dsn(releaseStockRole))
	if err != nil {
		t.Fatal(err)
	}
	connector := &releaseAckConnector{Connector: stdlib.GetConnector(*cfg)}
	workerDB := sql.OpenDB(connector)
	t.Cleanup(func() { _ = workerDB.Close() })
	a, err := tonsource.ParseAddress(pilot.ActiveOwner)
	if err != nil {
		t.Fatal(err)
	}
	worker, receipts, err := tonworker.NewWithCommittedNativeReceipt(workerDB, source, a)
	if err != nil {
		t.Fatal(err)
	}
	first := mockAppend()
	step(worker, true, nil, 4)
	watch(first, false)
	// Do not drain the single slot. Another full release must not wait or
	// replace the queued witness.
	busy := mockAppend()
	step(worker, true, nil, 4)
	watch(busy, false)
	take(receipts, first)

	_ = mockAppend()
	head := mockAppend()
	step(worker, true, nil, 3) // durable first, incomplete page
	watch(busy, true)
	empty(receipts)
	step(worker, true, nil, 3) // tail commits the range, not a one-row head capture
	watch(head, false)
	empty(receipts)

	cas := mockAppend()
	makeStale.Store(true)
	step(worker, true, nil, 4) // original nil-error no-op semantics retained
	watch(head, true)
	empty(receipts)
	exec(mig, `UPDATE huetix_m0.ton_backfill SET next_hash=decode($2,'hex')
	 WHERE network='ton-mainnet' AND account_raw=$1`, pilot.ActiveOwner, cas.HexHash())
	var originalMC int
	var originalTime time.Time
	if err := stock.QueryRowContext(ctx, `SELECT pin_mc_seqno,pin_at FROM huetix_m0.ton_backfill
	  WHERE network='ton-mainnet' AND account_raw=$1`, pilot.ActiveOwner).Scan(&originalMC, &originalTime); err != nil ||
		originalMC != cas.MC || !originalTime.Equal(at) {
		t.Fatal("expected old range at the same MC/time as the synthetic resumed source", err)
	}
	replaceBoundary.Store(true)
	step(worker, true, nil, 3)
	watch(cas, false)
	if replacements.Load() != 1 {
		t.Fatal("did not exercise a different root/file on the preopened range")
	}
	empty(receipts)

	fresh := mockAppend()
	step(worker, true, nil, 4)
	watch(fresh, false)
	take(receipts, fresh)

	unknown := mockAppend()
	connector.lose.Store(true)
	step(worker, false, lostReleaseACK, 4)
	watch(unknown, false) // actual server commit, caller lacked proof
	empty(receipts)
	step(worker, false, nil, 2) // same-head refresh is not a new event
	empty(receipts)

	differentPin := mockAppend()
	makeStale.Store(true)
	step(worker, true, nil, 4)
	watch(unknown, true)
	empty(receipts)
	exec(mig, `UPDATE huetix_m0.ton_backfill SET next_hash=decode($2,'hex')
	 WHERE network='ton-mainnet' AND account_raw=$1`, pilot.ActiveOwner, differentPin.HexHash())
	// Provider boundary advances for another synthetic account, not for
	// the pending receiver. Stock keeps its original saved release pin.
	history.Append(pilot.Input{Account: pilot.EmptyOwner, Variant: pilot.Service, At: at})
	step(worker, true, nil, 3)
	watch(differentPin, false)
	empty(receipts)

	b, err := tonsource.ParseAddress(pilot.EmptyOwner)
	if err != nil {
		t.Fatal(err)
	}
	other, wrongScope, err := tonworker.NewWithCommittedNativeReceipt(stock, source, b)
	if err != nil {
		t.Fatal(err)
	}
	otherHead := mockAppend()
	step(other, true, nil, 4)
	watch(otherHead, false)
	empty(wrongScope)

	var untouched bool
	err = stock.QueryRowContext(ctx, `SELECT to_regnamespace('huetix_ton_advisory') IS NULL
	   AND NOT EXISTS(SELECT FROM huetix_m0.payment_effects) AND NOT EXISTS(SELECT FROM huetix_m0.callback_outbox)
	   AND NOT EXISTS(SELECT FROM huetix_m0.ton_dispositions)`).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatal("release handoff must not install optional state or settle money", err)
	}
	if err := database.CheckRuntime(ctx, stock, steps); err != nil {
		t.Fatal("stock schema gate changed", err)
	}
	t.Log("stock authenticated Page counts unchanged; one exact acknowledged full-page witness; full mailbox, partial/tail, stale CAS, resumed same MC/time with different root/file, lost real commit ACK, refresh, newer pin and wrong receiver add none")
}
