package telegramsettings

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

const settingsDDL = `
CREATE TABLE huetix_notify.project_settings_version (
 singleton boolean PRIMARY KEY CHECK(singleton),
 checksum text NOT NULL,
 runtime_role name NOT NULL
);
CREATE TABLE huetix_notify.project_settings (
 project_id text PRIMARY KEY CHECK (project_id ~ '^prj_[0-9a-f]{32}$'),
 revision bigint NOT NULL CHECK (revision>0),
 document jsonb NOT NULL CHECK (jsonb_typeof(document)='object' AND octet_length(document::text)<=16384)
);
CREATE TABLE huetix_notify.project_bot_secret (
 project_id text PRIMARY KEY REFERENCES huetix_notify.project_settings(project_id),
 bot_id bigint NOT NULL CHECK (bot_id BETWEEN 1 AND 4503599627370495),
 generation bigint NOT NULL CHECK (generation>0),
 sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 50 AND 173)
);
REVOKE ALL ON huetix_notify.project_settings_version,huetix_notify.project_settings,huetix_notify.project_bot_secret FROM PUBLIC;
`
const settingsGrants = `
GRANT SELECT,INSERT,UPDATE ON huetix_notify.project_settings TO {{role}};
GRANT SELECT,INSERT,UPDATE,DELETE ON huetix_notify.project_bot_secret TO {{role}};
`

var errPGCompatibility = errors.New("Telegram project settings require a compatible notification capture schema and its enrolled restricted runtime role")

// InstallPG is an explicit optional migration, never called by Load or Save.
// Run after the capture owner has installed capture's binding schema, with the
// same restricted owner and enrolled runtime role. Existing stock schemas are
// not modified and capture stays in its current OFF/ON state.
func InstallPG(ctx context.Context, db database.InstallTarget, runtimeRole string) error {
	if !database.ValidInstallTarget(db) || runtimeRole == "" || len(runtimeRole) > 63 || strings.ContainsRune(runtimeRole, 0) {
		return errPGCompatibility
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Same advisory lock as the notification capture installer.
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='1s'; SELECT pg_advisory_xact_lock(79544089313281)`); err != nil {
		return err
	}
	var ok bool
	var quotedRole string
	err = tx.QueryRowContext(ctx, `SELECT
   (SELECT count(*)=2 AND bool_and(nspowner=current_user::regrole) FROM pg_namespace WHERE nspname IN ('huetix_notify','huetix_m0'))
   AND (SELECT datdba=current_user::regrole FROM pg_database WHERE datname=current_database())
   AND $1::text <> current_user::text
   AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname=current_user AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication))
   AND NOT pg_has_role($1::name,current_user,'MEMBER')
   AND NOT EXISTS(SELECT FROM pg_roles WHERE (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication) AND pg_has_role($1::name,oid,'MEMBER'))
   AND NOT EXISTS(SELECT FROM pg_namespace WHERE nspname NOT LIKE 'pg_%' AND nspname <> 'information_schema' AND has_schema_privilege($1::name,oid,'CREATE'))
   AND NOT has_database_privilege($1::name,current_database(),'CREATE')
   AND COALESCE((SELECT runtime_role=$1::name FROM huetix_notify.capture_version WHERE singleton),false)
   AND has_table_privilege($1::name,'huetix_notify.project_bindings','SELECT')
   AND has_table_privilege($1::name,'huetix_notify.project_bindings','INSERT')
   AND has_table_privilege($1::name,'huetix_notify.project_bindings','DELETE'),
   quote_ident($1::text)`, runtimeRole).Scan(&ok, &quotedRole)
	if err != nil {
		return err
	}
	if !ok {
		return errPGCompatibility
	}
	var already bool
	if err = tx.QueryRowContext(ctx, `SELECT to_regclass('huetix_notify.project_settings_version') IS NOT NULL`).Scan(&already); err != nil {
		return err
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(settingsDDL+"\x00"+settingsGrants)))
	if already {
		if err = tx.QueryRowContext(ctx, `SELECT checksum=$1 AND runtime_role=$2 FROM huetix_notify.project_settings_version WHERE singleton`, sum, runtimeRole).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errPGCompatibility
		}
	} else {
		if _, err = tx.ExecContext(ctx, settingsDDL); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_notify.project_settings_version VALUES(true,$1,$2)`, sum, runtimeRole); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, strings.ReplaceAll(settingsGrants, "{{role}}", quotedRole)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
