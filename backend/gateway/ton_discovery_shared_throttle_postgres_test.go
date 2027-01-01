package gateway_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
)

const discoveryHold = 7 * time.Second

// Only the third Boundary call (discovery: after a native seed Step and
// Run's successful native Step) is rejected. Subsequent uninitialized
// native account evidence can refresh the prior exact zero cursor.
type tonDiscoveryThrottleSource struct {
	boundaryStatus                               int
	boundaryCalls, resolveCalls, unexpectedCalls atomic.Int64
	fault, after                                 chan time.Time
}

func (s *tonDiscoveryThrottleSource) Boundary(context.Context) (tonsource.Boundary, error) {
	n := s.boundaryCalls.Add(1)
	now := time.Now()
	if n == 3 && s.boundaryStatus != 0 {
		s.fault <- now
		return tonsource.Boundary{}, &tonsource.HTTPError{Status: s.boundaryStatus, RetryAfter: discoveryHold, HasRetryAfter: true}
	}
	if n == 4 {
		s.after <- now
	}
	return tonsource.Boundary{MCSeqno: uint32(n), Time: now, Profile: tonsource.ProfileFinalized}, nil
}
func (*tonDiscoveryThrottleSource) Head(context.Context, tonsource.Address, tonsource.Boundary) (tonsource.Transaction, bool, error) {
	return tonsource.Transaction{}, false, nil
}
func (s *tonDiscoveryThrottleSource) Page(context.Context, tonsource.Address, tonsource.Boundary, tonsource.Cursor, tonsource.Cursor) (tonsource.Page, error) {
	s.unexpectedCalls.Add(1)
	return tonsource.Page{}, tonsource.ErrHistoryGap
}
func (s *tonDiscoveryThrottleSource) Exact(context.Context, tonsource.Address, tonsource.Boundary, tonsource.Cursor) (tonsource.Transaction, error) {
	s.unexpectedCalls.Add(1)
	return tonsource.Transaction{}, tonsource.ErrHistoryGap
}
func (*tonDiscoveryThrottleSource) VerifyUninitialized(context.Context, tonsource.Address, tonsource.Boundary) (bool, error) {
	return true, nil
}
func (s *tonDiscoveryThrottleSource) ResolveUSDTWallet(context.Context, tonsource.Address, tonsource.Boundary) (tonsource.JettonBinding, error) {
	n := s.resolveCalls.Add(1)
	if s.boundaryStatus == 0 && n == 1 {
		s.fault <- time.Now()
		return tonsource.JettonBinding{}, &tonsource.HTTPError{Status: 429, RetryAfter: discoveryHold, HasRetryAfter: true}
	}
	return tonsource.JettonBinding{}, tonsource.ErrUnavailable
}
func (s *tonDiscoveryThrottleSource) VerifyUSDTWallet(context.Context, tonsource.JettonBinding, tonsource.Boundary) (tonsource.JettonWalletProof, error) {
	s.unexpectedCalls.Add(1)
	return tonsource.JettonWalletProof{}, tonsource.ErrUnavailable
}

