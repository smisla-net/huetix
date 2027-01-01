package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// FactorSchema is applied by the Workspace installation migration runner. An
// inactive row preserves its revision to invalidate sessions across processes.
const FactorSchema = `
CREATE TABLE IF NOT EXISTS huetix_coss.owner_factor (
	username text PRIMARY KEY,
	revision bigint NOT NULL CHECK (revision > 0),
	secret bytea,
	password_hash text CHECK (octet_length(password_hash) = 60),
	last_step bigint NOT NULL,
	recovery_receipt bytea CHECK (octet_length(recovery_receipt)=16),
	recovery_hashes jsonb NOT NULL CHECK (jsonb_typeof(recovery_hashes) = 'array'),
	CHECK (
		(secret IS NULL AND last_step = -1 AND recovery_hashes = '[]'::jsonb) OR
		(secret IS NOT NULL AND last_step >= 0 AND jsonb_array_length(recovery_hashes) <= 10)
	)
);
GRANT SELECT,INSERT,UPDATE ON huetix_coss.owner_factor TO huetix_runtime;
`

type ownerFactor struct {
	revision        int64
	secret          []byte
	passwordHash    string
	lastStep        int64
	recoveryReceipt []byte
	recovery        []string
}

func (s *Service) readFactor(ctx context.Context, q ownerProjectQuery, lock bool) (ownerFactor, error) {
	stmt := `SELECT revision, secret, COALESCE(password_hash, ''), last_step, recovery_hashes, recovery_receipt FROM huetix_coss.owner_factor WHERE username=$1`
	if lock {
		stmt += ` FOR UPDATE`
	}
	var row ownerFactor
	var hashes []byte
	err := q.QueryRowContext(ctx, stmt, s.config.Username).Scan(&row.revision, &row.secret, &row.passwordHash, &row.lastStep, &hashes, &row.recoveryReceipt)
	if errors.Is(err, sql.ErrNoRows) {
		return ownerFactor{}, nil
	}
	if err != nil {
		return ownerFactor{}, err
	}
	if err = json.Unmarshal(hashes, &row.recovery); err != nil {
		return ownerFactor{}, err
	}
	return row, nil
}

func (s *Service) readFactorRevision(ctx context.Context, q ownerProjectQuery) (int64, error) {
	var revision int64
	err := q.QueryRowContext(ctx, `SELECT revision FROM huetix_coss.owner_factor WHERE username=$1`, s.config.Username).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

func (s *Service) factorPurpose() string {
	return "owner-factor-secret-v1\n" + s.config.Origin + "\n" + s.config.Username
}

// The caller holds the row lock and commits the modified replay state before
// issuing a session. Setting changes lock the same row and increment revision.
func (s *Service) verifyFactor(ctx context.Context, tx *sql.Tx, row ownerFactor, code string) error {
	if len(row.secret) == 0 || s.factor == nil {
		return errFactorDenied
	}
	seed, err := openFactor(s.factor, row.secret, s.factorPurpose())
	if err != nil || len(seed) != factorSeedSize {
		return errors.New("owner factor seed unavailable")
	}
	step, valid := factorStep(seed, code, time.Now(), row.lastStep)
	if valid {
		_, err = tx.ExecContext(ctx, `UPDATE huetix_coss.owner_factor SET last_step=$2 WHERE username=$1`, s.config.Username, step)
		return err
	}
	hash := recoveryDigest(code)
	if hash == "" {
		return errFactorDenied
	}
	for i, saved := range row.recovery {
		if saved == hash {
			row.recovery = append(row.recovery[:i], row.recovery[i+1:]...)
			remaining, err := json.Marshal(row.recovery)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE huetix_coss.owner_factor SET recovery_hashes=$2::jsonb WHERE username=$1`, s.config.Username, string(remaining))
			return err
		}
	}
	return errFactorDenied
}
