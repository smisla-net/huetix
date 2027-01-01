// Package notificationcapture installs optional Telegram source hooks without
// altering any checksum or enabling another network's optional core schema.
package notificationcapture

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed schema.sql
var schema string

const triggerDDL = `
CREATE OR REPLACE TRIGGER project_notification_order AFTER INSERT ON huetix_m0.orders
FOR EACH ROW WHEN (current_user={{role_literal}} AND NEW.status='waiting') EXECUTE FUNCTION huetix_notify.capture_source();
DROP TRIGGER IF EXISTS project_notification_paid ON huetix_m0.payment_effects;
CREATE CONSTRAINT TRIGGER project_notification_paid AFTER INSERT ON huetix_m0.payment_effects DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW WHEN (current_user={{role_literal}}) EXECUTE FUNCTION huetix_notify.capture_source();`
const grants = `
GRANT USAGE ON SCHEMA huetix_notify TO {{role}};
GRANT SELECT ON huetix_notify.project_intents TO {{role}};
GRANT SELECT,INSERT,UPDATE,DELETE ON huetix_notify.project_bindings TO {{role}};`
const pause = `
DROP TRIGGER IF EXISTS project_notification_order ON huetix_m0.orders;
DROP TRIGGER IF EXISTS project_notification_paid ON huetix_m0.payment_effects;`

// Configure is called only by the explicit migration-role command, never by
// payment startup. Pause removes capture hooks without deleting obligations.
func Configure(ctx context.Context, db database.InstallTarget, role string, enabled bool, canonical []database.Step) error {
	if enabled {
		return configure(ctx, db, role, attachHooks, canonical)
	}
	return configure(ctx, db, role, pauseHooks, canonical)
}

// Prepare establishes the add-on schema and its installed receipt without
// installing, dropping, or locking the financial source triggers. A fresh
// database remains OFF; if capture was already active this does not change it.
func Prepare(ctx context.Context, db database.InstallTarget, role string, canonical []database.Step) error {
	return configure(ctx, db, role, preserveHooks, canonical)
}

type hookAction uint8

const (
	preserveHooks hookAction = iota
	pauseHooks
	attachHooks
)

func configure(ctx context.Context, db database.InstallTarget, role string, action hookAction, canonical []database.Step) error {
	if !database.ValidInstallTarget(db) || len(canonical) != 18 {
		return errors.New("unknown canonical network migration prefix")
	}
	if role == "" || strings.IndexByte(role, 0) >= 0 {
		return errors.New("missing or invalid gateway runtime role")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='1s'; SELECT pg_advisory_xact_lock(79544089313281)`); err != nil {
		return err
	}
	var ok, exists bool
	var literal string
	if err = tx.QueryRowContext(ctx, `SELECT
      (SELECT count(*) BETWEEN 16 AND 18 AND count(*)=max(version) AND min(version)=1 AND bool_and(runtime_role=$1)
         FROM huetix_m0.schema_migrations)
      AND (SELECT nspowner=current_user::regrole FROM pg_namespace WHERE nspname='huetix_m0')
      AND (SELECT datdba=current_user::regrole FROM pg_database WHERE datname=current_database())
      AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname=current_user AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication))
      AND NOT pg_has_role($1,current_user,'MEMBER')
      AND NOT EXISTS(SELECT FROM pg_namespace WHERE nspname NOT LIKE 'pg_%' AND nspname <> 'information_schema' AND has_schema_privilege($1,oid,'CREATE'))
      AND NOT has_database_privilege($1,current_database(),'CREATE')
      AND NOT EXISTS(SELECT FROM pg_roles WHERE (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication) AND pg_has_role($1,oid,'MEMBER')),
      to_regnamespace('huetix_notify') IS NOT NULL,quote_literal($1::text)`, role).Scan(&ok, &exists, &literal); err != nil {
		return err
	}
	if !ok {
		return errors.New("capture requires a verified 16–18 gateway schema, owner migrator and restricted installed runtime role")
	}
	rows, err := tx.QueryContext(ctx, `SELECT version,name,checksum FROM huetix_m0.schema_migrations ORDER BY version`)
	if err != nil {
		return err
	}
	index := 0
	for rows.Next() {
		var n int
		var name, digest string
		if err = rows.Scan(&n, &name, &digest); err != nil {
			rows.Close()
			return err
		}
		if index >= len(canonical) || n != index+1 || name != canonical[index].Name ||
			digest != fmt.Sprintf("%x", sha256.Sum256([]byte(canonical[index].DDL+"\x00"+canonical[index].Grants))) {
			rows.Close()
			return errors.New("installed network migration does not match canonical release history")
		}
		index++
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if index < 16 {
		return errors.New("insufficient network migration prefix")
	}
	if action == pauseHooks && !exists {
		return nil
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(schema+"\x00"+triggerDDL+"\x00"+grants)))
	if !exists {
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_notify.capture_version VALUES(true,$1,$2)`, sum, role); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, strings.ReplaceAll(grants, "{{role}}", pgx.Identifier{role}.Sanitize())); err != nil {
			return err
		}
	} else {
		if err = tx.QueryRowContext(ctx, `SELECT checksum=$1 AND runtime_role=$2
         AND (SELECT nspowner=current_user::regrole FROM pg_namespace WHERE nspname='huetix_notify')
         FROM huetix_notify.capture_version WHERE singleton`, sum, role).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("capture schema history or ownership mismatch")
		}
	}
	if action == preserveHooks {
		return tx.Commit()
	}
	ddl := pause
	if action == attachHooks {
		ddl = strings.ReplaceAll(triggerDDL, "{{role_literal}}", literal)
	}
	if _, err = tx.ExecContext(ctx, ddl); err != nil {
		return err
	}
	return tx.Commit()
}