func TestTONDiscoverySharedBoundaryThrottleOnDisposablePostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_TON_DISCOVERY_SOCKET")
	if socket == "" {
		t.Skip("requires explicitly marked disposable PostgreSQL 18.6 Unix socket")
	}
	clean, e := filepath.EvalSymlinks(socket)
	if e != nil || clean != socket || !filepath.IsAbs(socket) || filepath.Base(socket) != "socket" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(socket)), ".huetix-ton-discovery-") || strings.ContainsAny(socket, " \\':=\r\n\t") {
		t.Fatal("refusing non-disposable TON discovery database socket")
	}
	for _, tc := range []struct {
		name   string
		status int
	}{{"429", 429}, {"503", 503}, {"getter", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithTimeout(t.Context(), 18*time.Second)
			defer stop()
			dbname := "huetix_ton_discovery_" + tc.name
			role := "ton_discovery_runtime"
			open := func(user string) *sql.DB {
				t.Helper()
				db, e := database.Open(ctx, fmt.Sprintf("host=%s dbname=%s user=%s sslmode=disable", socket, dbname, user))
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { _ = db.Close() })
				var marked bool
				e = db.QueryRowContext(ctx, "SELECT current_user=$1 AND current_database()=$2 AND inet_server_addr() IS NULL AND current_setting('server_version_num')='180006' AND to_regnamespace('huetix_m0') IS NULL AND shobj_description(oid,'pg_database')='huetix-ton-discovery-network-none-v1' FROM pg_database WHERE datname=current_database()", user, dbname).Scan(&marked)
				if e != nil || !marked {
					t.Fatalf("unmarked or nonvirgin discovery fixture: %v", e)
				}
				return db
			}
			mg, db := open("ton_discovery_migrate"), open(role)
			migrations := gateway.Migrations()
			if e := database.Migrate(ctx, mg, role, migrations); e != nil {
				t.Fatal(e)
			}
			if e := database.CheckRuntime(ctx, db, migrations); e != nil {
				t.Fatal(e)
			}
			exec := func(stmt string, args ...any) {
				t.Helper()
				if _, e := db.ExecContext(ctx, stmt, args...); e != nil {
					t.Fatal(e)
				}
			}
			active := "prj_" + strings.Repeat("a", 32)
			old := "prj_" + strings.Repeat("b", 32)
			owner := "0:" + strings.Repeat("a", 64)
			addr, e := tonsource.ParseAddress(owner)
			if e != nil {
				t.Fatal(e)
			}
			exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture-owner','TON'),($2,'fixture-owner','BSC')", active, old)
			exec("INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)", owner, active, addr.Friendly(true))
			exec("UPDATE huetix_m0.projects SET current_ton_owner_raw=$1 WHERE id=$2", owner, active)
			// Preserve one actual frozen signed payload at a different project,
			// not an empty-outbox count. No delivery or settlement worker is launched.
			bscAddr := "0x" + strings.Repeat("b", 40)
			bscTx := "0x" + strings.Repeat("3", 64)
			bscBlock := "0x" + strings.Repeat("4", 64)
			const dest = "https://merchant.example.invalid/receiver"
			const secret = "ton-discovery-fixture-only-key"
			start := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			exec("INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,1)", bscAddr, old)
			exec("INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,2,$2,true)", bscAddr, bscBlock)
			exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)", old, dest, secret)
			exec("INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,price_usd,rate_usd_per_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status) VALUES('fixture-old-paid',$1,'fixture-old-paid',56,$2,$3,1010000000000000000,1,1,1.01,'legacy-half-up18','fixture',$4,'https://pay.example.invalid/fixture',1,1,$4,$4::timestamptz+interval '1200 seconds','paid')", old, orderstore.TokenContract, bscAddr, start)
			exec("INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,state) VALUES(56,$1,0,$2,'[]','fixture',$3,$4,1010000000000000000,$5,2,$6,0,0,'settled')", bscTx, orderstore.TokenContract, "0x"+strings.Repeat("f", 40), bscAddr, bscBlock, start.Unix()+1)
			exec("INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id) VALUES('fixture-old-event',56,$1,0,$2,'fixture-old-paid')", bscTx, old)
			identity := delivery.Snapshot{ProjectID: old, TradeID: "fixture-old-paid", OrderID: "fixture-old-paid", Destination: dest, KeyRef: "project-callback", KeyVersion: "1", USD: "1", USDT: "1.01", Recipient: bscAddr}
			frozen, e := delivery.Freeze(identity, bscTx, delivery.SigningKey{ProjectID: old, Ref: "project-callback", Version: "1", Secret: []byte(secret)})
			if e != nil {
				t.Fatal(e)
			}
			exec("INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body) VALUES('fixture-old-event',$1,'fixture-old-paid',$2,'project-callback','1',$3)", old, dest, frozen.Body)
			exec("INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id) VALUES(56,$1,0,'booked',$2,'fixture-old-paid','fixture-old-event')", bscTx, old)
			exec("INSERT INTO huetix_m0.callback_delivery(event_id,state,attempts,due_at) VALUES('fixture-old-event','pending',0,'2099-01-01T00:00:00Z')")
			snapshot := func() (time.Time, string) {
				t.Helper()
				var checked time.Time
				var evidence string
				err := db.QueryRowContext(ctx, "SELECT w.checked_at,jsonb_build_object('watch',to_jsonb(w)-'checked_at'-'mc_seqno','bsc_cursors',(SELECT jsonb_agg(to_jsonb(x) ORDER BY recipient) FROM huetix_m0.scan_cursors x),'orders',(SELECT jsonb_agg(to_jsonb(x) ORDER BY trade_id) FROM huetix_m0.orders x),'effect',(SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.payment_effects x),'outbox',(SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.callback_outbox x),'delivery',(SELECT jsonb_agg(to_jsonb(x) ORDER BY event_id) FROM huetix_m0.callback_delivery x),'bindings',(SELECT count(*) FROM huetix_m0.ton_usdt_bindings),'inbox',(SELECT count(*) FROM huetix_m0.ton_inbox),'backfill',(SELECT count(*) FROM huetix_m0.ton_backfill),'held',(SELECT count(*) FROM huetix_m0.ton_incidents))::text FROM huetix_m0.ton_watch w WHERE w.network='ton-mainnet' AND w.account_raw=$1", owner).Scan(&checked, &evidence)
				if err != nil {
					t.Fatal(err)
				}
				return checked, evidence
			}

			src := &tonDiscoveryThrottleSource{boundaryStatus: tc.status, fault: make(chan time.Time, 1), after: make(chan time.Time, 1)}
			scan, e := tonworker.New(db, src)
			if e != nil {
				t.Fatal(e)
			}
			if e = scan.EnableUSDTDiscovery(); e != nil {
				t.Fatal(e)
			}
			if advance, e := scan.Step(ctx); e != nil || !advance || !scan.Ready(owner) {
				t.Fatalf("stock native seed: %t %v ready=%t", advance, e, scan.Ready(owner))
			}
			_, initialEvidence := snapshot()
			running, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); scan.Run(running) }()
			defer func() { cancel(); <-done }()
			var failedAt time.Time
			select {
			case failedAt = <-src.fault:
			case <-ctx.Done():
				t.Fatal("no discovery fault on the third boundary")
			}
			checkedBefore, before := snapshot()
			if before != initialEvidence || src.boundaryCalls.Load() != 3 {
				t.Fatal("stock native pre-discovery observation changed cursor/financial history or unexpected call order")
			}
			if tc.status == 0 {
				// The same primary serves an ordinary financial getter for a
				// saved binding. Make that watch the next round-robin candidate
				// only after the unbound owner's discovery observed the 429.
				wallet := "0:" + strings.Repeat("c", 64)
				master, err := tonsource.ParseAddress(tonsource.USDTMaster)
				if err != nil {
					t.Fatal(err)
				}
				root := [32]byte{1}
				exec(`INSERT INTO huetix_m0.ton_usdt_bindings(network,owner_raw,wallet_raw,master_raw,lookup_mc_seqno,lookup_root,source_profile)
 VALUES('ton-mainnet',$1,$2,$3,1,$4,$5)`, owner, wallet, master.Raw(), root[:], tonsource.ProfileFinalized)
				_, withBinding := snapshot()
				if advanced, e := scan.Step(ctx); e != nil || advanced || !scan.Ready(owner) || src.boundaryCalls.Load() != 4 ||
					src.resolveCalls.Load() != 1 || src.unexpectedCalls.Load() != 0 {
					t.Fatalf("discovery getter cooldown did not suppress financial USDT and leave GRAM ready: advanced=%t err=%v getters=%d",
						advanced, e, src.resolveCalls.Load())
				}
				after, evidence := snapshot()
				if !after.After(checkedBefore) || evidence != withBinding {
					t.Fatal("getter-only cooldown touched saved cursor/outbox or failed to refresh healthy native watch")
				}
				t.Log("discovery getter 429 suppressed the due financial USDT getter; the native watch refreshed and saved cursor/outbox were unchanged")
				return
			}
			// The stock progress-free Run normally sleeps 5s after a Step. A
			// longer provider Retry-After must rule out its usual autonomous turn
			// and a separately attempted Step. Use the receipt's wall timestamp,
			// no mutation of private retry state and no substitute scheduler.
			noStart := time.NewTimer(time.Until(failedAt.Add(5500 * time.Millisecond)))
			defer noStart.Stop()
			select {
			case escaped := <-src.after:
				t.Fatalf("shared discovery %d: provider Boundary started at %s during Retry-After %s; Ready=%t", tc.status, escaped.Sub(failedAt), discoveryHold, scan.Ready(owner))
			case <-noStart.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			last, evidence := snapshot()
			if e := func() error { _, e := scan.Step(ctx); return e }(); !errors.Is(e, tonsource.ErrUnavailable) || src.boundaryCalls.Load() != 3 || src.resolveCalls.Load() != 0 || scan.Ready(owner) {
				t.Fatalf("shared discovery hold allowed observation/getter or stale Ready: err=%v calls=%d getter=%d ready=%t", e, src.boundaryCalls.Load(), src.resolveCalls.Load(), scan.Ready(owner))
			}
			if !last.Equal(checkedBefore) || evidence != before {
				t.Fatal("shared throttle advanced cursor/outbox or created a binding")
			}
			var resumedAt time.Time
			select {
			case resumedAt = <-src.after:
			case <-ctx.Done():
				t.Fatal("no stock fresh retry after shared discovery throttle")
			}
			if resumedAt.Before(failedAt.Add(discoveryHold)) {
				t.Fatal("Retry-After floor shortened")
			}
			refresh := time.NewTicker(10 * time.Millisecond)
			defer refresh.Stop()
			for !scan.Ready(owner) {
				select {
				case <-refresh.C:
				case <-ctx.Done():
					t.Fatal("fresh exact native account proof did not restore Ready")
				}
			}
			recovered, after := snapshot()
			if !recovered.After(checkedBefore) || after != before || src.unexpectedCalls.Load() != 0 {
				t.Fatal("recovery did not refresh exactly or rewrote saved cursor/outbox")
			}
			t.Logf("shared discovery %d: zero starts before %.3fs fresh retry, Ready revoked then restored; exact watch cursor and signed pending outbox unchanged", tc.status, resumedAt.Sub(failedAt).Seconds())
		})
	}
}
