package bepusdtimport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	SQLiteBackupKind = "sqlite-online-backup-resolved-v1"
	SQLiteClockKind  = "operator-fixed-offset-v1"
)

var ErrSQLiteProjection = errors.New("bepusdt import preview: invalid resolved SQLite projection")

// SQLiteProjectionOptions describe an independently resolved, operator-owned
// backup. BackupSHA256 is a receipt supplied by the caller that verified its
// bytes before opening it. SQLite cannot attest its own backup provenance.
// ClockOffsetMinutes is a reviewed fixed source offset for this snapshot, not
// a guessed local time or a DST rule. Maps are explicit source row assignments.
type SQLiteProjectionOptions struct {
	BackupKind, BackupSHA256, SourceProfile, Origin, ClockKind string
	ClockOffsetMinutes                                         int
	OrderGroups, WalletGroups                                  map[int64]string
}

// Valid checks the declared backup metadata and assignment-map bounds. It
// does not attest the backup, inspect SQLite, or check that row IDs exist.
func (opt SQLiteProjectionOptions) Valid() bool {
	return opt.BackupKind == SQLiteBackupKind && opt.ClockKind == SQLiteClockKind &&
		opt.SourceProfile == SourceProfile && lowerHex(opt.Origin, 32) && opt.Origin != strings.Repeat("0", 32) &&
		lowerHex(opt.BackupSHA256, 64) && opt.BackupSHA256 != strings.Repeat("0", 64) &&
		opt.ClockOffsetMinutes >= -14*60 && opt.ClockOffsetMinutes <= 14*60 &&
		sqliteGroupsValid(opt.OrderGroups) && sqliteGroupsValid(opt.WalletGroups)
}

