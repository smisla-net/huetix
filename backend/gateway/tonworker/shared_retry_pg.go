package tonworker

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// pgSharedRetryStore is a concrete adapter for an explicitly provisioned
// optional operations table. Construction does not provision it or attach it
// to a worker. The expected database, login and deployment anchor are pinned
// by the operator independently of responses from this pool.
type pgSharedRetryStore struct {
	db       *sql.DB
	database string
	oid      uint32
	login    string
	anchor   [16]byte
}

var _ sharedRetryStore = (*pgSharedRetryStore)(nil)

var errPGSharedRetryUnavailable = errors.New("TON shared Retry-After storage unavailable")
var errPGSharedRetryRange = errors.New("TON shared Retry-After storage returned an invalid delay")

// SharedRetryScope contains the independently pinned enrollment values used
// by the explicit optional startup path. None are provider credentials.
type SharedRetryScope struct {
	Database, RuntimeRole string
	DatabaseOID           uint32
	Budget, Anchor        [16]byte
}

// NewWithPostgresSharedRetry mounts the store only for explicit stock opt-in.
// The first Worker admission checks actual PG authority before any source I/O.
func NewWithPostgresSharedRetry(db *sql.DB, source Source, scope SharedRetryScope) (*Worker, error) {
	if scope.Budget == scope.Anchor {
		return nil, errPGSharedRetryUnavailable
	}
	s, err := newPGSharedRetryStore(db, scope.Database, scope.DatabaseOID, scope.RuntimeRole, scope.Anchor)
	if err != nil {
		return nil, err
	}
	return newWithSharedRetry(db, source, sharedRetryBudget(scope.Budget), s)
}

func newPGSharedRetryStore(db *sql.DB, database string, oid uint32, login string, anchor [16]byte) (*pgSharedRetryStore, error) {
	if db == nil || database == "" || oid == 0 || login == "" || anchor == ([16]byte{}) {
		return nil, errPGSharedRetryUnavailable
	}
	return &pgSharedRetryStore{db: db, database: database, oid: oid, login: login, anchor: anchor}, nil
}

// Keep the temporary namespace explicitly last for relation and type lookup.
const pgSharedRetrySearchPath = `SET LOCAL search_path=pg_catalog, pg_temp`

// SQL contract: the migration owner, not the application, enrolls a budget
// (16-byte bytea PK), its immutable deployment_anchor (16-byte bytea) and an
// initially elapsed finite retry_until (timestamptz). Runtime receives only
// schema USAGE, SELECT and UPDATE(retry_until). There is no seed-on-read.
const pgSharedRetrySample = `WITH sample AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at)`
const pgSharedRetryAuthority = `
	g.budget_id=$1 AND g.deployment_anchor=$2
	AND pg_catalog.current_database()::pg_catalog.text=$3 AND current_user::pg_catalog.text=$4 AND session_user::pg_catalog.text=$4
	AND NOT pg_catalog.pg_is_in_recovery() AND pg_catalog.current_setting('default_transaction_read_only')='off'
	AND pg_catalog.current_setting('fsync')='on'
	AND EXISTS (SELECT FROM pg_catalog.pg_database d WHERE d.datname=pg_catalog.current_database()
	    AND d.oid::pg_catalog.int8=$5::pg_catalog.int8 AND NOT pg_catalog.pg_has_role(session_user,d.datdba,'MEMBER')
	    AND NOT pg_catalog.has_database_privilege(session_user,d.oid,'CREATE'))
	AND NOT EXISTS (SELECT FROM pg_catalog.pg_namespace n WHERE pg_catalog.left(n.nspname::pg_catalog.text,3)<>'pg_'
	    AND n.nspname<>'information_schema' AND pg_catalog.has_schema_privilege(session_user,n.oid,'CREATE'))
	AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles e WHERE ` + pgSharedRetryDisallowedRole + `
	    AND pg_catalog.pg_has_role(session_user,e.oid,'MEMBER'))
	AND COALESCE((` + pgSharedRetryCatalog + `$4` + pgSharedRetryCatalogObject + `),false)`
