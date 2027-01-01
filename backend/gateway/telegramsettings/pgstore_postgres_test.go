package telegramsettings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Integration fixtures require an isolated empty database. Owner DSN must
// be its non-superuser owner; runtime DSN must be a separate restricted role.
func TestPostgresProjectSettings(t *testing.T) {
	ownerDSN := os.Getenv("HUETIX_TELEGRAM_SETTINGS_TEST_OWNER_DSN")
	runtimeDSN := os.Getenv("HUETIX_TELEGRAM_SETTINGS_TEST_RUNTIME_DSN")
	if ownerDSN == "" || runtimeDSN == "" {
		t.Skip("disposable PostgreSQL DSNs not provided")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	open := func(dsn string) *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	ownerDB, runtime := open(ownerDSN), open(runtimeDSN)
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Match the verified bindings exposed by notificationcapture.
	exec(ownerDB, `
 CREATE SCHEMA huetix_m0;
 CREATE SCHEMA huetix_notify;
 REVOKE ALL ON SCHEMA huetix_notify FROM PUBLIC;
 CREATE TABLE huetix_m0.projects(id text primary key,owner_username text not null);
 CREATE TABLE huetix_notify.capture_version(singleton boolean primary key CHECK(singleton),checksum text not null,runtime_role name not null);
 CREATE TABLE huetix_notify.project_bindings (
   project_id text NOT NULL,
   event_kind text NOT NULL CHECK(event_kind IN ('invoice.created','payment.confirmed')),
   slot smallint NOT NULL CHECK(slot BETWEEN 1 AND 16),
   destination_id text NOT NULL CHECK(destination_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
   revision bigint NOT NULL CHECK(revision>0),
   PRIMARY KEY(project_id,event_kind,slot),
   UNIQUE(project_id,event_kind,destination_id)
 );
 GRANT USAGE ON SCHEMA huetix_m0,huetix_notify TO hx_tg_settings_runtime;
 GRANT SELECT,UPDATE ON huetix_m0.projects TO hx_tg_settings_runtime;
 GRANT SELECT,INSERT,UPDATE,DELETE ON huetix_notify.project_bindings TO hx_tg_settings_runtime;
 INSERT INTO huetix_notify.capture_version VALUES(true,'fixture','hx_tg_settings_runtime');`)
	exec(ownerDB, `INSERT INTO huetix_m0.projects VALUES ($1,'alice'),($2,'bob')`, a, b)
	if err := InstallPG(ctx, ownerDB, "hx_tg_settings_runtime"); err != nil {
		t.Fatal("install", err)
	}
	if err := InstallPG(ctx, ownerDB, "hx_tg_settings_runtime"); err != nil {
		t.Fatal("reinstall", err)
	}
	if err := InstallPG(ctx, runtime, "hx_tg_settings_runtime"); err == nil {
		t.Fatal("runtime DDL accepted")
	}
	if _, err := LoadOwned(ctx, runtime, a, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatal("foreign read", err)
	}
	off, err := LoadOwned(ctx, runtime, a, "alice")
	if err != nil || off.Revision != 0 || len(off.Routes) != 0 {
		t.Fatal(off, err)
	}
	begin := func() *sql.Tx {
		t.Helper()
		tx, err := runtime.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	write := func(expected int64, next Snapshot, c *SealedCredential) {
		t.Helper()
		tx := begin()
		if err := SaveOwned(ctx, tx, a, "alice", expected, next, c); err != nil {
			t.Fatal("save", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	read := func() Snapshot {
		t.Helper()
		s, e := Load(ctx, runtime, a)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}

	vault, _ := NewVault(bytes.Repeat([]byte{7}, 32))
	token := []byte("1234:synthetic_test_token_not_live")
	bot, cred, err := vault.SealForStore(a, 1, token)
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := vault.SealForStore(b, 1, token)
	if err != nil {
		t.Fatal(err)
	}
	next, err := off.Replace(0, bot, specs(base(t, a)))
	if err != nil {
		t.Fatal(err)
	}
	tx := begin()
	if err = SaveOwned(ctx, tx, a, "bob", 0, next, cred); !errors.Is(err, ErrNotFound) {
		t.Fatal("foreign write", err)
	}
	_ = tx.Rollback()
	tx = begin()
	if err = SaveOwned(ctx, tx, a, "alice", 0, next, foreign); !errors.Is(err, ErrSecret) {
		t.Fatal("foreign ciphertext", err)
	}
	_ = tx.Rollback()
	write(0, next, cred)
	if next = read(); next.Revision != 1 || next.Bot != bot {
		t.Fatal(next)
	}
	var doc string
	if err = runtime.QueryRowContext(ctx, `SELECT document::text FROM huetix_notify.project_settings WHERE project_id=$1`, a).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	view, _ := json.Marshal(next)
	for _, data := range [][]byte{[]byte(doc), view} {
		if bytes.Contains(data, token) {
			t.Fatal("plaintext disclosure")
		}
	}
	sealed, err := LoadProjectCredential(ctx, runtime, a, bot)
	if err != nil || bytes.Contains(sealed, token) {
		t.Fatal("not sealed", err)
	}
	raw, err := vault.Open(a, bot, sealed)
	if err != nil || !bytes.Equal(raw, token) {
		t.Fatal("readback", err)
	}
	clear(raw)
	if _, err = LoadProjectCredential(ctx, runtime, b, bot); !errors.Is(err, ErrSecret) {
		t.Fatal("foreign credential", err)
	}

	active := enable(t, next, "new")
	lock := begin()
	if err = SaveOwned(ctx, lock, a, "alice", next.Revision, active, nil); err != nil {
		t.Fatal(err)
	}
	staleDone := make(chan error, 1)
	go func() {
		tx, e := runtime.BeginTx(ctx, nil)
		if e != nil {
			staleDone <- e
			return
		}
		defer tx.Rollback()
		staleDone <- SaveOwned(ctx, tx, a, "alice", next.Revision, active, nil)
	}()
	if err = lock.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-staleDone; !errors.Is(err, ErrConflict) {
		t.Fatal("stale writer", err)
	}
	var rev1, rev2 int64
	query := `SELECT revision FROM huetix_notify.project_bindings WHERE project_id=$1 AND event_kind=$2 AND destination_id='new'`
	if err = runtime.QueryRowContext(ctx, query, a, InvoiceCreated).Scan(&rev1); err != nil {
		t.Fatal(err)
	}
	both := enable(t, read(), "paid")
	write(active.Revision, both, nil)
	if err = runtime.QueryRowContext(ctx, query, a, InvoiceCreated).Scan(&rev2); err != nil || rev1 != rev2 {
		t.Fatal("sibling revision canceled", rev1, rev2, err)
	}
	rotatedGlobal, err := both.Replace(both.Revision, global, specs(both))
	if err != nil {
		t.Fatal(err)
	}
	tx = begin()
	if err = SaveOwned(ctx, tx, a, "alice", both.Revision, rotatedGlobal, nil); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	if s := read(); s.Revision != both.Revision {
		t.Fatal("rollback left snapshot", s)
	}
	if err = runtime.QueryRowContext(ctx, query, a, InvoiceCreated).Scan(&rev2); err != nil || rev1 != rev2 {
		t.Fatal("rollback left bindings", rev2, err)
	}
	write(both.Revision, rotatedGlobal, nil)
	if _, err = LoadProjectCredential(ctx, runtime, a, bot); !errors.Is(err, ErrSecret) {
		t.Fatal("global retained old credential", err)
	}
	fresh, cred, err := vault.SealForStore(a, rotatedGlobal.Revision+1, token)
	if err != nil {
		t.Fatal(err)
	}
	back, err := rotatedGlobal.Replace(rotatedGlobal.Revision, fresh, specs(rotatedGlobal))
	if err != nil {
		t.Fatal(err)
	}
	write(rotatedGlobal.Revision, back, cred)
	if _, err = LoadProjectCredential(ctx, runtime, a, bot); !errors.Is(err, ErrSecret) {
		t.Fatal("old generation resurrected", err)
	}
	if x, e := LoadProjectCredential(ctx, runtime, a, fresh); e != nil || len(x) == 0 {
		t.Fatal("new generation missing", e)
	}
}