// ProjectResolvedSQLite reads only fixed fields from a dedicated, resolved
// backup connection prepared by the authorized caller. It never opens a path,
// attaches a DB, sets a pragma, runs the source app, or reads credentials. A
// source that still advertises WAL is refused: the backup producer has to
// resolve the committed WAL and close the normalized snapshot separately.
func ProjectResolvedSQLite(ctx context.Context, db *sql.DB, opt SQLiteProjectionOptions) ([]byte, error) {
	if ctx == nil || db == nil || !opt.Valid() {
		return nil, ErrSQLiteProjection
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, ErrSQLiteProjection
	}
	defer conn.Close()
	if !sqliteResolvedConnection(ctx, conn) {
		return nil, ErrSQLiteProjection
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, ErrSQLiteProjection
	}
	defer tx.Rollback()
	var admitted int
	if tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list
	 WHERE schema='main' AND type='table' AND name IN ('bep_order','bep_wallet')`).Scan(&admitted) != nil || admitted != 2 ||
		!sqlitePlainProjection(ctx, tx) {
		return nil, ErrSQLiteProjection
	}
	orders, ok := sqliteOrders(ctx, tx, opt)
	if !ok {
		return nil, ErrSQLiteProjection
	}
	wallets, ok := sqliteWallets(ctx, tx, opt)
	if !ok {
		return nil, ErrSQLiteProjection
	}
	snapshot := sqliteArchive{Format: ArchiveFormat, Profile: SourceProfile, Origin: opt.Origin, TimeBasis: ArchiveTimeBasis,
		Orders: orders, Wallets: wallets, Settings: sqliteArchiveSettings{RateHints: []sqliteRateHint{}}}
	// Every variable string and row roster was bounded at SQL/scan. Marshal
	// into an owned buffer and enforce the same envelope size as the reader.
	out, err := json.Marshal(snapshot)
	if err != nil || len(out) > MaxArchiveBytes || tx.Rollback() != nil {
		return nil, ErrSQLiteProjection
	}
	// Validate the emitted wire even for callers who only want the projection.
	// Malformed selected source values must not become a reusable archive.
	if _, _, err = DecodeArchive(bytes.NewReader(out)); err != nil {
		return nil, ErrSQLiteProjection
	}
	return out, nil
}

// PreviewResolvedSQLite reserves unassigned rows for the operator checklist;
// a caller cannot bind that label to a real project through this adapter.
// Mappings and target records are never read from the source DB or archive.
func PreviewResolvedSQLite(ctx context.Context, db *sql.DB, opt SQLiteProjectionOptions, mapping []Mapping, target Target) (ArchivePreview, error) {
	for _, m := range mapping {
		if m.Group == SQLiteUnassignedGroup {
			return ArchivePreview{}, ErrSQLiteProjection
		}
	}
	b, err := ProjectResolvedSQLite(ctx, db, opt)
	if err != nil {
		return ArchivePreview{}, err
	}
	return PreviewArchive(bytes.NewReader(b), mapping, target)
}

func sqliteGroupsValid(m map[int64]string) bool {
	if len(m) > maxRows {
		return false
	}
	for id, g := range m {
		if id <= 0 || g == SQLiteUnassignedGroup || !asciiID(g, 64) {
			return false
		}
	}
	return true
}
func sqliteGroup(m map[int64]string, id int64) string {
	if v := m[id]; v != "" {
		return v
	}
	return SQLiteUnassignedGroup
}
func sqliteResolvedConnection(ctx context.Context, c *sql.Conn) bool {
	var only, trusted int
	var journal string
	if c.QueryRowContext(ctx, "PRAGMA query_only").Scan(&only) != nil || only != 1 ||
		c.QueryRowContext(ctx, "PRAGMA trusted_schema").Scan(&trusted) != nil || trusted != 0 ||
		c.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&journal) != nil || journal != "delete" {
		return false
	}
	r, err := c.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return false
	}
	defer r.Close()
	var n int
	for r.Next() {
		var i int
		var name, path string
		if r.Scan(&i, &name, &path) != nil || n != 0 || i != 0 || name != "main" || path == "" {
			return false
		}
		n++
	}
	return n == 1 && r.Err() == nil
}

// Require the allowlisted inputs to be ordinary physical columns of the
// known tables, with a real integer primary key; ignore all sibling columns.
// Views, virtual/hidden columns and generated implementations are not a
// matching installation profile, even if their display types look right.
func sqlitePlainProjection(ctx context.Context, tx *sql.Tx) bool {
	var orders, wallets int
	return tx.QueryRowContext(ctx, `SELECT
  (SELECT count(*) FROM pragma_table_xinfo('bep_order','main') WHERE hidden=0 AND (
    (name='id' AND upper(type)='INTEGER' AND pk=1) OR
    (pk=0 AND name IN ('trade_id','order_id','trade_type','fiat','money','amount','status','created_at','expired_at')))),
  (SELECT count(*) FROM pragma_table_xinfo('bep_wallet','main') WHERE hidden=0 AND (
    (name='id' AND upper(type)='INTEGER' AND pk=1) OR
    (pk=0 AND name IN ('trade_type','address','status'))))`).Scan(&orders, &wallets) == nil && orders == 10 && wallets == 4
}

// Use only table fields from upstream at the pinned revision. CASE guards
// check actual SQLite value types and bytes before copying overlong strings
// from SQLite. Last-stored Money and Amount are separate and unverified; there is no
// aggregate, matching wallet, payer, reference hash, merchant URL or secret.
const sqliteOrderProjection = `SELECT CASE WHEN typeof(id)='integer' THEN id END,
 CASE WHEN typeof(trade_id)='text' AND length(CAST(trade_id AS BLOB)) BETWEEN 1 AND 128 THEN trade_id END,
 CASE WHEN typeof(order_id)='text' AND length(CAST(order_id AS BLOB)) BETWEEN 1 AND 128 THEN order_id END,
 CASE WHEN typeof(trade_type)='text' AND length(CAST(trade_type AS BLOB))<=32 THEN trade_type END,
 CASE WHEN typeof(fiat)='text' AND length(CAST(fiat AS BLOB))=3 THEN fiat END,
 CASE WHEN typeof(money)='text' AND length(CAST(money AS BLOB)) BETWEEN 1 AND 50 THEN money END,
 CASE WHEN typeof(amount)='text' AND length(CAST(amount AS BLOB))<=50 THEN amount END,
 CASE WHEN typeof(status)='integer' AND status BETWEEN 0 AND 999 THEN status END,
 CASE WHEN typeof(created_at)='text' AND length(CAST(created_at AS BLOB)) BETWEEN 19 AND 35 THEN CAST(created_at AS TEXT) END,
 CASE WHEN typeof(expired_at)='text' AND length(CAST(expired_at AS BLOB)) BETWEEN 19 AND 35 THEN CAST(expired_at AS TEXT) END
 FROM main.bep_order ORDER BY id LIMIT 10001`
const sqliteWalletProjection = `SELECT CASE WHEN typeof(id)='integer' THEN id END,
 CASE WHEN typeof(trade_type)='text' AND length(CAST(trade_type AS BLOB)) BETWEEN 1 AND 32 THEN trade_type END,
 CASE WHEN typeof(address)='text' AND length(CAST(address AS BLOB)) BETWEEN 1 AND 128 THEN address END,
 CASE WHEN typeof(status)='integer' AND status IN (0,1) THEN status END
 FROM main.bep_wallet ORDER BY id LIMIT 10001`

func sqliteOrders(ctx context.Context, tx *sql.Tx, opt SQLiteProjectionOptions) ([]sqliteArchiveOrder, bool) {
	rows, err := tx.QueryContext(ctx, sqliteOrderProjection)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	out := make([]sqliteArchiveOrder, 0)
	used := 0
	var previous int64
	for rows.Next() {
		if len(out) >= maxRows {
			return nil, false
		}
		var id int64
		var created, expires string
		var o sqliteArchiveOrder
		if rows.Scan(&id, &o.TradeID, &o.ExternalID, &o.Method, &o.Fiat, &o.Original, &o.Asset, &o.Status, &created, &expires) != nil || id <= previous {
			return nil, false
		}
		previous = id
		if opt.OrderGroups[id] != "" {
			used++
		}
		o.Group = sqliteGroup(opt.OrderGroups, id)
		var ok, expiryOK bool
		o.Created, ok = sqliteDateUTC(created, opt.ClockOffsetMinutes)
		o.Expires, expiryOK = sqliteDateUTC(expires, opt.ClockOffsetMinutes)
		if !ok || !expiryOK {
			return nil, false
		}
		out = append(out, o)
	}
	return out, rows.Err() == nil && used == len(opt.OrderGroups)
}
func sqliteWallets(ctx context.Context, tx *sql.Tx, opt SQLiteProjectionOptions) ([]sqliteArchiveWallet, bool) {
	rows, err := tx.QueryContext(ctx, sqliteWalletProjection)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	out := make([]sqliteArchiveWallet, 0)
	used := 0
	var previous int64
	for rows.Next() {
		if len(out) >= maxRows {
			return nil, false
		}
		var id int64
		var enabled int
		var w sqliteArchiveWallet
		if rows.Scan(&id, &w.Method, &w.Address, &enabled) != nil || id <= previous || enabled < 0 || enabled > 1 {
			return nil, false
		}
		previous = id
		if opt.WalletGroups[id] != "" {
			used++
		}
		w.Group, w.Enabled = sqliteGroup(opt.WalletGroups, id), enabled == 1
		out = append(out, w)
	}
	return out, rows.Err() == nil && used == len(opt.WalletGroups)
}

// Offset-aware values carry their own exact instant, including historical
// Go SQLite encodings with a space and +00:00. Only naive values use the
// reviewed fixed offset; no implicit location, DST, or subsecond truncation.
var sqliteTimestampSyntax = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[T ][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-5][0-9])?$`)

