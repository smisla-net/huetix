//go:build linux

package utxo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/bscassetquote"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

// In the existing isolated Workspace fixture, check the saved browser writes and
// roll back the version-rotation checks before verifying payments.
func checkWorkspaceBSC(t *testing.T, ctx context.Context, db *sql.DB, project string) {
	key, err := os.ReadFile("/run/huetix-networks/bsc-key")
	if err != nil {
		t.Fatal("BSC key missing")
	}
	s, err := bscsettings.New(db, key)
	if err != nil {
		t.Fatal("BSC store")
	}
	x, err := s.Load(ctx)
	if err != nil || x.Endpoint != "https://rpc.example.org/replacement-fixture" || len(x.Native) != 1 || x.Native[0].Project != project || x.Native[0].Version != 2 {
		t.Fatal("BSC replacement readback")
	}
	native := x.Native[0]
	current, err := s.Read(ctx, project, "fixture-owner")
	if err != nil || !current.Available || !current.BNB || !current.USDT || !current.Configured {
		t.Fatal("BSC switches")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("BSC transaction")
	}
	defer tx.Rollback()
	exec := func(sqlText string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, sqlText, args...); err != nil {
			t.Fatal("BSC fixture query failed")
		}
	}
	exec(`SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project)
	revision := current.Revision
	if s.SetUSDC(ctx, tx, project, false, revision-1) != bscsettings.ErrConflict {
		t.Fatal("stale USDC tab")
	}
	toggle := func(enable bool) {
		t.Helper()
		if err := s.Save(ctx, tx, project, bscsettings.Change{Revision: &revision, BNB: &enable}); err != nil {
			t.Fatal("BNB toggle", err)
		}
		revision++
	}
	toggle(false)
	var ok bool
	if tx.QueryRowContext(ctx, `SELECT bnb_address IS NULL AND NOT bnb_enabled FROM huetix_coss.bsc_methods WHERE project_id=$1`, project).Scan(&ok) != nil || !ok {
		t.Fatal("pending BNB watch not released")
	}
	toggle(true)
	exec(`INSERT INTO huetix_m0.bnb_watch(project_id,recipient,start_height,start_parent_hash)
 VALUES($1,$2,101,'0x'||repeat('1',64))`, project, native.Address)
	exec(`INSERT INTO huetix_m0.bnb_gross_pilot(singleton,profile,project_id,recipient,callback_version,callback_profile,source_digest)
 VALUES(true,'bsc-bnb-gross-direct-v1',$1,$2,$3,'epusdt-bsc-bnb-v1',$4)`, project, native.Address, native.Version, x.SourceDigest)
	// The Chrome setup already reserved other callback versions for TRON
	// and Ethereum. Allocate from the full project history under its row lock.
	var next int64
	if tx.QueryRowContext(ctx, `SELECT max(version)+1 FROM huetix_m0.callback_versions WHERE project_id=$1`, project).Scan(&next) != nil || next <= native.Version {
		t.Fatal("missing callback history")
	}
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,bsc_usdc_profile)
 VALUES($1,$2,'https://merchant.example.org/new-hook',repeat('a',64),'epusdt-bsc-usdc-v1')`, project, next)
	exec(`UPDATE huetix_m0.projects SET callback_version=$2 WHERE id=$1`, project, next)
	if bscsettings.ChangedTarget(ctx, tx, project) != nil {
		t.Fatal("webhook changed")
	}
	revision++
	toggle(true)
	if tx.QueryRowContext(ctx, `SELECT bnb_enabled AND bnb_version=$2 AND bnb_address=$1
 AND (SELECT count(*)=2 AND min(callback_version)=$4 AND max(callback_version)=$2 FROM huetix_m0.bnb_gross_pilot)
 FROM huetix_coss.bsc_methods WHERE project_id=$3`, native.Address, next, project, native.Version).Scan(&ok) != nil || !ok {
		t.Fatal("BNB historical webhook not preserved")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal("rollback BNB configuration checks", err)
	}
	checkWorkspaceBNBPayments(t, ctx, db, s, native)
}

// All network replies come from a single in-memory RPC controlled by the
// disposable fixture. The normal verifier checks both wallets in one block.
type workspaceBNBRPC struct {
	head     bnbsource.Header
	txs      []map[string]any
	receipts map[string]map[string]any
	wallets  map[string]bool
}

