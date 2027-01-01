// Package database opens PostgreSQL pools and applies the Huetix schema.
package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const schema = "huetix_m0"

// Open does not run DDL. A broken connection is replaced by database/sql.
func Open(ctx context.Context, dsn string) (*sql.DB, error) {
	db, _, err := open(ctx, dsn, false)
	return db, err
}

// OpenWithInitialProbeStatus uses the same startup connection as Open.
// Only the safe class is additional; the returned error has already been
// redacted. Callers must not infer acquisition vs Ping from this status.
func OpenWithInitialProbeStatus(ctx context.Context, dsn string) (*sql.DB, string, error) {
	return open(ctx, dsn, true)
}

func open(ctx context.Context, dsn string, classify bool) (*sql.DB, string, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, "configuration", errors.New("PostgreSQL DSN is required")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, "configuration", errors.New("invalid PostgreSQL connection configuration")
	}
	cfg.ConnectTimeout = 5 * time.Second
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	probe, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if err := db.PingContext(probe); err != nil {
		db.Close()
		kind := ""
		if classify {
			kind = ProbeErrorKind(err)
		}
		return nil, kind, errors.New("PostgreSQL unavailable")
	}
	return db, "", nil
}

// Step is an ordered, append-only schema change. Grants is trusted static SQL
// with {{runtime}} standing for the quoted application role.
type Step struct {
	Name   string
	DDL    string
	Grants string

	postgres18Admission bool
}

const unsafeRuntimeRole = `SELECT r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls
 OR has_database_privilege(r.oid, current_database(), 'CREATE')
 OR EXISTS (SELECT 1 FROM pg_namespace n WHERE n.nspname NOT LIKE 'pg_%'
   AND n.nspname <> 'information_schema' AND has_schema_privilege(r.oid,n.oid,'CREATE'))
 OR EXISTS (SELECT 1 FROM pg_roles elevated WHERE (elevated.rolsuper OR elevated.rolcreaterole
   OR elevated.rolcreatedb OR elevated.rolreplication OR elevated.rolbypassrls)
   AND pg_has_role(r.oid, elevated.oid, 'MEMBER'))
 FROM pg_roles r WHERE r.rolname=$1 AND r.rolcanlogin`

// Migrate is only called by the explicit migration command. On first adoption,
// require an empty application database so legacy obligations cannot be skipped.
func Migrate(ctx context.Context, db *sql.DB, runtimeRole string, steps []Step) error {
	return migrate(ctx, db, runtimeRole, steps, 0, nil, false)
}

// MigrateFresh requires a dedicated empty database. Even an exact previous
// installation must be rejected under the migration lock, before any grant.
func MigrateFresh(ctx context.Context, db *sql.DB, runtimeRole string, steps []Step) error {
	return migrate(ctx, db, runtimeRole, steps, 0, nil, true)
}

// MigrateOneFromInstalled applies one append-only successor to an already
// installed exact prefix, or verifies the exact already-installed successor.
// No predecessor steps are initialized or replayed. The installed count and
// every name/checksum/runtime role are checked under the migration lock.
func MigrateOneFromInstalled(ctx context.Context, db *sql.DB, runtimeRole string, steps []Step) error {
	if len(steps) < 2 {
		return errors.New("append migration requires an installed schema prefix")
	}
	return migrate(ctx, db, runtimeRole, steps, len(steps)-1, nil, false)
}

// InstalledTailChecks operate inside the existing advisory transaction. They
// never initialize a database or run on the ordinary migration paths.
// BeforeLedger verifies the relation before data from it is trusted. After
// every installed step is attested, Preflight runs once; BeforeStep runs only
// for each missing step; BeforeCommit checks both fresh and exact reruns.
// The caller/operator must fence concurrent writer and app startup through
// COMMIT. Backend census checks cannot enforce that external admission.
type InstalledTailChecks struct {
	BeforeLedger func(context.Context, *sql.Tx, string) error
	Preflight    func(context.Context, *sql.Tx, string, int) error
	BeforeStep   func(context.Context, *sql.Tx, string, int) error
	BeforeCommit func(context.Context, *sql.Tx, string, int) error
}

