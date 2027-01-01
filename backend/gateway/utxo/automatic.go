package utxo

import (
	"context"
	"database/sql"
	_ "embed"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/utxoquote"
)

//go:embed automatic.sql
var automaticSQL string

// InstallAutomatic is only called after the dedicated empty-database Installed
// bootstrap, on its migration-owner connection, before any application writer.
// Run the same registry DDL as the standalone installer in this transaction.
func InstallAutomatic(ctx context.Context, conn *sql.Conn) error {
	_, ddl, ok := strings.Cut(identityInstallSQL, "BEGIN;")
	ddl, end := strings.CutSuffix(strings.TrimSpace(ddl), "COMMIT;")
	if !ok || !end {
		return ErrStorage
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return ErrStorage
	}
	defer tx.Rollback()
	var fresh bool
	if tx.QueryRowContext(ctx, `SELECT current_user='huetix_migrate' AND current_user=session_user
 AND NOT EXISTS (SELECT FROM huetix_m0.projects) AND NOT EXISTS (SELECT FROM huetix_m0.orders)`).Scan(&fresh) != nil || !fresh {
		return ErrStorage
	}
	if _, err = tx.ExecContext(ctx, ddl); err != nil {
		return ErrStorage
	}
	if _, err = tx.ExecContext(ctx, automaticSQL); err != nil {
		return ErrStorage
	}
	if tx.Commit() != nil {
		return ErrStorage
	}
	return nil
}

