package database

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"
)

// Set both DSNs to an isolated initially empty database. A prior completed
// identical run is also valid. The test never resets an existing database.
func TestSeparateRolesMigrationAndReconnect(t *testing.T) {
	migrationDSN, runtimeDSN := os.Getenv("HUETIX_SIMPLE_M0_MIGRATION_TEST_DSN"), os.Getenv("HUETIX_SIMPLE_M0_RUNTIME_TEST_DSN")
	if migrationDSN == "" || runtimeDSN == "" {
		t.Skip("requires an isolated PostgreSQL database and separate test principals")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	open := func(dsn string) *sql.DB {
		d, err := Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		return d
	}
	admin, run := open(migrationDSN), open(runtimeDSN)
	var role string
	if err := run.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	steps := []Step{{Name: "probe", DDL: "CREATE TABLE huetix_m0.probe(id integer PRIMARY KEY)",
		Grants: "GRANT SELECT, INSERT ON huetix_m0.probe TO {{runtime}}"}}
	if err := Migrate(ctx, admin, role, steps); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, admin, role, steps); err != nil {
		t.Fatal("idempotent migrate:", err)
	}
	if err := CheckRuntime(ctx, run, steps); err != nil {
		t.Fatal(err)
	}
	if _, err := run.ExecContext(ctx, "INSERT INTO huetix_m0.probe VALUES (1) ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	if _, err := run.ExecContext(ctx, "CREATE TABLE huetix_m0.unexpected(id integer)"); err == nil {
		t.Fatal("runtime had DDL authority")
	}
	if _, err := run.ExecContext(ctx, "DELETE FROM huetix_m0.schema_migrations"); err == nil {
		t.Fatal("runtime could change migration history")
	}
	if err := run.Close(); err != nil {
		t.Fatal(err)
	}
	run = open(runtimeDSN)
	var n int
	if err := run.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.probe WHERE id=1").Scan(&n); err != nil || n != 1 {
		t.Fatal("reopen", n, err)
	}
	steps[0].DDL += ";"
	if err := CheckRuntime(ctx, run, steps); err == nil {
		t.Fatal("runtime accepted a different same-length migration history")
	}
	if err := Migrate(ctx, admin, role, steps); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatal("accepted changed migration", err)
	}
}
