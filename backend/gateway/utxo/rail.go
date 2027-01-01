// Package utxo implements the optional public-address receiver for Installed.
// The only chain capabilities are public read methods. The scanner and
// historical reads continue to work independently of permission to issue.
package utxo

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/utxoquote"
)

const (
	Bitcoin  = "bitcoin.btc"
	Litecoin = "litecoin.ltc"
)

var ErrInvalid = errors.New("invalid public receiver")
var ErrConflict = errors.New("public receiver already assigned")
var ErrStorage = errors.New("receiver unavailable")
var hashRE = regexp.MustCompile("^[0-9a-f]{64}$")

type Source interface {
	Position(context.Context) (btcsource.Position, error)
	ReadBlock(context.Context, uint64) (btcsource.Block, error)
	HashAt(context.Context, uint64) (string, error)
}
type Rail struct {
	db                   *sql.DB
	source               Source
	method, network, hrp string
	issue                bool
	receipts             *Reservations
	hold                 atomic.Bool
	automatic            bool
	market               atomic.Pointer[utxoquote.Quote]
}

func Open(ctx context.Context, db *sql.DB, network string, source Source, issue bool) (*Rail, error) {
	return openRail(ctx, db, network, source, issue, nil)
}

// OpenMain binds an independent persistent reservation witness to mainnet.
// Refusing a stale or missing witness disables only new issuance.
func OpenMain(ctx context.Context, db *sql.DB, network string, source Source, issue bool, dir string) (*Rail, error) {
	var receipts *Reservations
	if issue {
		receipts, _ = OpenReservations(ctx, db, dir, network)
	}
	return openRail(ctx, db, network, source, issue, receipts)
}
func openRail(ctx context.Context, db *sql.DB, network string, source Source, issue bool, receipts *Reservations) (*Rail, error) {
	r := &Rail{db: db, source: source, network: network, issue: issue, receipts: receipts}
	switch network {
	case "bitcoin:main":
		r.method, r.hrp = Bitcoin, "bc"
		r.issue = issue && receipts != nil
	case "litecoin:main":
		r.method, r.hrp = Litecoin, "ltc"
		r.issue = issue && receipts != nil
	case "litecoin:regtest":
		r.method, r.hrp = Litecoin, "rltc"
	case "bitcoin:regtest":
		r.method, r.hrp = Bitcoin, "bcrt"
	default:
		return nil, ErrInvalid
	}
	var installed bool
	if db == nil || db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_utxo.chains WHERE method=$1 AND network=$2)`, r.method, r.network).Scan(&installed) != nil || !installed {
		return nil, ErrStorage
	}
	// Single scanning process per installation. A prior process may have used
	// a different source. Its timestamp must never admit our first request,
	// buyer payment controls or the first delivery lease after a restart.
	if _, err := db.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET checked_at=NULL WHERE network=$1 AND checked_at IS NOT NULL`, network); err != nil {
		return nil, ErrStorage
	}
	return r, nil
}

func (r *Rail) Bound(db *sql.DB) bool { return r != nil && r.db == db && db != nil }
func (r *Rail) Method() string        { return r.method }
func (r *Rail) Network() string       { return r.network }

func (r *Rail) script(address string) (string, error) {
	if len(address) != len(r.hrp)+40 || address != strings.ToLower(address) {
		return "", ErrInvalid
	}
	hrp, data, enc, err := bech32.DecodeGeneric(address)
	if err != nil || hrp != r.hrp || enc != bech32.Version0 || len(data) != 33 || data[0] != 0 {
		return "", ErrInvalid
	}
	program, err := bech32.ConvertBits(data[1:], 5, 8, false)
	if err != nil || len(program) != 20 {
		return "", ErrInvalid
	}
	return "0014" + hex.EncodeToString(program), nil
}

type Wallet struct {
	Project  string `json:"project_id"`
	Network  string `json:"network"`
	Address  string `json:"address"`
	Watching bool   `json:"watching"`
	Ready    bool   `json:"ready"`
	Depth    int    `json:"confirmations"`
	Rate     string `json:"rate_usd"`
}

func (r *Rail) Save(ctx context.Context, tx *sql.Tx, project, address string) error {
	script, err := r.script(address)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.receivers(network,project_id,address,script)
 VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, r.network, project, address, script); err != nil {
		return ErrStorage
	}
	var same bool
	if tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_utxo.receivers WHERE network=$1 AND project_id=$2 AND address=$3 AND script=$4)`, r.network, project, address, script).Scan(&same) != nil {
		return ErrStorage
	}
	if !same {
		return ErrConflict
	}
	return nil
}

const healthy = `(NOT c.incident AND c.checked_at BETWEEN clock_timestamp()-interval '145 seconds' AND clock_timestamp())`
const currentPolicy = `(p.enabled AND p.callback_version=j.callback_version AND p.observed_at<=clock_timestamp() AND p.valid_until>clock_timestamp())`

func (r *Rail) Wallet(ctx context.Context, tx *sql.Tx, project string) (Wallet, error) {
	if r.Automatic() {
		v, err := r.Settings(ctx, tx, project)
		return v.Wallet, err
	}
	var w Wallet
	w.Project, w.Network = project, r.network
	var script string
	err := tx.QueryRowContext(ctx, `SELECT a.address,a.script,coalesce(`+healthy+`,false),coalesce(p.depth,0),
 coalesce(p.rate_usd::text,''),coalesce(`+currentPolicy+`,false)
 FROM huetix_utxo.receivers a JOIN huetix_m0.projects j ON j.id=a.project_id
 LEFT JOIN huetix_utxo.cursor c USING(network)
 LEFT JOIN huetix_utxo.policy p USING(network,project_id,address,script)
 WHERE a.project_id=$1 AND a.network=$2`, project, r.network).Scan(&w.Address, &script, &w.Watching, &w.Depth, &w.Rate, &w.Ready)
	if errors.Is(err, sql.ErrNoRows) {
		return w, nil
	}
	canonical, bad := r.script(w.Address)
	if err != nil || bad != nil || canonical != script {
		return Wallet{}, ErrStorage
	}
	w.Watching = w.Watching && r.source != nil
	w.Ready = w.Ready && w.Watching && r.issue && !r.hold.Load()
	return w, nil
}

func (r *Rail) issuanceAllowed(ctx context.Context, tx *sql.Tx) (bool, error) {
	if managed, ok := r.source.(interface {
		IssuanceEnabled(context.Context, *sql.Tx) (bool, error)
	}); ok {
		return managed.IssuanceEnabled(ctx, tx)
	}
	return true, nil
}

// OfferIssuanceEnabled exposes only the installation pause. The allocator
// still checks the project policy, market, scanner and reservation witness.
func (r *Rail) OfferIssuanceEnabled(ctx context.Context) (bool, error) {
	if r == nil || !r.Automatic() {
		return false, nil
	}
	if managed, ok := r.source.(interface {
		OfferIssuanceEnabled(context.Context) (bool, error)
	}); ok {
		return managed.OfferIssuanceEnabled(ctx)
	}
	return true, nil
}