func (r *workspaceBNBRPC) Call(_ context.Context, method string, params []any) (json.RawMessage, error) {
	var result any
	switch method {
	case "eth_chainId":
		result = "0x38"
	case "eth_getBlockByNumber":
		if params[0] != "finalized" && params[0] != fmt.Sprintf("0x%x", r.head.Height) {
			return nil, fmt.Errorf("missing synthetic block")
		}
		row := map[string]any{"number": fmt.Sprintf("0x%x", r.head.Height), "hash": r.head.Hash,
			"parentHash": r.head.ParentHash, "timestamp": fmt.Sprintf("0x%x", r.head.Timestamp)}
		if params[1] == true {
			row["transactions"] = r.txs
		}
		result = row
	case "eth_getCode":
		block, ok := params[1].(map[string]any)
		if !ok || block["blockHash"] != r.head.Hash || block["requireCanonical"] != true || !r.wallets[params[0].(string)] {
			return nil, fmt.Errorf("unverified synthetic wallet")
		}
		result = "0x"
	case "eth_getBlockTransactionCountByHash":
		if params[0] != r.head.Hash {
			return nil, fmt.Errorf("different synthetic block hash")
		}
		result = fmt.Sprintf("0x%x", len(r.txs))
	case "eth_getTransactionReceipt":
		result = r.receipts[params[0].(string)]
	default:
		return nil, fmt.Errorf("unsupported synthetic method %s", method)
	}
	return json.Marshal(result)
}

func (r *workspaceBNBRPC) advance(t *testing.T, now time.Time, invoices ...bnbstore.Invoice) {
	t.Helper()
	r.head = bnbsource.Header{Height: r.head.Height + 1, Timestamp: uint64(now.Unix()),
		Hash: fmt.Sprintf("0x%064x", r.head.Height+1), ParentHash: r.head.Hash}
	r.txs = make([]map[string]any, 0, len(invoices))
	r.receipts = make(map[string]map[string]any)
	for i, invoice := range invoices {
		amount, ok := new(big.Int).SetString(invoice.Amount.PayableWei, 10)
		if !ok {
			t.Fatal("unexpected payable amount")
		}
		hash := fmt.Sprintf("0x%064x", 10000+i)
		row := map[string]any{"hash": hash, "blockNumber": fmt.Sprintf("0x%x", r.head.Height), "blockHash": r.head.Hash,
			"transactionIndex": fmt.Sprintf("0x%x", i), "from": "0x" + strings.Repeat("29", 20), "to": invoice.Recipient,
			"value": "0x" + amount.Text(16), "input": "0x", "gas": "0x5208", "type": "0x0", "v": "0x93"}
		r.txs = append(r.txs, row)
		r.receipts[hash] = map[string]any{"transactionHash": hash, "blockNumber": row["blockNumber"], "blockHash": row["blockHash"],
			"transactionIndex": row["transactionIndex"], "from": row["from"], "to": row["to"], "status": "0x1",
			"gasUsed": "0x5208", "type": "0x0", "contractAddress": nil, "logs": []any{}}
	}
}

