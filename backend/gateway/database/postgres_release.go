package database

import (
	"errors"
	"strings"
)

// SupportedPostgreSQL18SQL is used by Installed connection and catalog checks.
// server_version_num bounds the major and minimum minor. The release token in
// server_version also has to agree, allowing a package annotation after a
// space while excluding prerelease version tokens.
const SupportedPostgreSQL18SQL = `(
 pg_catalog.current_setting('server_version_num')::pg_catalog.int4 >= 180006
 AND pg_catalog.current_setting('server_version_num')::pg_catalog.int4 < 190000
 AND pg_catalog.split_part(pg_catalog.current_setting('server_version'), ' ', 1) COLLATE pg_catalog."C"
   = '18.' || (pg_catalog.current_setting('server_version_num')::pg_catalog.int4 - 180000)::pg_catalog.text
)`

// WithPostgreSQL18Admission changes the version check only at execution.
// Existing installations verify the checksum of the original migration text.
func (step Step) WithPostgreSQL18Admission() Step {
	step.postgres18Admission = true
	return step
}

func (step Step) executionDDL() (string, error) {
	if !step.postgres18Admission {
		return step.DDL, nil
	}
	const original = "pg_catalog.current_setting('server_version_num')<>'180006'"
	if step.Name != "fixed-fiat-manual-common-v2" || strings.Count(step.DDL, original) != 1 {
		return "", errors.New("migration is missing its exact PostgreSQL admission guard")
	}
	return strings.Replace(step.DDL, original, "NOT "+SupportedPostgreSQL18SQL, 1), nil
}
