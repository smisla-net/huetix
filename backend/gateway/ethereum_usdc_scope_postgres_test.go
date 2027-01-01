package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

type ethereumScopeFixture struct {
	now          int64
	finalized    int64
	malformed    bool
	observations []ethsource.Event
	beforeHeads  func()
}

func (f *ethereumScopeFixture) VerifyToken(context.Context, string) error { return nil }
func (f *ethereumScopeFixture) Heads(context.Context) (ethsource.Heads, error) {
	if f.beforeHeads != nil {
		f.beforeHeads()
	}
	h, _ := f.Header(context.Background(), f.finalized)
	return ethsource.Heads{Latest: ethsource.Header{Height: f.finalized + 50, Hash: ethScopeHash(f.finalized + 50), Time: f.now}, Finalized: h}, nil
}
func (f *ethereumScopeFixture) Header(_ context.Context, height int64) (ethsource.Header, error) {
	return ethsource.Header{Height: height, Hash: ethScopeHash(height), Time: f.now - 500 + height}, nil
}
func (f *ethereumScopeFixture) Scan(context.Context, ethsource.Header, int64, int64, []ethsource.Scope) ([]ethsource.Event, error) {
	if f.malformed {
		return nil, ethsource.ErrEvidence
	}
	return f.observations, nil
}
func ethScopeHash(v int64) string { return fmt.Sprintf("0x%064x", v) }

