package bepusdtimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite" // test-only engine; production extractor pulls no driver.
)

func sqliteFixtureOpen(t *testing.T, path string, readonly bool) *sql.DB {
	t.Helper()
	opts := url.Values{}
	if readonly {
		opts.Set("mode", "ro")
		opts["_pragma"] = []string{"query_only(1)", "trusted_schema(0)"}
	} else {
		opts.Set("mode", "rwc")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: opts.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal("synthetic SQLite open")
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if db.PingContext(t.Context()) != nil {
		t.Fatal("synthetic SQLite ping")
	}
	return db
}
func sqliteFixtureExec(t *testing.T, db *sql.DB, q string, a ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, a...); err != nil {
		t.Fatal("synthetic SQLite statement refused")
	}
}
func sqliteFixtureDigest(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil || len(b) < 100 {
		t.Fatal("synthetic SQLite digest input")
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func sqliteFixtureTON(mark byte) string {
	raw := make([]byte, 36)
	raw[0] = 0x51
	for i := 2; i < 34; i++ {
		raw[i] = mark
	}
	var c uint16
	for _, b := range raw[:34] {
		c ^= uint16(b) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = (c << 1) ^ 0x1021
			} else {
				c <<= 1
			}
		}
	}
	binary.BigEndian.PutUint16(raw[34:], c)
	return base64.RawURLEncoding.EncodeToString(raw)
}
func sqliteFixtureResolved(t *testing.T, source *sql.DB, out string) (*sql.DB, string) {
	t.Helper()
	// SQLite produces the coherent backup on the still-open WAL source.
	// Never copy or reopen the active main byte file as the migration source.
	sqliteFixtureExec(t, source, "VACUUM main INTO ?", out)
	digest := sqliteFixtureDigest(t, out)
	return sqliteFixtureOpen(t, out, true), digest
}