// Refuse a four-network install, a manually provisioned UTXO profile or a
// missing chain. The pinned runtime separately verifies the identity trigger,
// backfill, catalog and login. No gateway is allowed to write a manual rate.
func CheckAutomatic(ctx context.Context, db *sql.DB) error {
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT
  (SELECT count(*)=2 AND bool_and((method,network) IN
    (('bitcoin.btc','bitcoin:main'),('litecoin.ltc','litecoin:main'))) FROM huetix_utxo.chains)
  AND has_table_privilege('huetix_utxo.auto_policy','SELECT')
  AND has_table_privilege('huetix_utxo.auto_policy','INSERT')
  AND has_column_privilege('huetix_utxo.auto_policy','enabled','UPDATE')
  AND has_column_privilege('huetix_utxo.invoices','market_source','INSERT')
  AND NOT has_any_column_privilege('huetix_utxo.policy','INSERT,UPDATE')
  AND NOT has_any_column_privilege('huetix_utxo.invoices','UPDATE')`).Scan(&ok); err != nil || !ok {
		return ErrStorage
	}
	return nil
}

func OpenAutomatic(ctx context.Context, db *sql.DB, network string, source Source, dir string) (*Rail, error) {
	if network != "bitcoin:main" && network != "litecoin:main" {
		return nil, ErrInvalid
	}
	r, err := OpenMain(ctx, db, network, source, true, dir)
	if err != nil {
		return nil, err
	}
	r.automatic = true
	return r, nil
}

func (r *Rail) Automatic() bool { return r != nil && r.automatic }

// Prices remain outside all owner/merchant requests and project transactions.
// A failed refresh never advances the age of the last successful trade.
func (r *Rail) RunMarket(ctx context.Context) {
	if !r.Automatic() {
		return
	}
	timer := time.NewTicker(30 * time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		if q, err := utxoquote.Fetch(ctx, r.method); err == nil {
			r.publish(q, time.Now())
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (r *Rail) publish(q utxoquote.Quote, now time.Time) {
	if q.Method != r.method || q.ObservedAt.After(now) || now.Sub(q.ObservedAt) >= utxoquote.MaxAge {
		return
	}
	q.ObservedAt = q.ObservedAt.UTC().Truncate(time.Microsecond)
	if last := r.market.Load(); last == nil || last.ObservedAt.Before(q.ObservedAt) {
		r.market.Store(&q)
	}
}

func (r *Rail) currentMarket(now time.Time) *utxoquote.Quote {
	q := r.market.Load()
	if q == nil || q.Method != r.method || q.ObservedAt.After(now) || now.Sub(q.ObservedAt) >= utxoquote.MaxAge {
		return nil
	}
	return q
}

// Price fields are observations only and never accepted in the write DTO.
type AutomaticSettings struct {
	Wallet
	CallbackVersion int64  `json:"callback_version"`
	Enabled         bool   `json:"enabled"`
	Minimum         string `json:"minimum"`
	Maximum         string `json:"maximum"`
	Revision        int64  `json:"revision"`
	ObservedAt      string `json:"observed_at"`
}
type AutomaticChange struct {
	Address         string `json:"address"`
	CallbackVersion *int64 `json:"callback_version"`
	Enabled         *bool  `json:"enabled"`
	Minimum         string `json:"minimum"`
	Maximum         string `json:"maximum"`
	Depth           int    `json:"confirmations"`
	Revision        *int64 `json:"revision"`
}

func (r *Rail) limits() (int64, int) {
	if r.method == Bitcoin {
		return maxBitcoinReservationAtoms, 3
	}
	return maxReservationAtoms, 6
}

func (r *Rail) Settings(ctx context.Context, tx *sql.Tx, project string) (AutomaticSettings, error) {
	var v AutomaticSettings
	if !r.Automatic() {
		return v, ErrStorage
	}
	v.Project, v.Network = project, r.network
	maximum, depth := r.limits()
	var script string
	var now time.Time
	err := tx.QueryRowContext(ctx, `SELECT coalesce(a.address,''),coalesce(a.script,''),coalesce(j.callback_version,0),
 coalesce(p.enabled AND p.callback_version=j.callback_version,false),coalesce(p.minimum,294)::text,
 coalesce(p.maximum,$3::bigint)::text,coalesce(p.depth,$4::int),coalesce(p.revision,0),
 coalesce(`+healthy+`,false),clock_timestamp()
 FROM huetix_m0.projects j
 LEFT JOIN huetix_utxo.receivers a ON a.project_id=j.id AND a.network=$2
 LEFT JOIN huetix_utxo.auto_policy p ON (p.project_id,p.network)=(j.id,$2)
 LEFT JOIN huetix_utxo.cursor c ON c.network=$2
 WHERE j.id=$1`, project, r.network, maximum, depth).Scan(&v.Address, &script, &v.CallbackVersion, &v.Enabled, &v.Minimum, &v.Maximum, &v.Depth, &v.Revision, &v.Watching, &now)
	if err != nil {
		return AutomaticSettings{}, ErrStorage
	}
	if v.Address != "" {
		if expected, e := r.script(v.Address); e != nil || expected != script {
			return AutomaticSettings{}, ErrStorage
		}
	}
	v.Watching = v.Watching && v.Address != "" && r.source != nil
	if q := r.currentMarket(now); q != nil {
		v.Rate = q.RateUSDPerAsset
		v.ObservedAt = q.ObservedAt.Format(time.RFC3339Nano)
		if v.Enabled && v.Watching && r.issue && !r.hold.Load() {
			allowed, err := r.issuanceAllowed(ctx, tx)
			if err != nil {
				return AutomaticSettings{}, ErrStorage
			}
			v.Ready = allowed
		}
	}
	return v, nil
}

// Called within beginProjectWrite. The authenticated owner holds the project
// lock through the address assignment, optimistic revision and session recheck.
func (r *Rail) SaveSettings(ctx context.Context, tx *sql.Tx, project string, change AutomaticChange) (AutomaticSettings, error) {
	var empty AutomaticSettings
	maximum, _ := r.limits()
	low, e1 := strconv.ParseInt(change.Minimum, 10, 64)
	high, e2 := strconv.ParseInt(change.Maximum, 10, 64)
	if !r.Automatic() || change.Enabled == nil || change.Revision == nil || change.CallbackVersion == nil ||
		*change.Revision < 0 || *change.CallbackVersion < 0 || (*change.Enabled && *change.CallbackVersion == 0) ||
		change.Depth < 2 || change.Depth > 144 || e1 != nil || e2 != nil || low < 294 || high < low || high > maximum ||
		strconv.FormatInt(low, 10) != change.Minimum || strconv.FormatInt(high, 10) != change.Maximum {
		return empty, ErrInvalid
	}
	before, err := r.Settings(ctx, tx, project)
	if err != nil {
		return empty, err
	}
	if before.CallbackVersion != *change.CallbackVersion || before.Revision != *change.Revision ||
		(before.Address != "" && before.Address != change.Address) {
		return empty, ErrConflict
	}
	if err = r.Save(ctx, tx, project, change.Address); err != nil {
		return empty, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO huetix_utxo.auto_policy AS p
 (network,project_id,address,script,callback_version,minimum,maximum,depth,enabled,revision)
 SELECT a.network,a.project_id,a.address,a.script,j.callback_version,$4,$5,$6,$7,1
 FROM huetix_utxo.receivers a JOIN huetix_m0.projects j ON j.id=a.project_id
 WHERE a.network=$1 AND a.project_id=$2 AND a.address=$3 AND coalesce(j.callback_version,0)=$8
 ON CONFLICT(network,project_id) DO UPDATE SET
 callback_version=excluded.callback_version,minimum=excluded.minimum,maximum=excluded.maximum,
 depth=excluded.depth,enabled=excluded.enabled,revision=p.revision+1
 WHERE p.revision=$9 AND p.address=excluded.address AND p.script=excluded.script`,
		r.network, project, change.Address, low, high, change.Depth, *change.Enabled, *change.CallbackVersion, *change.Revision)
	if err != nil {
		return empty, ErrStorage
	}
	n, err := result.RowsAffected()
	if err != nil {
		return empty, ErrStorage
	}
	if n != 1 {
		return empty, ErrConflict
	}
	saved, err := r.Settings(ctx, tx, project)
	if err != nil || saved.Revision != before.Revision+1 || saved.Enabled != *change.Enabled || saved.Address != change.Address ||
		saved.Minimum != change.Minimum || saved.Maximum != change.Maximum || saved.Depth != change.Depth || saved.CallbackVersion != before.CallbackVersion {
		return empty, ErrStorage
	}
	return saved, nil
}
