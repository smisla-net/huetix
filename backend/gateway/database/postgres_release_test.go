package database

import (
	"strings"
	"testing"
)

func TestPostgreSQL18AdmissionPreservesMigrationLedgerSource(t *testing.T) {
	const guard = "pg_catalog.current_setting('server_version_num')<>'180006'"
	const name = "fixed-fiat-manual-common-v2"
	const ddl = "DO $$ BEGIN IF " + guard + " THEN RAISE EXCEPTION 'refused'; END IF; END $$;"
	step := (Step{Name: name, DDL: ddl}).WithPostgreSQL18Admission()
	applied, err := step.executionDDL()
	if err != nil {
		t.Fatal(err)
	}
	if step.DDL != ddl || strings.Replace(applied, "NOT "+SupportedPostgreSQL18SQL, guard, 1) != ddl {
		t.Fatal("migration changed outside the PostgreSQL admission guard")
	}
	for _, invalid := range []Step{
		{Name: name, DDL: ""},
		{Name: "different-migration", DDL: ddl},
		{Name: name, DDL: ddl + ddl},
	} {
		if _, err := invalid.WithPostgreSQL18Admission().executionDDL(); err == nil {
			t.Fatalf("accepted unexpected migration %q", invalid.Name)
		}
	}
}
