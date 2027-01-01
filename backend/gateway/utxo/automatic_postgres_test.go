//go:build linux

package utxo

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/utxoquote"
)

// The fixture runs instead of the gateway in CI after the real Chrome writes.
// It has no provider traffic, payment effects, external wallet or callback.
func TestWorkspaceAutomaticPostgres(t *testing.T) {
	if os.Getenv("HUETIX_TEST_FRESH_WORKSPACE") != "isolated-fixture" {
		t.Skip("needs the disposable Workspace stack")
	}
	password := os.Getenv("DB_ROLE_PASSWORD")
	if !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(password) || os.Getenv("HUETIX_M0_OWNER_ORIGIN") != "https://owner.gateway.test" {
		t.Fatal("wrong test profile")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", "postgresql://huetix_runtime:"+password+"@db:5432/huetix?sslmode=verify-full&sslrootcert=/run/huetix-pg/ca.pem")
	if err != nil {
		t.Fatal("opening disposable PostgreSQL")
	}
	defer db.Close()
	if CheckAutomatic(ctx, db) != nil {
		t.Fatal("automatic setup missing")
	}
	var project string
	if db.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE owner_username='fixture-owner' AND name='CI Shop'
 AND (SELECT count(*) FROM huetix_m0.projects)=2
 AND EXISTS (
   SELECT FROM huetix_m0.projects d JOIN huetix_m0.paylinks l ON (l.project_id,l.owner_username)=(d.id,d.owner_username)
   WHERE d.owner_username='huetix:direct:fixture-owner' AND d.name='Huetix Direct'
    AND d.current_address='0x'||repeat('66',20) AND d.current_eth_recipient=d.current_address
    AND l.routes=jsonb_build_object('usdt.bep20',d.id,'usdt.erc20',d.id)
    AND l.fixed_amount='10.00' AND l.selected_method IS NULL AND l.trade_id IS NULL
    AND NOT EXISTS (SELECT FROM huetix_m0.merchant_credentials k WHERE k.project_id=d.id)
 )
 AND NOT EXISTS(SELECT FROM huetix_utxo.cursor)
 AND NOT EXISTS(SELECT FROM huetix_utxo.invoices) AND NOT EXISTS(SELECT FROM huetix_m0.orders)`).Scan(&project) != nil {
		t.Fatal("expected one fresh shop and one isolated direct link sharing the BSC and Ethereum recipient")
	}
	t.Run("shared BSC settings", func(t *testing.T) { checkWorkspaceBSC(t, ctx, db, project) })
	auth := func(ctx context.Context, tx *sql.Tx, id string) error {
		var ok bool
		if tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.projects WHERE id=$1 AND owner_username='fixture-owner')`, id).Scan(&ok) != nil || !ok || id != project {
			return ErrInvalid
		}
		return nil
	}
	for _, tc := range []struct {
		coin, rate, provider string
		atoms                int64
		reader               Source
	}{{"bitcoin", "50000", utxoquote.CoinbaseBTCSourceVersion, 20000, btcsource.NewPublicBitcoin()},
		{"litecoin", "100", utxoquote.KrakenLTCSourceVersion, 10000000, ltcsource.NewPublicLitecoinRPCNode()}} {
		t.Run(tc.coin, func(t *testing.T) {
			network := tc.coin + ":main"
			dir := "/run/huetix-" + tc.coin + "/receipts"
			r, err := OpenAutomatic(ctx, db, network, tc.reader, dir)
			if err != nil || !r.issue {
				t.Fatal("independent reservation directory unavailable")
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO huetix_utxo.cursor(network,height,hash,checked_at)
     VALUES($1,120,repeat('a',64),clock_timestamp())`, network); err != nil {
				t.Fatal("test cursor")
			}
			intent := orderstore.Intent{ExternalOrderID: "test-" + tc.coin, PriceUSD: "10.00"}
			if _, _, err := r.Create(ctx, project, intent, auth); !errors.Is(err, orderstore.ErrPaymentNotReady) {
				t.Fatal("issued without a price")
			}
			q := utxoquote.Quote{Method: r.Method(), RateUSDPerAsset: tc.rate, SourceVersion: tc.provider, ObservedAt: time.Now().Add(-time.Second).UTC().Truncate(time.Microsecond)}
			r.publish(q, time.Now())
			saved, created, err := r.Create(ctx, project, intent, auth)
			if err != nil || !created || saved.Atoms != tc.atoms || saved.Rate != tc.rate || saved.State != "waiting" || !saved.Quoted.Equal(q.ObservedAt) {
				t.Fatalf("snapshot or reservation failure: %v", err)
			}
			q.RateUSDPerAsset = "200"
			q.ObservedAt = q.ObservedAt.Add(500 * time.Millisecond)
			r.publish(q, time.Now())
			replay, created, err := r.Create(ctx, project, intent, auth)
			if err != nil || created || saved.Trade != replay.Trade || saved.Rate != replay.Rate || saved.Atoms != replay.Atoms {
				t.Fatal("retry repriced an existing invoice")
			}
			q.ObservedAt = time.Now().Add(-utxoquote.MaxAge - time.Second)
			r.market.Store(&q)
			intent.ExternalOrderID += "-stale"
			if _, _, err := r.Create(ctx, project, intent, auth); !errors.Is(err, orderstore.ErrPaymentNotReady) {
				t.Fatal("accepted expired quote")
			}
			if _, err := db.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET height=$2 WHERE network=$1`, network, saved.LastHeight); err != nil {
				t.Fatal("advance test window")
			}
			reopened, err := OpenAutomatic(ctx, db, network, tc.reader, dir)
			if err != nil || !reopened.issue {
				t.Fatal("receipt audit failed")
			}
			final, err := reopened.Get(ctx, project, saved.Trade, true)
			if err != nil || final.State != "expired" || final.Atoms != tc.atoms {
				t.Fatal("restart lost the saved block window or invoice amount")
			}
			q.ObservedAt = time.Now().Add(-time.Second).UTC().Truncate(time.Microsecond)
			q.RateUSDPerAsset = tc.rate
			reopened.publish(q, time.Now())
			intent.ExternalOrderID = "second-" + tc.coin
			if _, _, err := reopened.Create(ctx, project, intent, auth); !errors.Is(err, orderstore.ErrPaymentNotReady) {
				t.Fatal("accepted a pre-restart chain check")
			}
			if _, err := db.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET checked_at=clock_timestamp() WHERE network=$1`, network); err != nil {
				t.Fatal("refresh synthetic chain check")
			}
			next, created, err := reopened.Create(ctx, project, intent, auth)
			if err != nil || !created || next.Trade == saved.Trade || next.Atoms != tc.atoms+1 {
				t.Fatal("did not reserve the next distinct amount after restart")
			}
			if _, err := db.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET height=$2 WHERE network=$1`, network, next.LastHeight); err != nil {
				t.Fatal("close second test window")
			}
		})
	}
}