func sqliteDateUTC(raw string, offset int) (string, bool) {
	if !sqliteTimestampSyntax.MatchString(raw) || offset < -14*60 || offset > 14*60 {
		return "", false
	}
	if raw[10] == ' ' {
		raw = raw[:10] + "T" + raw[11:]
	}
	var v time.Time
	var err error
	if strings.HasSuffix(raw, "Z") || (len(raw) >= 25 && (raw[len(raw)-6] == '+' || raw[len(raw)-6] == '-')) {
		if strings.HasSuffix(raw, "-00:00") {
			return "", false
		}
		v, err = time.Parse(time.RFC3339Nano, raw)
		_, s := v.Zone()
		if s < -14*60*60 || s > 14*60*60 {
			return "", false
		}
	} else {
		v, err = time.ParseInLocation("2006-01-02T15:04:05.999999999", raw, time.FixedZone("bepusdt-fixed", offset*60))
	}
	u := v.UTC()
	if err != nil || !validTime(u) {
		return "", false
	}
	return u.Format(time.RFC3339Nano), true
}

type sqliteArchive struct {
	Format    string                `json:"format"`
	Profile   string                `json:"source_profile"`
	Origin    string                `json:"origin"`
	TimeBasis string                `json:"time_basis"`
	Orders    []sqliteArchiveOrder  `json:"orders"`
	Wallets   []sqliteArchiveWallet `json:"wallets"`
	Settings  sqliteArchiveSettings `json:"settings"`
}
type sqliteArchiveOrder struct {
	Group      string `json:"group"`
	TradeID    string `json:"trade_id"`
	ExternalID string `json:"external_id"`
	Method     string `json:"method"`
	Fiat       string `json:"fiat"`
	Original   string `json:"original"`
	Asset      string `json:"asset_amount"`
	Status     int    `json:"status"`
	Created    string `json:"created_utc"`
	Expires    string `json:"expires_utc"`
}
type sqliteArchiveWallet struct {
	Group   string `json:"group"`
	Method  string `json:"method"`
	Address string `json:"recipient"`
	Enabled bool   `json:"enabled"`
}
type sqliteRateHint struct {
	Method string `json:"method"`
	Fiat   string `json:"fiat"`
	Syntax string `json:"syntax"`
}
type sqliteArchiveSettings struct {
	Timeout   string           `json:"payment_timeout_seconds"`
	RateHints []sqliteRateHint `json:"rate_hints"`
}