func TestResolvedSQLiteProjectionPreservesWALHistoryWithoutAdoptingOrders(t *testing.T) {
	root := t.TempDir()
	liveFile := filepath.Join(root, "synthetic-source.sqlite3")
	source := sqliteFixtureOpen(t, liveFile, false)
	sqliteFixtureExec(t, source, "PRAGMA journal_mode=WAL")
	sqliteFixtureExec(t, source, "PRAGMA wal_autocheckpoint=0")
	sqliteFixtureExec(t, source, `CREATE TABLE bep_order(
	 id INTEGER PRIMARY KEY, trade_id TEXT NOT NULL UNIQUE, order_id TEXT NOT NULL, trade_type TEXT NOT NULL,
	 fiat TEXT NOT NULL,money TEXT NOT NULL,amount TEXT NOT NULL,status INTEGER NOT NULL,
	 created_at DATETIME NOT NULL,expired_at DATETIME NOT NULL,ref_hash TEXT,notify_url TEXT,address_locked INTEGER NOT NULL )`)
	sqliteFixtureExec(t, source, `CREATE TABLE bep_wallet(
	 id INTEGER PRIMARY KEY,trade_type TEXT NOT NULL,address TEXT NOT NULL,status INTEGER NOT NULL,match_addr TEXT)`)
	sqliteFixtureExec(t, source, `CREATE TABLE bep_conf(k TEXT PRIMARY KEY, v TEXT)`)
	sqliteFixtureExec(t, source, "PRAGMA wal_checkpoint(TRUNCATE)")
	bareBefore := sqliteFixtureDigest(t, liveFile)
	tx, err := source.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal("begin committed synthetic source rows")
	}
	defer tx.Rollback()
	at, expires := "2026-11-13 13:05:00.123000", "2026-11-13 10:25:00.123456789+00:00"
	for _, o := range []struct {
		id                                   int
		trade, external, fiat, money, amount string
		status                               int
	}{
		{1, "locked-source-paid", "locked-ref", "JPY", "0.00", "0.00", 1},
		{2, "legacy-waiting", "waiting-ref", "USD", "1.50", "0.02", 1},
		{3, "legacy-unassigned", "unassigned-ref", "USD", "2.25", "0.03", 5},
		{4, "legacy-retry-first", "merchant-ref-reused", "USD", "4.00", "0.04", 3},
		{5, "legacy-retry-second", "merchant-ref-reused", "USD", "4.00", "0.04", 4},
	} {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO bep_order VALUES(?, ?, ?, 'usdt.bep20', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			o.id, o.trade, o.external, o.fiat, o.money, o.amount, o.status, at, expires,
			"synthetic-manual-claim-can-have-hash", "synthetic-callback-must-not-leave", o.id == 1); err != nil {
			t.Fatal("seed synthetic source order")
		}
	}
	// The old address-locked path creates a zero-value order, then rewrites
	// both columns in MarkConfirming. Only the final state is in the backup.
	updated, err := tx.ExecContext(t.Context(), `UPDATE bep_order SET money='2459.00',amount='0.11',status=2
	 WHERE id=1 AND address_locked=1 AND money='0.00' AND amount='0.00' AND status=1`)
	if err != nil {
		t.Fatal("synthetic locked rewrite")
	}
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		t.Fatal("synthetic locked rewrite did not replace the issuance amount")
	}
	publicTON, matchTON := sqliteFixtureTON(31), sqliteFixtureTON(41)
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO bep_wallet VALUES(1,'usdt.ton',?,1,?)`, publicTON, matchTON); err != nil {
		t.Fatal("seed different public and match TON addresses")
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO bep_conf VALUES('api_auth_token','synthetic-secret-not-read')`); err != nil || tx.Commit() != nil {
		t.Fatal("commit synthetic WAL-only rows")
	}
	if info, err := os.Stat(liveFile + "-wal"); err != nil || info.Size() <= 32 || sqliteFixtureDigest(t, liveFile) != bareBefore {
		t.Fatal("live synthetic main file already contains committed data; backup witness missing")
	}
	pathA := filepath.Join(root, "resolved-a.sqlite3")
	db, digest := sqliteFixtureResolved(t, source, pathA)
	opt := SQLiteProjectionOptions{BackupKind: SQLiteBackupKind, BackupSHA256: digest, SourceProfile: SourceProfile,
		Origin: origin, ClockKind: SQLiteClockKind, ClockOffsetMinutes: 180,
		OrderGroups: map[int64]string{1: "shop-a", 2: "shop-a", 4: "shop-a", 5: "shop-a"}, WalletGroups: map[int64]string{1: "shop-a"}}
	projected, err := ProjectResolvedSQLite(t.Context(), db, opt)
	if err != nil || !bytes.Contains(projected, []byte(publicTON)) || bytes.Contains(projected, []byte(matchTON)) ||
		bytes.Contains(projected, []byte("secret-not-read")) || bytes.Contains(projected, []byte("must-not-leave")) ||
		bytes.Contains(projected, []byte("can-have-hash")) || sqliteFixtureDigest(t, pathA) != digest {
		t.Fatal("allowlisted offline extraction lost owner address or accessed unsafe source data")
	}
	target := Target{Projects: []string{a}}
	mapping := []Mapping{{"shop-a", a}}
	decoded, archiveDigest, err := DecodeArchive(bytes.NewReader(projected))
	if err != nil || !lowerHex(archiveDigest, 64) || len(decoded.Orders) != 5 ||
		decoded.Orders[0].Expires.Format(time.RFC3339Nano) != "2026-11-13T10:25:00.123456789Z" {
		t.Fatal("exact upstream time or typed offline handoff changed")
	}
	if _, err := Preview(decoded, append(mapping, Mapping{SQLiteUnassignedGroup, a}), target); !errors.Is(err, ErrInvalid) {
		t.Fatal("reserved unassigned label became a target after export")
	}
	got, err := PreviewResolvedSQLite(t.Context(), db, opt, mapping, target)
	if err != nil || got.Report.SourceOrderRows != 5 || len(got.Report.History) != 5 || len(got.Report.Wallets) != 1 ||
		got.Report.Wallets[0].Network != "ton:mainnet" || got.Report.Wallets[0].Decision != PublicCandidate {
		t.Fatal("resolved backup did not reach scoped history preview")
	}
	wire, err := json.Marshal(got.Report)
	if err != nil || !bytes.Contains(wire, []byte(`"source_amount_basis":"last_stored_source_unverified"`)) ||
		!bytes.Contains(wire, []byte(`"last_stored_source_fiat":"2459"`)) ||
		!bytes.Contains(wire, []byte(`"last_stored_source_asset":"0.110000000000000000"`)) ||
		!bytes.Contains(wire, []byte(`"last_stored_source_fiat_legacy_reported_paid_total":"2459"`)) ||
		bytes.Contains(wire, []byte(`"Original":`)) || bytes.Contains(wire, []byte(`"InvoicedOriginal":`)) {
		t.Fatal("locked source values gained issuance or verified-receipt labels")
	}
	var selectable HistoryItem
	seen := map[string]int{}
	for _, row := range got.Report.History {
		seen[row.Reason]++
		if row.Decision == ProposeHistory {
			selectable = row
			if row.LegacyState != "recorded_paid" || row.Original != "2459" || row.AssetAmount != "0.110000000000000000" ||
				row.Created.Format("2006-01-02T15:04:05.999999999Z") != "2026-11-13T10:05:00.123Z" {
				t.Fatal("last-stored source fiat, asset, or explicit source clock were conflated")
			}
		}
		if row.Reason == "unmapped_shop" && row.ProjectID != "" {
			t.Fatal("unassigned source row was mapped")
		}
	}
	if !reflect.DeepEqual(seen, map[string]int{"not_a_financial_effect": 1, "finish_or_reconcile_in_old_system": 1,
		"unmapped_shop": 1, "merchant_reference_reused": 2}) || selectable.ID == "" {
		t.Fatal("legacy waiting or duplicate references lost review state")
	}
	if _, err := PreviewResolvedSQLite(t.Context(), db, opt, append(mapping, Mapping{SQLiteUnassignedGroup, a}), target); !errors.Is(err, ErrSQLiteProjection) {
		t.Fatal("unassigned marker was treated as a real source project")
	}
	active := sqliteFixtureOpen(t, liveFile, true)
	if _, err := ProjectResolvedSQLite(t.Context(), active, opt); !errors.Is(err, ErrSQLiteProjection) {
		t.Fatal("active live WAL was accepted as resolved backup")
	}

	// A second independently created backup, same live source and stable
	// identity. PriorHistory here models a trusted archive receipt supplied
	// separately. This test alone does not claim any destination commit.
	target.History = []PriorHistory{{selectable.ID, selectable.Fingerprint, selectable.ProjectID}}
	next, nextDigest := sqliteFixtureResolved(t, source, filepath.Join(root, "resolved-b.sqlite3"))
	opt.BackupSHA256 = nextDigest
	again, err := PreviewResolvedSQLite(t.Context(), next, opt, mapping, target)
	if err != nil || !reflect.DeepEqual(again.Report.Totals, got.Report.Totals) {
		t.Fatal("fresh consistent snapshot changed represented legacy history")
	}
	for _, row := range again.Report.History {
		if row.ID == selectable.ID && row.Decision != AlreadyRecorded {
			t.Fatal("fresh backup proposed a previously acknowledged row again")
		}
	}
}

