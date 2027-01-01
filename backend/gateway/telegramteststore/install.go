package telegramteststore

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

const grants = `
GRANT SELECT,INSERT,UPDATE,DELETE ON huetix_notify.test_bot_admission,huetix_notify.test_challenges TO {{role}};
`

// Install uses only the explicit installer, never ordinary startup or settings
// requests. Requires the compatible source addon, but does not turn it on.
func Install(ctx context.Context, db database.InstallTarget, role string) error {
	if !database.ValidInstallTarget(db) || role == "" || strings.IndexByte(role, 0) >= 0 {
		return errors.New("missing or invalid gateway notification role")
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, `SET LOCAL lock_timeout='1s'; SELECT pg_advisory_xact_lock(79544089313281)`); e != nil {
		return e
	}
	var safe, exists bool
	e = tx.QueryRowContext(ctx, `SELECT
	       (SELECT runtime_role=$1 FROM huetix_notify.capture_version WHERE singleton)
	       AND n.nspowner=current_user::regrole
	       AND NOT pg_has_role($1,current_user,'MEMBER')
	       AND NOT EXISTS (SELECT FROM pg_namespace ns WHERE ns.nspname NOT LIKE 'pg_%'
	                         AND ns.nspname<>'information_schema' AND has_schema_privilege($1,ns.oid,'CREATE'))
	       AND NOT has_database_privilege($1,current_database(),'CREATE')
	       AND NOT EXISTS (SELECT FROM pg_roles WHERE
	             (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication) AND pg_has_role($1,oid,'MEMBER')),
	       to_regclass('huetix_notify.test_store_version') IS NOT NULL
	       FROM pg_namespace n WHERE n.nspname='huetix_notify'`, role).Scan(&safe, &exists)
	if e != nil {
		return e
	}
	if !safe {
		return errors.New("test storage requires the source addon owner and its restricted runtime role")
	}
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(schema+"\x00"+grants)))
	if exists {
		e = tx.QueryRowContext(ctx, `SELECT checksum=$1 AND runtime_role=$2 FROM huetix_notify.test_store_version WHERE singleton`, checksum, role).Scan(&safe)
		if e != nil {
			return e
		}
		if !safe {
			return errors.New("installed Telegram test schema version mismatch")
		}
	} else {
		if _, e = tx.ExecContext(ctx, schema); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_notify.test_store_version VALUES(true,$1,$2)`, checksum, role); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, strings.ReplaceAll(grants, "{{role}}", pgx.Identifier{role}.Sanitize())); e != nil {
			return e
		}
	}
	return tx.Commit()
}