var ErrInstalledTailCommitOutcome = errors.New("append migration commit outcome unknown; inspect the installed schema before another operation")

// MigrateFromInstalledTail atomically appends a release's guarded ordered
// suffix to a known installed floor. Earlier bytes/grants are attestations,
// not a replay. Callers must supply all release-specific boundary checks.
func MigrateFromInstalledTail(ctx context.Context, db *sql.DB, runtimeRole string, steps []Step, minimumInstalled int, checks InstalledTailChecks) error {
	if db == nil || minimumInstalled < 1 || minimumInstalled >= len(steps) ||
		checks.BeforeLedger == nil || checks.Preflight == nil || checks.BeforeStep == nil || checks.BeforeCommit == nil {
		return errors.New("append window requires a known installed floor and exact release checks")
	}
	return migrate(ctx, db, runtimeRole, steps, minimumInstalled, &checks, false)
}

type migrationBeginner interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

const migrationLockID int64 = 0x48584d300001

func migrate(ctx context.Context, db migrationBeginner, runtimeRole string, steps []Step, minimumInstalled int, checks *InstalledTailChecks, freshOnly bool) error {
	if runtimeRole == "" || len(steps) == 0 {
		return errors.New("migration requires the application role and schema steps")
	}
	var options *sql.TxOptions
	if checks != nil {
		options = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if checks != nil {
		// Only the explicit tail path constrains the migration session.
		if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog, pg_temp; SET LOCAL lock_timeout TO '2s'"); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockID); err != nil {
		return err
	}
	var unsafe, sameOwner, exists bool
	if err := tx.QueryRowContext(ctx, unsafeRuntimeRole, runtimeRole).Scan(&unsafe); err != nil {
		return fmt.Errorf("inspect application role: %w", err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT pg_has_role($1,current_user,'MEMBER'), to_regnamespace($2) IS NOT NULL", runtimeRole, schema).Scan(&sameOwner, &exists); err != nil {
		return err
	}
	if freshOnly && exists {
		return errors.New("fresh installation requires an unused database")
	}
	if unsafe || sameOwner {
		return errors.New("application role must be separate from the migrator and have no DDL authority")
	}
	role := pgx.Identifier{runtimeRole}.Sanitize()
	if !exists {
		if minimumInstalled != 0 {
			return errors.New("append migration requires the exact installed predecessor")
		}
		var populated bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid
			WHERE n.nspname NOT LIKE 'pg_%' AND n.nspname <> 'information_schema'
			AND c.relkind IN ('r','p','v','m','f','S'))`).Scan(&populated)
		if err != nil {
			return err
		}
		if populated {
			return errors.New("Huetix requires a separate empty database or an explicit import of existing obligations")
		}
		if _, err := tx.ExecContext(ctx, `CREATE SCHEMA huetix_m0;
			REVOKE ALL ON SCHEMA huetix_m0 FROM PUBLIC;
			CREATE TABLE huetix_m0.schema_migrations (
				version integer PRIMARY KEY, name text NOT NULL UNIQUE,
				checksum text NOT NULL, runtime_role name NOT NULL)`); err != nil {
			return err
		}
	}
	if minimumInstalled == 0 {
		if _, err := tx.ExecContext(ctx, "GRANT USAGE ON SCHEMA huetix_m0 TO "+role+
			"; GRANT SELECT ON huetix_m0.schema_migrations TO "+role); err != nil {
			return err
		}
	}
	if checks != nil {
		if err := checks.BeforeLedger(ctx, tx, runtimeRole); err != nil {
			return err
		}
	}
	var count, highest int
	if err := tx.QueryRowContext(ctx, "SELECT count(*),coalesce(max(version),0) FROM huetix_m0.schema_migrations").Scan(&count, &highest); err != nil {
		return err
	}
	if count != highest || count > len(steps) {
		return errors.New("database schema history does not match this release")
	}
	if count < minimumInstalled {
		return errors.New("append migration requires the exact installed predecessor")
	}
	for i, step := range steps {
		checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(step.DDL+"\x00"+step.Grants)))
		version := i + 1
		if version <= count {
			var matches bool
			if err := tx.QueryRowContext(ctx, `SELECT name=$2 AND checksum=$3 AND runtime_role=$4
				FROM huetix_m0.schema_migrations WHERE version=$1`, version, step.Name, checksum, runtimeRole).Scan(&matches); err != nil {
				return err
			}
			if !matches {
				return fmt.Errorf("migration %d does not match installed history", version)
			}
			continue
		}
		if minimumInstalled != 0 {
			if err := checkInstalledRuntimeLedgerAccess(ctx, tx, runtimeRole); err != nil {
				return err
			}
		}
		if checks != nil {
			if version == count+1 {
				if err := checks.Preflight(ctx, tx, runtimeRole, count); err != nil {
					return err
				}
			}
			if err := checks.BeforeStep(ctx, tx, runtimeRole, version); err != nil {
				return err
			}
		}
		ddl, err := step.executionDDL()
		if err != nil {
			return fmt.Errorf("apply %s: %w", step.Name, err)
		}
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("apply %s: %w", step.Name, err)
		}
		if step.Grants != "" {
			if _, err := tx.ExecContext(ctx, strings.ReplaceAll(step.Grants, "{{runtime}}", role)); err != nil {
				return fmt.Errorf("grant %s: %w", step.Name, err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO huetix_m0.schema_migrations(version,name,checksum,runtime_role) VALUES ($1,$2,$3,$4)", version, step.Name, checksum, runtimeRole); err != nil {
			return err
		}
	}
	if minimumInstalled != 0 && count == len(steps) {
		if err := checkInstalledRuntimeLedgerAccess(ctx, tx, runtimeRole); err != nil {
			return err
		}
	}
	if checks == nil {
		return tx.Commit()
	}
	if count == len(steps) {
		if err := checks.Preflight(ctx, tx, runtimeRole, count); err != nil {
			return err
		}
	}
	if err := checkInstalledRuntimeLedgerAccess(ctx, tx, runtimeRole); err != nil {
		return err
	}
	if err := checks.BeforeCommit(ctx, tx, runtimeRole, len(steps)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return ErrInstalledTailCommitOutcome
	}
	return nil
}

// The installed-prefix mode must not repair predecessor authority, even on
// an exact idempotent rerun. Only the historical bootstrap path grants it.
func checkInstalledRuntimeLedgerAccess(ctx context.Context, tx *sql.Tx, runtimeRole string) error {
	var access bool
	err := tx.QueryRowContext(ctx, `SELECT
	    pg_catalog.has_schema_privilege($1::pg_catalog.name,'huetix_m0','USAGE')
	    AND pg_catalog.has_table_privilege($1::pg_catalog.name,'huetix_m0.schema_migrations','SELECT')`,
		runtimeRole).Scan(&access)
	if err != nil || !access {
		return errors.New("append migration requires existing runtime schema and ledger access")
	}
	return nil
}

func CheckRuntime(ctx context.Context, db *sql.DB, steps []Step) error {
	var role string
	if err := db.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		return err
	}
	var unsafe bool
	if err := db.QueryRowContext(ctx, unsafeRuntimeRole, role).Scan(&unsafe); err != nil {
		return err
	}
	if unsafe {
		return errors.New("Huetix requires a restricted database application role")
	}
	rows, err := db.QueryContext(ctx, "SELECT version, name, checksum, runtime_role FROM huetix_m0.schema_migrations ORDER BY version")
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var version int
		var name, checksum, installedRole string
		if err := rows.Scan(&version, &name, &checksum, &installedRole); err != nil {
			return err
		}
		if count >= len(steps) || installedRole != role || version != count+1 || name != steps[count].Name ||
			checksum != fmt.Sprintf("%x", sha256.Sum256([]byte(steps[count].DDL+"\x00"+steps[count].Grants))) {
			return errors.New("installed schema does not match this Huetix release")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count == 0 || count != len(steps) {
		return errors.New("required database migrations are missing for this Huetix release")
	}
	return nil
}
