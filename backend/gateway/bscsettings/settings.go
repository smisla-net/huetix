// Package bscsettings owns the single Huetix installation's BSC
// settings. Only the server-side runtime can decrypt the provider URL.
package bscsettings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	_ "embed"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
)

//go:embed install.sql
var ddl string

var ErrInvalid = errors.New("invalid BSC settings")
var ErrConflict = errors.New("BSC settings changed or already assigned")
var ErrUnavailable = errors.New("BSC settings unavailable")

func Install(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, ddl)
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func Verify(ctx context.Context, db *sql.DB) error {
	var ok bool
	if db.QueryRowContext(ctx, `SELECT generation<=revision AND
  has_column_privilege('huetix_coss.bsc','encrypted_rpc','UPDATE')
  AND has_column_privilege('huetix_coss.bsc_methods','usdc_version','UPDATE')
  AND has_column_privilege('huetix_coss.bsc_methods','bnb_version','UPDATE')
  AND NOT has_table_privilege('huetix_coss.bsc','DELETE,INSERT')
  FROM huetix_coss.bsc WHERE singleton`).Scan(&ok) != nil || !ok {
		return ErrUnavailable
	}
	return nil
}

type Store struct {
	db      *sql.DB
	secret  cipher.AEAD
	changed chan struct{}
}

func New(db *sql.DB, key []byte) (*Store, error) {
	if db == nil || len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrInvalid
	}
	secret, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrInvalid
	}
	return &Store{db, secret, make(chan struct{}, 1)}, nil
}

func (s *Store) Changed() <-chan struct{} { return s.changed }
func (s *Store) Notify() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

const purpose = "huetix/coss/bsc/56/https-rpc/v1"

func (s *Store) encrypt(url string) []byte {
	return s.secret.Seal(nil, nil, []byte(url), []byte(purpose))
}