const pgSharedRetryValid = `pg_catalog.isfinite(g.retry_until) AND g.retry_until<=s.at+interval '24 hours'`
const pgSharedRetryRemaining = `CASE WHEN ` + pgSharedRetryValid + `
	THEN greatest(0, (extract(epoch FROM g.retry_until-s.at)*1000000)::pg_catalog.int8)
	ELSE -1 END`
const pgLoadSharedRetry = pgSharedRetrySample + `
	SELECT ` + pgSharedRetryRemaining + `
	FROM huetix_ton_ops.shared_retry_v1 AS g CROSS JOIN sample s WHERE ` + pgSharedRetryAuthority
const pgExtendSharedRetry = pgSharedRetrySample + `
	UPDATE huetix_ton_ops.shared_retry_v1 AS g
	SET retry_until=greatest(g.retry_until,s.at+$6::pg_catalog.int8*interval '1 microsecond')
	FROM sample s WHERE ` + pgSharedRetryAuthority + ` AND ` + pgSharedRetryValid + `
	RETURNING ` + pgSharedRetryRemaining

func pgSharedRetryDuration(micros int64) (time.Duration, error) {
	if micros < 0 || micros > maxSharedRetryDelay.Microseconds() {
		return 0, errPGSharedRetryRange
	}
	return time.Duration(micros) * time.Microsecond, nil
}

func (s *pgSharedRetryStore) LoadRemaining(ctx context.Context, budget sharedRetryBudget) (time.Duration, error) {
	if budget == (sharedRetryBudget{}) {
		return 0, errPGSharedRetryUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, sharedRetryStoreBudget)
	defer cancel()
	tx, err := s.db.BeginTx(bounded, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, errPGSharedRetryUnavailable
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(bounded, pgSharedRetrySearchPath); err != nil {
		return 0, errPGSharedRetryUnavailable
	}
	var micros int64
	err = tx.QueryRowContext(bounded, pgLoadSharedRetry, budget[:], s.anchor[:], s.database, s.login, int64(s.oid)).Scan(&micros)
	if err != nil || bounded.Err() != nil {
		return 0, errPGSharedRetryUnavailable
	}
	left, err := pgSharedRetryDuration(micros)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil || bounded.Err() != nil {
		return 0, errPGSharedRetryUnavailable
	}
	return left, nil
}

func (s *pgSharedRetryStore) ExtendRemaining(ctx context.Context, budget sharedRetryBudget, need time.Duration) (time.Duration, error) {
	if budget == (sharedRetryBudget{}) || need <= 0 || need > maxSharedRetryDelay {
		return 0, errPGSharedRetryUnavailable
	}
	// Round a positive nanosecond delay up, never below the provider's hold.
	micros := int64((need + time.Microsecond - 1) / time.Microsecond)
	bounded, cancel := context.WithTimeout(ctx, sharedRetryStoreBudget)
	defer cancel()
	tx, err := s.db.BeginTx(bounded, nil)
	if err != nil {
		return 0, errPGSharedRetryUnavailable
	}
	defer tx.Rollback()
	// Do not rely on a pool default that might acknowledge locally unflushed
	// WAL. This is not a guarantee of durability on an asynchronous standby.
	if _, err := tx.ExecContext(bounded, `SET LOCAL synchronous_commit=on; `+pgSharedRetrySearchPath); err != nil {
		return 0, errPGSharedRetryUnavailable
	}
	var result int64
	err = tx.QueryRowContext(bounded, pgExtendSharedRetry, budget[:], s.anchor[:], s.database, s.login, int64(s.oid), micros).Scan(&result)
	if err != nil || bounded.Err() != nil {
		return 0, errPGSharedRetryUnavailable
	}
	left, err := pgSharedRetryDuration(result)
	if err != nil {
		return 0, err
	}
	// No automatic retry/rebase of a relative request after unknown COMMIT.
	if err := tx.Commit(); err != nil || bounded.Err() != nil {
		return 0, errPGSharedRetryUnavailable
	}
	return left, nil
}
