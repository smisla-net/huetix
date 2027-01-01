package owner

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/bepusdtimport"
)

func TestOperationsSQLiteClosedSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE bep_order (id INTEGER PRIMARY KEY, trade_id TEXT, order_id TEXT, trade_type TEXT,
 fiat TEXT,money TEXT,amount TEXT,status INTEGER,created_at DATETIME,expired_at DATETIME,notify_url TEXT)`,
		`CREATE TABLE bep_wallet (id INTEGER PRIMARY KEY,trade_type TEXT,address TEXT,status INTEGER)`,
		`CREATE TABLE bep_conf (k TEXT PRIMARY KEY,v TEXT)`,
		`INSERT INTO bep_conf VALUES ('key','synthetic-private-seed')`,
		`INSERT INTO bep_order VALUES (1,'historic-one','shop-ref','usdt.bep20','USD','1.01','1.01',2,
 '2026-11-13 13:05:00','2026-11-13 13:15:00','not-copied')`,
	}
	for _, statement := range statements {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	req := archiveRequest{
		Origin: strings.Repeat("a", 32), SQLite: base64.StdEncoding.EncodeToString(raw), Offset: 180, SingleShop: true,
	}
	projection, err := projectSQLiteArchive(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(projection, []byte("not-copied")) || bytes.Contains(projection, []byte("synthetic-private-seed")) {
		t.Fatal("secret field entered history projection")
	}
	archive, _, err := bepusdtimport.DecodeArchive(bytes.NewReader(projection))
	if err != nil || len(archive.Orders) != 1 || archive.Orders[0].Group != "legacy-shop" ||
		archive.Orders[0].Status != 2 || archive.Orders[0].Created.UTC().Hour() != 10 {
		t.Fatalf("invalid SQLite projection %#v %v", archive.Orders, err)
	}
	req.SingleShop = false
	if _, err = projectSQLiteArchive(t.Context(), req); err == nil {
		t.Fatal("source accepted without explicit single-shop confirmation")
	}
	req.SingleShop = true
	raw[18], raw[19] = 2, 2
	req.SQLite = base64.StdEncoding.EncodeToString(raw)
	if _, err = projectSQLiteArchive(t.Context(), req); err == nil {
		t.Fatal("WAL header accepted as a self-contained snapshot")
	}
}