// A deployment value can seed the first install. UI changes always win.
func (s *Store) Seed(ctx context.Context, url string) error {
	if url == "" || !bscrpc.ValidURL(url) {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE huetix_coss.bsc SET encrypted_rpc=$1,
  revision=revision+1,generation=generation+1 WHERE singleton AND encrypted_rpc IS NULL`, s.encrypt(url)); err != nil {
		return ErrUnavailable
	}
	return nil
}

// Snapshot stays internal and is never serialized by the owner API.
type Native struct {
	Project, Address, Destination, KeyDigest string
	Version                                  int64
	Enabled                                  bool
}

type Snapshot struct {
	Generation             int64
	Endpoint, SourceDigest string
	Native                 []Native
}

func (s *Store) Load(ctx context.Context) (Snapshot, error) {
	var x Snapshot
	var encrypted []byte
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Snapshot{}, ErrUnavailable
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT generation,encrypted_rpc,
 encode(sha256(convert_to('huetix/coss/bsc/56/'||source_id::text,'UTF8')),'hex')
 FROM huetix_coss.bsc WHERE singleton`).Scan(&x.Generation, &encrypted, &x.SourceDigest)
	if err != nil {
		return Snapshot{}, ErrUnavailable
	}
	x.Endpoint, err = s.openEndpoint(encrypted)
	if err != nil {
		return Snapshot{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.project_id,m.bnb_address,m.bnb_version,v.destination,
 encode(sha256(convert_to(v.signing_key,'UTF8')),'hex'),m.bnb_enabled
 FROM huetix_coss.bsc_methods m JOIN huetix_m0.callback_versions v
 ON (v.project_id,v.version)=(m.project_id,m.bnb_version) WHERE m.bnb_address IS NOT NULL ORDER BY m.project_id`)
	if err != nil {
		return Snapshot{}, ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var n Native
		if rows.Scan(&n.Project, &n.Address, &n.Version, &n.Destination, &n.KeyDigest, &n.Enabled) != nil {
			return Snapshot{}, ErrUnavailable
		}
		x.Native = append(x.Native, n)
	}
	if rows.Err() != nil {
		return Snapshot{}, ErrUnavailable
	}
	return x, nil
}

func (s *Store) openEndpoint(encrypted []byte) (string, error) {
	if encrypted == nil {
		return "", nil
	}
	url, err := s.secret.Open(nil, nil, encrypted, []byte(purpose))
	if err != nil || !bscrpc.ValidURL(string(url)) {
		return "", ErrUnavailable
	}
	return string(url), nil
}

// Connection reads one revision and its URL together. A connection check
// has no use for project recipients or callback credentials.
func (s *Store) Connection(ctx context.Context) (string, int64, error) {
	var rev int64
	var encrypted []byte
	if s.db.QueryRowContext(ctx, `SELECT revision,encrypted_rpc FROM huetix_coss.bsc WHERE singleton`).Scan(&rev, &encrypted) != nil {
		return "", 0, ErrUnavailable
	}
	endpoint, err := s.openEndpoint(encrypted)
	return endpoint, rev, err
}

func (s *Store) Global(ctx context.Context) (revision int64, configured bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT revision,encrypted_rpc IS NOT NULL FROM huetix_coss.bsc WHERE singleton`).Scan(&revision, &configured)
	if err != nil {
		err = ErrUnavailable
	}
	return
}

func (s *Store) SaveGlobal(ctx context.Context, tx *sql.Tx, revision int64, url string) error {
	return s.Save(ctx, tx, "", Change{Revision: &revision, URL: &url})
}

func (s *Store) Generation(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT generation FROM huetix_coss.bsc WHERE singleton`).Scan(&n)
	return n, err
}

type Settings struct {
	Project    string `json:"project_id"`
	Revision   int64  `json:"revision"`
	Configured bool   `json:"configured"`
	USDT       bool   `json:"usdt_enabled"`
	BNB        bool   `json:"bnb_enabled"`
	Available  bool   `json:"bnb_available"`
	Ready      bool   `json:"bnb_ready"`
}
type Change struct {
	Revision *int64  `json:"revision"`
	URL      *string `json:"rpc_url"`
	USDT     *bool   `json:"usdt_enabled"`
	BNB      *bool   `json:"bnb_enabled"`
}

func (c Change) Valid() bool {
	if c.Revision == nil || *c.Revision < 0 || *c.Revision > 9007199254740991 {
		return false
	}
	if c.URL != nil {
		return c.USDT == nil && c.BNB == nil && bscrpc.ValidURL(*c.URL)
	}
	return (c.USDT == nil) != (c.BNB == nil)
}

func (s *Store) Read(ctx context.Context, project, owner string) (Settings, error) {
	var v Settings
	err := s.db.QueryRowContext(ctx, `SELECT p.id,b.revision,b.encrypted_rpc IS NOT NULL,coalesce(m.usdt,true),
 coalesce(m.bnb_enabled,false),
 m.bnb_address IS NULL OR coalesce(m.bnb_address=p.current_address,false)
 FROM huetix_m0.projects p CROSS JOIN huetix_coss.bsc b
 LEFT JOIN huetix_coss.bsc_methods m ON m.project_id=p.id
 WHERE p.id=$1 AND p.owner_username=$2 AND b.singleton`, project, owner).Scan(
		&v.Project, &v.Revision, &v.Configured, &v.USDT, &v.BNB, &v.Available)
	if err != nil {
		return Settings{}, ErrUnavailable
	}
	return v, nil
}

// Caller owns the owner session and the project row. Every change first
// serializes against the installation revision, including other projects.
func (s *Store) Save(ctx context.Context, tx *sql.Tx, project string, c Change) error {
	if !c.Valid() {
		return ErrInvalid
	}
	if err := lockRevision(ctx, tx, *c.Revision); err != nil {
		return err
	}
	switch {
	case c.URL != nil:
		_, err := tx.ExecContext(ctx, `UPDATE huetix_coss.bsc SET encrypted_rpc=$1,revision=revision+1,generation=generation+1 WHERE singleton`, s.encrypt(*c.URL))
		if err != nil {
			return ErrUnavailable
		}
		return nil
	case c.USDT != nil:
		if _, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.bsc_methods(project_id,usdt) VALUES($1,$2)
   ON CONFLICT(project_id) DO UPDATE SET usdt=excluded.usdt`, project, *c.USDT); err != nil {
			return ErrUnavailable
		}
		return Bump(ctx, tx)
	default:
		if !*c.BNB {
			return pauseNative(ctx, tx, project)
		}
		var recipient string
		if tx.QueryRowContext(ctx, `SELECT coalesce(current_address,'') FROM huetix_m0.projects WHERE id=$1`, project).Scan(&recipient) != nil {
			return ErrUnavailable
		}
		if !bnbsource.ValidGrossRecipient(recipient) {
			return ErrConflict
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.bsc_methods AS m(project_id,bnb_address,bnb_version,bnb_enabled)
 SELECT p.id,p.current_address,p.callback_version,true
 FROM huetix_m0.projects p CROSS JOIN huetix_coss.bsc b WHERE p.id=$1 AND b.singleton
 AND b.encrypted_rpc IS NOT NULL AND p.current_address IS NOT NULL AND p.callback_version IS NOT NULL
 AND p.current_address NOT IN ('0x55d398326f99059ff775485246999027b3197955','0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d')
 ON CONFLICT(project_id) DO UPDATE SET bnb_address=excluded.bnb_address,bnb_version=excluded.bnb_version,bnb_enabled=true
 WHERE m.bnb_address IS NULL OR m.bnb_address=excluded.bnb_address`, project)
		if err != nil {
			return ErrUnavailable
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		// A new wallet must pass source admission. For an already admitted
		// wallet, preserve older webhook versions and add the current version.
		_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_gross_pilot
 (singleton,profile,project_id,recipient,callback_version,callback_profile,source_digest)
 SELECT true,g.profile,g.project_id,g.recipient,m.bnb_version,g.callback_profile,g.source_digest
 FROM huetix_m0.bnb_gross_pilot g JOIN huetix_coss.bsc_methods m
 ON (g.project_id,g.recipient)=(m.project_id,m.bnb_address)
 WHERE m.bnb_enabled AND m.project_id=$1
 ORDER BY g.callback_version LIMIT 1 ON CONFLICT(project_id,callback_version) DO NOTHING`, project)
		if err != nil {
			return ErrUnavailable
		}
		return bumpGeneration(ctx, tx)
	}
}