func TestEthereumScopedContradictionsPG(t *testing.T)        { testScopedEthereumEvidencePG(t, true) }
func TestEthereumSchema14ReadinessGenerationPG(t *testing.T) { testScopedEthereumEvidencePG(t, false) }
func testScopedEthereumEvidencePG(t *testing.T, useUSDC bool) {
	t.Helper()
	method := ethrail.USDT
	if useUSDC {
		method = ethrail.USDC
	}
	ctx, m, db := ethereumFixturePG(t)
	if e := database.Migrate(ctx, m, "eth_fixture_runtime", EthereumUSDCRuntimeMigrations(true, true, true, true, useUSDC)); e != nil {
		t.Fatal(e)
	}
	ex := func(q string, a ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, a...); e != nil {
			t.Fatal(e)
		}
	}
	scopes := []ethScope{{method, "0x" + strings.Repeat("a", 40)}, {method, "0x" + strings.Repeat("b", 40)}}
	now := time.Now().UTC()
	src := &ethereumScopeFixture{now: now.Unix(), finalized: 157}
	rt := &ethRuntime{db: db, source: src, cfg: EthereumRuntimeConfig{Schema: true, USDC: useUSDC, USDCIssuance: useUSDC, USDTIssuance: !useUSDC}, epoch: "scope-fixture", span: 128}
	for i, s := range scopes {
		project := "prj_" + strings.Repeat(string(rune('a'+i)), 32)
		ex("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','fixture')", project)
		ex("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,'https://receiver.test/hook','fixture-eth-merchant-secret')", project)
		ex("UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1", project)
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		e = rt.setProjectEthereum(ctx, tx, project, s.recipient, true)
		if e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
		if e = tx.Commit(); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := rt.scanOnce(ctx); e != nil {
		t.Fatal("initial qualification", e)
	}
	// Establish genuine saved coverage at A=160 and B=157. They would be
	// separate cohorts on a populated stand; drive only A's stock scanner
	// here so both watches can keep their original start and valid stamps.
	src.finalized = 160
	heads, err := src.Heads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := src.Header(ctx, 157)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.scanRange(ctx, ethCohort{height: 157, hash: anchor.Hash, scopes: scopes[:1]}, heads, anchor); err != nil {
		t.Fatal("prepare A's advanced watch", err)
	}
	ex("UPDATE huetix_m0.eth_scan_watch SET attempted_at=clock_timestamp() WHERE method=$1 AND recipient_hex=$2", method, scopes[0].recipient)
	ready, e := rt.ready(ctx, db, method, scopes[0].recipient, time.Now())
	if e != nil || !ready {
		t.Fatal("expected warm A token readiness", ready, e)
	}
	initialEpoch := rt.tokenEpoch(method)
	// B is the oldest due watch. A selection-only regression check would
	// miss A and leave its still-fresh eligibility in place.
	src.finalized = 159
	if more, e := rt.scanOnce(ctx); e != nil || more {
		t.Fatal("B can safely catch up to the available finalized pin", more, e)
	}
	for i, s := range scopes {
		ok, e := rt.ready(ctx, db, s.method, s.recipient, time.Now())
		if e != nil || ok {
			t.Fatal("token issuance survived regressed shared finality", ok, e)
		}
		wantCursor, wantEpoch := int64(160), initialEpoch
		if i == 1 {
			wantCursor, wantEpoch = 159, ""
		}
		var cursor int64
		var held bool
		var epoch string
		if e = db.QueryRowContext(ctx, `SELECT cursor_height,held,checked_epoch FROM huetix_m0.eth_scan_watch WHERE (method,recipient_hex)=($1,$2)`, s.method, s.recipient).Scan(&cursor, &held, &epoch); e != nil || held || cursor != wantCursor || epoch != wantEpoch {
			t.Fatal("wrong saved token coverage during regression", i, cursor, held, e)
		}
	}
	if more, e := rt.scanOnce(ctx); more || !errors.Is(e, ethsource.ErrUnavailable) {
		t.Fatal("no eligible catch-up below the regressed pin", more, e)
	}
	src.finalized = 160
	for recoveredThrough := range scopes {
		if _, e := rt.scanOnce(ctx); e != nil {
			t.Fatal("fresh finalized recovery", e)
		}
		if epoch := rt.tokenEpoch(method); epoch == "" || epoch == initialEpoch {
			t.Fatal("recovery must use a fresh readiness generation")
		}
		for i, s := range scopes {
			ok, e := rt.ready(ctx, db, s.method, s.recipient, time.Now())
			if e != nil || ok != (i <= recoveredThrough) {
				t.Fatal("wrong watch reopened after finalized recovery", i, ok, e)
			}
		}
	}
	src.finalized = 161
	src.malformed = true
	if _, e = rt.scanOnce(ctx); !errors.Is(e, ethsource.ErrEvidence) {
		t.Fatal("malformed singleton", e)
	}
	ready, e = rt.ready(ctx, db, method, scopes[0].recipient, time.Now())
	if e != nil || ready {
		t.Fatal("stale USDC issuance survived malformed singleton", ready, e)
	}
	var height int64
	var held bool
	if e = db.QueryRowContext(ctx, `SELECT cursor_height,held FROM huetix_m0.eth_scan_watch WHERE (method,recipient_hex)=($1,$2)`, method, scopes[0].recipient).Scan(&height, &held); e != nil || held || height != 160 {
		t.Fatal("ordinary malformed input must not change watch", height, held, e)
	}

	// Recover the metadata and deliberately choose only one old cohort.
	// Both stored verification times remain fresh; the stale generation must
	// still be unusable before this pass and on the unrescanned A afterwards.
	ex("UPDATE huetix_m0.eth_scan_watch SET cursor_height=161,cursor_hash=$1,finalized_height=161,attempted_at=clock_timestamp() WHERE method=$2 AND recipient_hex=$3", ethScopeHash(161), method, scopes[0].recipient)
	delete(rt.retry, method)
	src.malformed = false
	src.beforeHeads = func() {
		for _, s := range scopes {
			ok, e := rt.ready(ctx, db, s.method, s.recipient, time.Now())
			if e != nil || ok {
				t.Fatalf("metadata alone opened an old watch: %v, %v", ok, e)
			}
		}
	}
	if _, e = rt.scanOnce(ctx); e != nil {
		t.Fatal("recovery pass", e)
	}
	src.beforeHeads = nil
	for i, s := range scopes {
		ok, e := rt.ready(ctx, db, s.method, s.recipient, time.Now())
		if e != nil || ok != (i == 1) {
			t.Fatalf("restamped wrong cohort %d: %v %v", i, ok, e)
		}
	}
	if !useUSDC {
		return
	}
	// Establish the next synthetic replay range, independently of recovery.
	ex("UPDATE huetix_m0.eth_scan_watch SET cursor_height=160,cursor_hash=$1 WHERE method=$2 AND recipient_hex=$3", ethScopeHash(160), ethrail.USDC, scopes[1].recipient)

	// In a grouped scan the existing identity comes from an earlier, already
	// advanced USDC watch. The same receipt ordinal cannot point to B now.
	// A healthy USDT watch shares only B's current cursor and must remain usable.
	ex("UPDATE huetix_m0.eth_scan_watch SET cursor_height=165,cursor_hash=$1,attempted_at=clock_timestamp() WHERE method=$2 AND recipient_hex=$3", ethScopeHash(165), ethrail.USDC, scopes[0].recipient)
	ex("INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash) VALUES($1,$2,160,160,$3)", ethrail.USDT, scopes[0].recipient, ethScopeHash(160))
	txID, sender := ethScopeHash(721), "0x"+strings.Repeat("c", 40)
	ex(`INSERT INTO huetix_m0.eth_inbox(network,tx_id,event_kind,event_index,method,contract,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,log_index)
  VALUES('ethereum-mainnet',$1,'erc20_log',1,$2,$3,$4,$5,100000,159,$6,$7,1,10)`, txID, ethrail.USDC, ethrail.USDCContract, sender, scopes[0].recipient, now.Unix()-341, ethScopeHash(159))
	delete(rt.retry, ethrail.USDC)
	src.malformed = false
	src.observations = []ethsource.Event{{TxHash: txID, BlockHash: ethScopeHash(161), Contract: ethrail.USDCContract, From: sender, To: scopes[1].recipient, Raw: "100000", Height: 161, Time: now.Unix() - 339, TxIndex: 1, LogIndex: 10, Ordinal: 1}}
	worked, e := rt.scanOnce(ctx)
	if e != nil || !worked {
		t.Fatal("expected localized hold to count as progress", worked, e)
	}
	for _, want := range []struct {
		scope  ethScope
		height int64
		held   bool
	}{{scopes[0], 165, true}, {scopes[1], 160, true}, {ethScope{ethrail.USDT, scopes[0].recipient}, 160, false}} {
		if e = db.QueryRowContext(ctx, `SELECT cursor_height,held FROM huetix_m0.eth_scan_watch WHERE (method,recipient_hex)=($1,$2)`, want.scope.method, want.scope.recipient).Scan(&height, &held); e != nil || held != want.held || height != want.height {
			t.Fatal("wrong watch held/advanced", want, height, held, e)
		}
	}
	var count int
	if e = db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.eth_inbox`).Scan(&count); e != nil || count != 1 {
		t.Fatal("immutable row replaced or duplicated", count, e)
	}
	src.observations = nil
	if _, e = rt.scanOnce(ctx); e != nil {
		t.Fatal("unaffected USDT may advance", e)
	}
	if e = db.QueryRowContext(ctx, `SELECT cursor_height,held FROM huetix_m0.eth_scan_watch WHERE method=$1`, ethrail.USDT).Scan(&height, &held); e != nil || held || height != 161 {
		t.Fatal("unaffected USDT failed to advance", height, held, e)
	}
}