func TestSQLiteClockRequiresExplicitFixedMeaning(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		"2026-11-13 13:05:00.123000":          "2026-11-13T10:05:00.123Z",
		"2026-11-13T13:05:00.123+03:00":       "2026-11-13T10:05:00.123Z",
		"2026-11-13 10:05:00.123456789+00:00": "2026-11-13T10:05:00.123456789Z",
		"2026-11-13T10:05:00.123Z":            "2026-11-13T10:05:00.123Z",
		"2026-11-13T13:05:00.123+01:00":       "2026-11-13T12:05:00.123Z",
	} {
		if got, ok := sqliteDateUTC(input, 180); !ok || got != want {
			t.Fatal("instant or nanosecond precision changed")
		}
	}
	for _, v := range []string{"2026-11-13T13:05:00.1230000001", "2026-02-30 13:05:00",
		"2026-11-13 13:05:00,123", "2026-11-13 13:05:00+03", "2026-11-13T13:05:00+14:01",
		"2026-11-13T13:05:00-00:00", "2026-11-13T13:05:00+00:60"} {
		if _, ok := sqliteDateUTC(v, 180); ok {
			t.Fatal("ambiguous or malformed source timestamp admitted")
		}
	}
	_, err := ProjectResolvedSQLite(context.Background(), nil, SQLiteProjectionOptions{BackupKind: strings.Repeat("unknown", 12)})
	if !errors.Is(err, ErrSQLiteProjection) {
		t.Fatal("unknown producer/file not refused")
	}
}