func checkWorkspaceBNBPayments(t *testing.T, ctx context.Context, db *sql.DB, settings *bscsettings.Store, original bscsettings.Native) {
	t.Helper()
	project := "prj_" + strings.Repeat("d", 32)
	address := "0x" + strings.Repeat("77", 20)
	rpc := &workspaceBNBRPC{
		head: bnbsource.Header{Height: 100, Timestamp: uint64(time.Now().Add(-time.Second).Unix()),
			Hash: fmt.Sprintf("0x%064x", 100), ParentHash: fmt.Sprintf("0x%064x", 99)},
		wallets: map[string]bool{original.Address: true, address: true},
	}
	setup, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("open BNB test setup", err)
	}
	defer setup.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := setup.ExecContext(ctx, query, args...); err != nil {
			t.Fatal("BNB test setup failed", err)
		}
	}
	exec(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture-owner','BNB CI Shop')`, project)
	exec(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,101)`, address, project)
	exec(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
 VALUES($1,1,'https://merchant.example.org/bnb-fixture',repeat('b',64))`, project)
	exec(`UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, project, address)
	exec(`UPDATE huetix_m0.recipients SET start_height=101 WHERE address=$1 AND start_height IS NULL`, original.Address)
	exec(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,100,$3,true),($2,100,$3,true)
 ON CONFLICT(recipient) DO UPDATE SET checked=true`, original.Address, address, rpc.head.Hash)
	revision, _, err := settings.Global(ctx)
	enable := true
	if err != nil || settings.Save(ctx, setup, project, bscsettings.Change{Revision: &revision, BNB: &enable}) != nil {
		t.Fatal("enable BNB for second project", err)
	}
	if err := setup.Commit(); err != nil {
		t.Fatal("commit BNB fixture setup", err)
	}
	x, err := settings.Load(ctx)
	if err != nil || len(x.Native) != 2 {
		t.Fatal("read two enabled BNB targets", err)
	}
	reader := bnbsource.NewSharedGrossDirectVerifier(rpc)
	store := bnbstore.Store{DB: db}
	ready := bnbstore.IssuanceReadiness{DB: db}
	bound, err := reader.Bound(ctx)
	if err != nil {
		t.Fatal("pin BNB initial boundary", err)
	}
	var pilots []bnbstore.GrossPilot
	for _, n := range x.Native {
		p := bnbstore.GrossPilot{WorkspaceGeneration: x.Generation, Project: n.Project, Recipient: n.Address,
			CallbackVersion: n.Version, Destination: n.Destination, KeyDigest: n.KeyDigest, SourceDigest: x.SourceDigest}
		pin, err := reader.CheckGrossDirectRecipient(ctx, bound, p.Recipient)
		if err != nil {
			t.Fatal("verify assigned wallet", err)
		}
		if err = store.AdmitGrossPilot(ctx, p, reader, pin); err != nil {
			t.Fatal("admit independently verified BNB watch", err)
		}
		pilots = append(pilots, p)
	}

	if pilots[0].Project != original.Project {
		pilots[0], pilots[1] = pilots[1], pilots[0]
	}
	advance := func() (bnbsource.Boundary, bnbstore.FrontierProbe, bnbsource.CoveredBlock) {
		t.Helper()
		snap, err := store.Snapshot(ctx)
		if err != nil || snap.Generation != 2 || len(snap.Watches) != 2 {
			t.Fatal("both projects must share one durable frontier", err)
		}
		probe, err := store.ArmFrontierProbe(ctx, snap)
		if err != nil {
			t.Fatal("arm BNB probe", err)
		}
		bound, err := reader.Bound(ctx)
		if err != nil {
			t.Fatal("verify BNB head", err)
		}
		if err = store.AcceptFrontierProbe(ctx, probe, bound); err != nil {
			t.Fatal("accept BNB probe", err)
		}
		block, err := reader.ReadBlock(ctx, bound, snap.Anchor, snap.Addresses())
		if err != nil {
			t.Fatal("verify full block for both saved wallets", err)
		}
		if applied, err := store.CommitBlock(ctx, snap, block); err != nil || !applied {
			t.Fatal("commit shared BNB coverage", err)
		}
		return bound, probe, block
	}
	rpc.advance(t, time.Now())
	bound, probe, _ := advance()
	intent := orderstore.Intent{ExternalOrderID: "test-bnb-shared", PriceUSD: "10.00"}
	var invoices []bnbstore.Invoice
	var issuers []bnbstore.Issuer
	for _, p := range pilots {
		pin, err := reader.CheckGrossDirectRecipient(ctx, bound, p.Recipient)
		if err != nil {
			t.Fatal("refresh scoped wallet proof", err)
		}
		if err = ready.CertifyGross(ctx, p.Project, p.Recipient, bound, probe, reader, pin); err != nil {
			t.Fatal("certify scoped proof at shared tip", err)
		}
		for _, other := range pilots {
			if other.Project != p.Project && pin.ValidFor(reader, other.Recipient) {
				t.Fatal("one wallet proof authorized another wallet")
			}
		}
		key := probe.GrossIssueKey(bound.Head(), p.Project, p.Recipient)
		issuer := bnbstore.Issuer{DB: db, Pilot: &p, CheckoutOrigin: "https://pay.gateway.test",
			CheckIssue: func(ctx context.Context, tx *sql.Tx, project string) error {
				enabled, err := bscsettings.BNBEnabled(ctx, tx, project, x.Generation, true)
				if err != nil || !enabled {
					return orderstore.ErrPaymentNotReady
				}
				return nil
			},
			Quote: func(context.Context) (bnbstore.NativeQuote, error) {
				return bnbstore.NativeQuote{Method: bnbsource.Method, RateUSDPerAsset: "400", SourceVersion: bscassetquote.BNBSourceVersion,
					ObservedAt: time.Now().Add(-time.Second)}, nil
			},
			AcquireProof: func(asked bnbstore.GrossIssueKey) (func() bool, func()) {
				if asked != key {
					return nil, nil
				}
				return func() bool { return pin.ValidFor(reader, p.Recipient) }, func() {}
			},
		}
		auth := func(_ context.Context, _ *sql.Tx, id string) error {
			if id != p.Project {
				return orderstore.ErrMissing
			}
			return nil
		}
		o, created, err := issuer.CreateAuthorized(ctx, p.Project, intent, auth)
		if err != nil || !created || o.Recipient != p.Recipient {
			t.Fatal("issue separately scoped native BNB invoice", err)
		}
		issuers = append(issuers, issuer)
		invoices = append(invoices, o)
	}
	if invoices[0].Amount.PayableWei != invoices[1].Amount.PayableWei || invoices[0].TradeID == invoices[1].TradeID {
		t.Fatal("identical amount and external ID must remain independent for distinct receivers")
	}

	// Stop new issuance for one wallet with an unpaid invoice and verify
	// that a later shared block still settles that existing obligation.
	pause, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("open BNB pause", err)
	}
	defer pause.Rollback()
	paused := pilots[1].Project
	if _, err := pause.ExecContext(ctx, "SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE", paused); err != nil {
		t.Fatal("lock target project before BNB pause", err)
	}
	revision, _, err = settings.Global(ctx)
	enable = false
	if err != nil || settings.Save(ctx, pause, paused, bscsettings.Change{Revision: &revision, BNB: &enable}) != nil {
		t.Fatal("pause only one admitted wallet", err)
	}
	if err := pause.Commit(); err != nil {
		t.Fatal("commit BNB pause", err)
	}
	a, errA := settings.Read(ctx, pilots[0].Project, "fixture-owner")
	b, errB := settings.Read(ctx, paused, "fixture-owner")
	if paused != project || errA != nil || errB != nil || !a.Available || !a.BNB || !b.Available || b.BNB {
		t.Fatal("BNB availability and switch scope")
	}
	auth := func(_ context.Context, _ *sql.Tx, id string) error {
		if id != paused {
			return orderstore.ErrMissing
		}
		return nil
	}
	if _, _, err := issuers[1].CreateAuthorized(ctx, paused, orderstore.Intent{ExternalOrderID: "disabled-bnb", PriceUSD: "10"}, auth); !errors.Is(err, orderstore.ErrPaymentNotReady) {
		t.Fatal("paused BNB wallet created a new invoice", err)
	}
	if replay, created, err := issuers[1].CreateAuthorized(ctx, paused, intent, auth); err != nil || created || replay.TradeID != invoices[1].TradeID {
		t.Fatal("paused BNB wallet lost an existing invoice", err)
	}

	// The source only reports integral seconds, which must be on or after
	// the two invoice creation times for valid attribution.
	at := invoices[0].CreatedAt
	if invoices[1].CreatedAt.After(at) {
		at = invoices[1].CreatedAt
	}
	paidAt := at.Truncate(time.Second).Add(time.Second)
	timer := time.NewTimer(time.Until(paidAt))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("wait for payable block timestamp", ctx.Err())
	}
	rpc.advance(t, paidAt, invoices...)
	_, _, block := advance()
	if len(block.Events) != 2 {
		t.Fatal("shared read did not cover both wallet receipts")
	}
	consumer := bnbstore.Consumer{DB: db}
	for i, payment := range block.Events {
		for range 2 {
			r, err := consumer.Process(ctx, payment.TxHash)
			if err != nil || r.Disposition != settlement.Booked || r.ProjectID != invoices[i].ProjectID || r.TradeID != invoices[i].TradeID {
				t.Fatal("settle exact native observation in original project, with replay", r, err)
			}
		}
	}
	var ok bool
	if db.QueryRowContext(ctx, `SELECT count(*)=2 AND count(DISTINCT p.project_id)=2
 FROM huetix_m0.payment_effects p JOIN huetix_m0.callback_outbox b USING(event_id,project_id,trade_id)
 JOIN huetix_m0.orders o USING(project_id,trade_id) WHERE o.method='bsc.bnb' AND o.status='paid'`).Scan(&ok) != nil || !ok {
		t.Fatal("missing scoped payment effects and frozen callbacks")
	}
}