func lockRevision(ctx context.Context, tx *sql.Tx, want int64) error {
	var revision int64
	if tx.QueryRowContext(ctx, `SELECT revision FROM huetix_coss.bsc WHERE singleton FOR UPDATE`).Scan(&revision) != nil {
		return ErrUnavailable
	}
	if revision != want {
		return ErrConflict
	}
	return nil
}

// A changed target or explicit disable cancels a pending registration.
// An admitted watch and all its historical versions remain available
// for observation and settlement. The project row is already locked.
func ChangedTarget(ctx context.Context, tx *sql.Tx, project string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_coss.bsc_methods SET usdc_version=NULL,usdc_address=NULL WHERE project_id=$1`, project); err != nil {
		return err
	}
	return pauseNative(ctx, tx, project)
}

func pauseNative(ctx context.Context, tx *sql.Tx, project string) error {
	// Serialize with the admission transaction before touching its binding.
	if err := Bump(ctx, tx); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE huetix_coss.bsc_methods m SET bnb_enabled=false,
 bnb_address=CASE WHEN watch.pinned THEN m.bnb_address END,
 bnb_version=CASE WHEN watch.pinned THEN m.bnb_version END
 FROM (SELECT EXISTS(SELECT FROM huetix_m0.bnb_gross_pilot WHERE project_id=$1) AS pinned) watch
 WHERE m.project_id=$1 AND m.bnb_enabled`, project)
	if err != nil {
		return ErrUnavailable
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ErrUnavailable
	}
	if n == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE huetix_coss.bsc SET generation=generation+1 WHERE singleton`)
	return err
}

func bumpGeneration(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE huetix_coss.bsc SET revision=revision+1,generation=generation+1 WHERE singleton`)
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func Bump(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE huetix_coss.bsc SET revision=revision+1 WHERE singleton`)
	return err
}

// USDC uses its own per-project switch. Enabling it never moves the shared
// callback pointer (other coins and existing invoices keep their version).
func (s *Store) SetUSDC(ctx context.Context, tx *sql.Tx, project string, enabled bool, revision int64) error {
	if err := lockRevision(ctx, tx, revision); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.bsc_methods(project_id,usdc_address,usdc_version)
 SELECT id,CASE WHEN $2 THEN current_address END,CASE WHEN $2 THEN callback_version END
 FROM huetix_m0.projects WHERE id=$1
 ON CONFLICT(project_id) DO UPDATE SET usdc_address=excluded.usdc_address,usdc_version=excluded.usdc_version`, project, enabled)
	if err != nil {
		return ErrUnavailable
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrConflict
	}
	return Bump(ctx, tx)
}

// BNBEnabled checks the exact project target and live RPC generation. The
// issuing transaction passes hold=true and already owns the project row.
func BNBEnabled(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, project string, generation int64, hold bool) (bool, error) {
	query := `SELECT coalesce(
	 b.generation=$2 AND b.encrypted_rpc IS NOT NULL AND m.bnb_enabled
	 AND (m.bnb_address,m.bnb_version)=(p.current_address,p.callback_version),false)
	 FROM huetix_coss.bsc b CROSS JOIN huetix_m0.projects p
	 LEFT JOIN huetix_coss.bsc_methods m ON m.project_id=p.id WHERE b.singleton AND p.id=$1`
	if hold {
		query += " FOR SHARE OF b"
	}
	var yes bool
	err := q.QueryRowContext(ctx, query, project, generation).Scan(&yes)
	return yes, err
}

func (s *Store) USDCEnabled(ctx context.Context, project string) (bool, error) {
	var active bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_coss.bsc_methods m
 JOIN huetix_m0.projects p ON (m.project_id,m.usdc_address,m.usdc_version)=(p.id,p.current_address,p.callback_version)
 WHERE p.id=$1)`, project).Scan(&active)
	return active, err
}
