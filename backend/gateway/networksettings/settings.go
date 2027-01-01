// Package networksettings owns the private Workspace installation's encrypted
// network credentials. Each secret is bound to the chain and its revision.
package networksettings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"errors"
	"strconv"

	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
)

const (
	Ethereum = "ethereum"
	TON      = "ton"
	TRON     = "tron"
	BSC      = "bsc"
)

var ErrConflict = errors.New("source changed")
var ErrUnavailable = errors.New("source unavailable")
var ErrInvalid = errors.New("invalid source")

// No provider URL, host, tail, ciphertext or key material on the wire.
type State struct {
	Revision   int64  `json:"revision"`
	Configured bool   `json:"configured"`
	Status     string `json:"state"`
}
type Store struct {
	db   *sql.DB
	aead cipher.AEAD
}

func Valid(name, value string) bool {
	switch name {
	case BSC, Ethereum:
		return bscrpc.ValidURL(value)
	case TRON, TON:
		if len(value) < 16 || len(value) > 256 {
			return false
		}
		for i := 0; i < len(value); i++ {
			if value[i] < '!' || value[i] > '~' {
				return false
			}
		}
		return true
	}
	return false
}

func Install(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, `CREATE TABLE huetix_coss.network_sources(
   network text PRIMARY KEY CHECK(network IN ('ethereum','tron','ton')),
   revision bigint NOT NULL DEFAULT 0 CHECK(revision BETWEEN 0 AND 9007199254740991),
   sealed bytea,
   CHECK((revision=0 AND sealed IS NULL) OR (revision>0 AND sealed IS NOT NULL AND octet_length(sealed) BETWEEN 29 AND 2076))
 );
 INSERT INTO huetix_coss.network_sources(network) VALUES('ethereum'),('tron'),('ton');
 REVOKE ALL ON huetix_coss.network_sources FROM PUBLIC;
 GRANT SELECT,UPDATE(revision,sealed) ON huetix_coss.network_sources TO huetix_runtime;`)
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func Verify(ctx context.Context, db *sql.DB) error {
	var valid bool
	if db.QueryRowContext(ctx, `SELECT count(*)=3 AND has_column_privilege('huetix_coss.network_sources','sealed','UPDATE')
   AND NOT has_table_privilege('huetix_coss.network_sources','INSERT,DELETE')
   FROM huetix_coss.network_sources WHERE network IN ('ethereum','tron','ton')`).Scan(&valid) != nil || !valid {
		return ErrUnavailable
	}
	return nil
}

func New(db *sql.DB, key []byte) (*Store, error) {
	if db == nil || len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnavailable
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &Store{db: db, aead: aead}, nil
}
func purpose(name string, revision int64) []byte {
	return []byte("huetix/coss/provider/v1/" + name + "/" + strconv.FormatInt(revision, 10))
}

func (s *Store) Load(ctx context.Context, name string) (string, int64, error) {
	var sealed []byte
	var rev int64
	if s.db.QueryRowContext(ctx, `SELECT sealed,revision FROM huetix_coss.network_sources WHERE network=$1`, name).Scan(&sealed, &rev) != nil {
		return "", 0, ErrUnavailable
	}
	if rev == 0 && sealed == nil {
		return "", 0, nil
	}
	cleartext, err := s.aead.Open(nil, nil, sealed, purpose(name, rev))
	if err != nil || !Valid(name, string(cleartext)) {
		return "", 0, ErrUnavailable
	}
	return string(cleartext), rev, nil
}

func (s *Store) Revisions(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT network,revision FROM huetix_coss.network_sources`)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	m := make(map[string]int64, 3)
	for rows.Next() {
		var name string
		var rev int64
		if rows.Scan(&name, &rev) != nil {
			return nil, ErrUnavailable
		}
		m[name] = rev
	}
	if rows.Err() != nil || len(m) != 3 {
		return nil, ErrUnavailable
	}
	return m, nil
}

func (s *Store) Save(ctx context.Context, tx *sql.Tx, name, value string, rev int64) error {
	if name == BSC || !Valid(name, value) || rev < 0 || rev >= 9007199254740991 {
		return ErrInvalid
	}
	sealed := s.aead.Seal(nil, nil, []byte(value), purpose(name, rev+1))
	res, err := tx.ExecContext(ctx, `UPDATE huetix_coss.network_sources SET sealed=$3,revision=revision+1 WHERE network=$1 AND revision=$2`, name, rev, sealed)
	if err != nil {
		return ErrUnavailable
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ErrUnavailable
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

// An issuance transaction holds this read lock through commit. Swapping a
// provider invalidates old local proofs but never blocks historical replay.
func Current(ctx context.Context, tx *sql.Tx, name string, revision int64) (bool, error) {
	var current int64
	if tx.QueryRowContext(ctx, `SELECT revision FROM huetix_coss.network_sources WHERE network=$1 FOR SHARE`, name).Scan(&current) != nil {
		return false, ErrUnavailable
	}
	return current > 0 && current == revision, nil
}
