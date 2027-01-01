package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
)

// InstallTarget permits the existing database pool and the dedicated fresh
// installer session to run the same optional schema-only transactions.
type InstallTarget = migrationBeginner

// ValidInstallTarget rejects typed nils and arbitrary transaction adapters.
func ValidInstallTarget(db InstallTarget) bool {
	switch d := db.(type) {
	case *sql.DB:
		return d != nil
	case *sql.Conn:
		return d != nil
	}
	return false
}

// FreshInstalledTail is an already defined guarded installed-only migration
// boundary. Its prefix matches the preceding stock steps byte-for-byte.
type FreshInstalledTail struct {
	Steps  []Step
	Checks InstalledTailChecks
}

var (
	errFreshInstallProfile = errors.New("fresh schema installation refused: invalid ordered tail profile")
	errFreshInstallFence   = errors.New("fresh schema installation refused: dedicated database lock unavailable")
	errFreshInstallBase    = errors.New("fresh schema installation stopped at the base schema: inspect this target read-only; do not reapply")
	errFreshInstallEvents  = errors.New("fresh schema installation stopped at project events: inspect this target read-only; do not reapply")
	errFreshInstallFirst   = errors.New("fresh schema installation stopped at manual RUB setup: the base schema may be present; inspect read-only")
	errFreshInstallLast    = errors.New("fresh schema installation stopped at currency rule setup: inspect the committed ledger and projection read-only; do not reapply")
)

// MigrateFreshWithInstalledTails owns a dedicated, already admitted physical
// connection. The initial freshness guard is stock migration, not empty rows.
// Keep separate stock commits. An earlier committed prefix can survive later
// failure; this method never resumes or adopts a previously initialized target.
func MigrateFreshWithInstalledTails(ctx context.Context, conn *sql.Conn, runtimeRole string, base []Step, first, last FreshInstalledTail) error {
	return migrateFreshWithInstalledTails(ctx, conn, runtimeRole, base, first, last, nil, nil)
}

// MigrateFreshWithProjectEvents runs the stock project installers once on the
// very same locked session, after the base schema commits and before the first tail.
// Stages have their normal separate commits; no failed stage is retried.
func MigrateFreshWithProjectEvents(ctx context.Context, conn *sql.Conn, runtimeRole string, base []Step, first, last FreshInstalledTail, prepare func() error) error {
	if prepare == nil {
		return errFreshInstallProfile
	}
	return migrateFreshWithInstalledTails(ctx, conn, runtimeRole, base, first, last, prepare, nil)
}

// MigrateFreshWithUTXO installs the shared identity registry only after schema revision 22
// commits and while the original exclusive session fence is still held.
func MigrateFreshWithUTXO(ctx context.Context, conn *sql.Conn, runtimeRole string, base []Step, first, last FreshInstalledTail, install func(context.Context, *sql.Conn) error) error {
	if install == nil {
		return errFreshInstallProfile
	}
	return migrateFreshWithInstalledTails(ctx, conn, runtimeRole, base, first, last, nil, install)
}

func migrateFreshWithInstalledTails(ctx context.Context, conn *sql.Conn, runtimeRole string, base []Step, first, last FreshInstalledTail, prepare func() error, install func(context.Context, *sql.Conn) error) error {
	if conn == nil || runtimeRole == "" || len(base) != 16 || len(first.Steps) != 21 || len(last.Steps) != 22 {
		return errFreshInstallProfile
	}
	prev := base
	for _, tail := range []FreshInstalledTail{first, last} {
		for i, step := range prev {
			if step != tail.Steps[i] {
				return errFreshInstallProfile
			}
		}
		checks := tail.Checks
		if checks.BeforeLedger == nil || checks.Preflight == nil || checks.BeforeStep == nil || checks.BeforeCommit == nil {
			return errFreshInstallProfile
		}
		prev = tail.Steps
	}

	// The same session-level key survives each stock transaction commit.
	// Discard the physical backend even on unknown acquire or commit; a
	// connection with a session lock must never return to a pool.
	defer conn.Raw(func(any) error { return driver.ErrBadConn })
	var locked bool
	if conn.QueryRowContext(ctx, "SELECT pg_catalog.pg_try_advisory_lock($1)", migrationLockID).Scan(&locked) != nil || !locked {
		return errFreshInstallFence
	}
	if err := migrate(ctx, conn, runtimeRole, base, 0, nil, true); err != nil {
		return errFreshInstallBase
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return errFreshInstallEvents
		}
	}
	if err := migrate(ctx, conn, runtimeRole, first.Steps, len(base), &first.Checks, false); err != nil {
		return errFreshInstallFirst
	}
	if err := migrate(ctx, conn, runtimeRole, last.Steps, len(first.Steps), &last.Checks, false); err != nil {
		return errFreshInstallLast
	}
	if install != nil {
		return install(ctx, conn)
	}
	return nil
}
