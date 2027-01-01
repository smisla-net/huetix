package coresources

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

func TestCoreSourcePostgres(t *testing.T) {
	if os.Getenv("HUETIX_CORE_PG_TEST") != "loopback-disposable" {
		t.Skip("requires a disposable loopback-only container")
	}
	n, err := net.Interfaces()
	if err != nil || len(n) != 1 || n[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("test needs an isolated loopback-only network")
	}
	ctx := t.Context()
	db, err := sql.Open("pgx", "postgres://postgres@127.0.0.1/core_source_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `CREATE SCHEMA huetix_coss;
 CREATE TABLE huetix_coss.preferences(
  scope text NOT NULL, section text NOT NULL, revision bigint NOT NULL CHECK(revision>0),
  settings jsonb NOT NULL, sealed bytea, changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY(scope,section));
 CREATE SCHEMA huetix_utxo;
 CREATE TABLE huetix_utxo.chains(network text primary key);
 INSERT INTO huetix_utxo.chains VALUES('bitcoin:main'),('litecoin:main');
 CREATE TABLE huetix_utxo.cursor(network text primary key,height bigint NOT NULL, checked_at timestamptz, incident boolean NOT NULL DEFAULT false);
 INSERT INTO huetix_utxo.cursor VALUES('litecoin:main',3021510,clock_timestamp(),false),('bitcoin:main',925834,clock_timestamp(),false);
 CREATE TABLE huetix_utxo.callback_outbox(event_id text PRIMARY KEY,network text);
 CREATE TABLE huetix_utxo.callback_delivery(event_id text PRIMARY KEY,state text,delivered_at timestamptz);
 INSERT INTO huetix_utxo.callback_outbox VALUES('historical','litecoin:main');
 INSERT INTO huetix_utxo.callback_delivery VALUES('historical','delivered',clock_timestamp());
 GRANT USAGE ON SCHEMA huetix_utxo,huetix_coss TO huetix_runtime;
 GRANT SELECT, INSERT, UPDATE ON huetix_coss.preferences TO huetix_runtime;
 GRANT SELECT ON huetix_utxo.chains,huetix_utxo.cursor,huetix_utxo.callback_outbox,huetix_utxo.callback_delivery TO huetix_runtime;
 GRANT UPDATE(checked_at) ON huetix_utxo.cursor TO huetix_runtime;`)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := sql.Open("pgx", "postgres://huetix_runtime@127.0.0.1/core_source_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	store, err := New(runtime, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	source := store.Source("litecoin")
	public, done, err := source.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if public.(recordPosition).Source != source.Source {
		t.Fatal("legacy public source was replaced without a write")
	}
	done(nil)
	allow := func(want bool) {
		tx, err := runtime.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		got, err := source.IssuanceEnabled(ctx, tx)
		if err != nil || got != want {
			t.Fatalf("new issuance mismatch %v %v", got, err)
		}
	}
	allow(true)
	no := false
	yes := true
	initialRev := int64(0)
	change := Change{Revision: &initialRev, Primary: &Endpoint{URL: "https://primary.gateway.org/rpc", Username: "scan", Password: "a-only-synthetic-test-secret"},
		Reserve: &Endpoint{URL: "https://backup.gateway.org/rpc"}, Backup: &yes, Issuance: &no}
	save, release, err := store.Prepare(ctx, "litecoin", change)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := runtime.BeginTx(ctx, nil)
	if err != nil {
		release()
		t.Fatal(err)
	}
	if err := save(tx); err != nil {
		tx.Rollback()
		release()
		t.Fatal(err)
	}
	err = tx.Commit()
	release()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.Prepare(ctx, "litecoin", change); !errors.Is(err, networksettings.ErrConflict) {
		t.Fatal("stale revision accepted")
	}
	allow(false)
	if allowed, err := source.OfferIssuanceEnabled(ctx); err != nil || allowed {
		t.Fatal("public choices retained paused Litecoin")
	}
	row, err := store.Read(ctx, "litecoin")
	if err != nil || row.Revision != 1 || !row.BackupEnabled || !row.ReserveConfigured || !row.PrimaryConfigured ||
		row.IssuanceEnabled || row.State != "pending" || row.CheckedAt != nil || row.Active != "" || row.Webhooks != "working" {
		t.Fatalf("unexpected state %v %v", row, err)
	}
	got, meta, rev, err := store.load(ctx, "litecoin")
	if err != nil || rev != 1 || meta.Issuance || got.Primary.Password != change.Primary.Password || got.Reserve.URL != change.Reserve.URL {
		t.Fatal("sealed roundtrip failed")
	}
	var blob []byte
	resource, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if db.QueryRowContext(ctx, `SELECT sealed FROM huetix_coss.preferences WHERE scope=$1 AND section='litecoin'`, scope).Scan(&blob) != nil ||
		strings.Contains(string(blob), change.Primary.Password) || strings.Contains(string(resource), change.Primary.Password) ||
		strings.Contains(string(resource), ".gateway.org") {
		t.Fatal("credential was exposed")
	}
	// The prior cursor health and old callback state belong to different concerns.
	var btcFresh bool
	if db.QueryRowContext(ctx, `SELECT checked_at IS NOT NULL FROM huetix_utxo.cursor WHERE network='bitcoin:main'`).Scan(&btcFresh) != nil || !btcFresh {
		t.Fatal("unrelated cursor was invalidated")
	}
	// The synthetic pair runs the same attempt selection as the real Core pair.
	backup := &fakeCore{position: btcsource.Position{Network: "litecoin:main", TipHeight: 3021510, HeaderHeight: 3021510, TipHash: "tip"}}
	source.Source = backup
	source.active = &openSources{providerID: got.providerID(), primary: &fakeCore{err: btcsource.ErrUnavailable}, reserve: backup}
	assertAttempt := func(x context.Context, want string, expected error) {
		selected, finish, err := source.Acquire(x)
		if err != nil {
			t.Fatal(err)
		}
		pinned := selected.(recordPosition)
		if pinned.reading.role != want {
			finish(utxo.ErrChain)
			t.Fatalf("expected %s, got %s", want, pinned.reading.role)
		}
		_, err = selected.Position(x)
		finish(expected)
		if !errors.Is(err, expected) && !(expected == utxo.ErrChain && errors.Is(err, btcsource.ErrUnavailable)) {
			t.Fatal(err)
		}
	}
	assertAttempt(ctx, "primary", utxo.ErrChain)
	assertAttempt(ctx, "reserve", nil)
	assertAttempt(ctx, "reserve", nil)
	var checked time.Time
	if err := db.QueryRowContext(ctx, `UPDATE huetix_utxo.cursor SET checked_at=clock_timestamp()
  WHERE network='litecoin:main' RETURNING checked_at`).Scan(&checked); err != nil {
		t.Fatal(err)
	}
	update := func(in Change) {
		t.Helper()
		save, resume, err := store.Prepare(ctx, "litecoin", in)
		if err != nil {
			t.Fatal(err)
		}
		defer resume()
		tx, err := runtime.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = save(tx); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	firstRevision := int64(1)
	update(Change{Revision: &firstRevision, Backup: &yes, Issuance: &yes})
	allow(true)
	issued, err := store.Read(ctx, "litecoin")
	if err != nil || !issued.IssuanceEnabled || issued.Revision != 2 || issued.CheckedAt == nil ||
		!issued.CheckedAt.Equal(checked) || issued.State != "ready" || issued.Active != "reserve" {
		t.Fatal("issuance-only write invalidated an established source observation")
	}
	assertAttempt(ctx, "reserve", nil)
	secondRevision := int64(2)
	update(Change{Revision: &secondRevision, Backup: &yes, Issuance: &no,
		Primary: &Endpoint{URL: change.Primary.URL, Username: change.Primary.Username, Password: "rotated"}})
	allow(false)
	rotated, err := store.Read(ctx, "litecoin")
	if err != nil || rotated.Revision != 3 || rotated.State != "pending" || rotated.Active != "" || rotated.CheckedAt != nil {
		t.Fatal("credentials changed without invalidating the existing observation")
	}
	other, err := New(runtime, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	_, _, actualRev, err := other.load(ctx, "litecoin")
	if err != nil || actualRev != 3 {
		t.Fatal("the second scanner cannot reload settings")
	}
}
