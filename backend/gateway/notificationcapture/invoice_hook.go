package notificationcapture

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

var (
	errInvoiceHookInstalled              = errors.New("installed project invoice-created hook does not match the qualified optional capture")
	errInvoiceHookInstalledCommitUnknown = errors.New("installed project invoice-created hook commit outcome unknown; inspect before another operation")
)

const invoiceHookDDL = `CREATE TRIGGER project_notification_order AFTER INSERT ON huetix_m0.orders
FOR EACH ROW WHEN (current_user={{role_literal}} AND NEW.status='waiting')
EXECUTE FUNCTION huetix_notify.capture_source()`

const invoiceHookDropDDL = `DROP TRIGGER project_notification_order ON huetix_m0.orders RESTRICT`

const invoiceHookDefinitionSQL = `'CREATE TRIGGER project_notification_order AFTER INSERT ON huetix_m0.orders FOR EACH ROW WHEN (((CURRENT_USER = '
 || pg_catalog.quote_literal(r.rolname::pg_catalog.text) || '::name) AND (new.status = ''waiting''::text))) EXECUTE FUNCTION huetix_notify.capture_source()'`

const paidHookDefinitionSQL = `'CREATE CONSTRAINT TRIGGER project_notification_paid AFTER INSERT ON huetix_m0.payment_effects DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN ((CURRENT_USER = '
 || pg_catalog.quote_literal(r.rolname::pg_catalog.text) || '::name)) EXECUTE FUNCTION huetix_notify.capture_source()'`

// captureSourceBodySHA fingerprints prosrc rather than the deparsed function
// wrapper. The checked-in source (including its newline boundaries) is the
// authority; neither a live checksum marker nor a live fingerprint chooses it.
func captureSourceBodySHA() (string, bool) {
	_, tail, ok := strings.Cut(schema, " AS $fn$")
	if !ok {
		return "", false
	}
	body, _, ok := strings.Cut(tail, "$fn$;")
	if !ok || body == "" {
		return "", false
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(body))), true
}

// CheckInvoiceCreatedHookInstalled recognizes only the existing optional Telegram
// invoice-created hook. An absent hook returns zero. A present drifted hook
// returns an error, never zero. A positive OID is an identity for the caller's
// SAME repeatable-read catalog snapshot, not a complete startup attestation.
// Keep every core guard and the original core fingerprint; only that specific
// protected OID (matched against pg_trigger.oid) can be projected out of the
// core trigger witness. No other
// trigger, on this or any other tracked relation, becomes optional.
func CheckInvoiceCreatedHookInstalled(ctx context.Context, tx *sql.Tx, runtimeRole string) (uint32, error) {
	body, ok := captureSourceBodySHA()
	if ctx == nil || tx == nil || runtimeRole == "" || !ok {
		return 0, errInvoiceHookInstalled
	}
	var oid int64
	var accepted bool
	if err := tx.QueryRowContext(ctx, invoiceCreatedHookInstalledSQL, runtimeRole, body).Scan(&oid, &accepted); err != nil ||
		!accepted || oid < 0 || oid > int64(^uint32(0)) {
		return 0, errInvoiceHookInstalled
	}
	return uint32(oid), nil
}

// This check is SELECT-only and uses no optional table data or newly granted
// privileges. Existing mandatory privileges are checked by the caller.
// The capture installer separately attests its private receipt as owner.
const invoiceCreatedHookInstalledSQL = `
WITH core AS (
 SELECT n.oid AS ns,n.nspowner AS owner,o.oid AS orders,
        (SELECT oid FROM pg_catalog.pg_class WHERE relnamespace=n.oid AND relname='payment_effects') AS effects
 FROM pg_catalog.pg_namespace n
 JOIN pg_catalog.pg_class o ON o.relnamespace=n.oid AND o.relname='orders'
 WHERE n.nspname='huetix_m0'
), hook AS (
 SELECT t.*,c.owner,c.effects
 FROM core c JOIN pg_catalog.pg_trigger t ON t.tgrelid=c.orders
 WHERE t.tgname='project_notification_order'
), ` + captureStorageInstalledCTEs + `, facts AS (
 SELECT t.oid
 FROM hook t
 JOIN pg_catalog.pg_roles own ON own.oid=t.owner
 JOIN pg_catalog.pg_roles r ON r.rolname=$1::pg_catalog.name AND r.oid<>t.owner
 JOIN pg_catalog.pg_proc p ON p.oid=t.tgfoid
 JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace AND n.nspname='huetix_notify' AND n.nspowner=t.owner
 JOIN pg_catalog.pg_language l ON l.oid=p.prolang AND l.lanname='plpgsql'
 JOIN pg_catalog.pg_attribute col ON col.attrelid=t.tgrelid AND col.attname='status' AND col.attnum>0 AND NOT col.attisdropped
 WHERE ` + database.SupportedPostgreSQL18SQL + `
   AND pg_catalog.current_setting('transaction_isolation')='repeatable read'
   AND current_user=session_user AND current_user IN (r.rolname,own.rolname)
   AND (current_user=own.rolname OR pg_catalog.current_setting('transaction_read_only')='on')
   AND own.rolcanlogin AND NOT (own.rolsuper OR own.rolcreatedb OR own.rolcreaterole OR own.rolreplication OR own.rolbypassrls)
   AND r.rolcanlogin AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members m WHERE m.member=own.oid OR r.oid IN (m.member,m.roleid))
   AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=5 AND t.tgconstraint=0 AND t.tgparentid=0
   AND t.tgconstrrelid=0 AND t.tgconstrindid=0 AND NOT t.tgdeferrable AND NOT t.tginitdeferred
   AND t.tgnargs=0 AND pg_catalog.octet_length(t.tgargs)=0 AND t.tgattr=''::pg_catalog.int2vector
   AND t.tgqual IS NOT NULL AND t.tgoldtable IS NULL AND t.tgnewtable IS NULL
   AND pg_catalog.pg_get_triggerdef(t.oid,false)=(` + invoiceHookDefinitionSQL + `)
   AND p.oid=pg_catalog.to_regprocedure('huetix_notify.capture_source()')
   AND p.proowner=t.owner AND p.prokind='f' AND p.prosecdef AND NOT p.proleakproof AND NOT p.proisstrict
   AND NOT p.proretset AND p.provolatile='v' AND p.proparallel='u' AND p.pronargs=0 AND p.provariadic=0
   AND p.proargdefaults IS NULL AND p.proallargtypes IS NULL AND p.proargnames IS NULL AND p.proargmodes IS NULL
   AND p.prorettype='pg_catalog.trigger'::pg_catalog.regtype AND p.prosupport=0
   AND p.proconfig=ARRAY['search_path=pg_catalog, pg_temp']::pg_catalog.text[]
   AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc,'UTF8')),'hex')=$2::pg_catalog.text
   AND (SELECT pg_catalog.count(*)=1 AND pg_catalog.bool_and(
         a.grantor=t.owner AND a.grantee=t.owner AND a.privilege_type='EXECUTE' AND NOT a.is_grantable)
        FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a)
   AND NOT pg_catalog.has_function_privilege(r.oid,p.oid,'EXECUTE,EXECUTE WITH GRANT OPTION')
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d WHERE d.refclassid='pg_catalog.pg_trigger'::pg_catalog.regclass AND d.refobjid=t.oid)
   AND (SELECT pg_catalog.count(*)=3 AND pg_catalog.count(*) FILTER (WHERE d.refclassid='pg_catalog.pg_proc'::pg_catalog.regclass
           AND d.refobjid=p.oid AND d.refobjsubid=0 AND d.deptype='n')=1
        AND pg_catalog.count(*) FILTER (WHERE d.refclassid='pg_catalog.pg_class'::pg_catalog.regclass
           AND d.refobjid=t.tgrelid AND d.refobjsubid=0 AND d.deptype='a')=1
        AND pg_catalog.count(*) FILTER (WHERE d.refclassid='pg_catalog.pg_class'::pg_catalog.regclass
           AND d.refobjid=t.tgrelid AND d.refobjsubid=col.attnum AND d.deptype='n')=1
        FROM pg_catalog.pg_depend d WHERE d.classid='pg_catalog.pg_trigger'::pg_catalog.regclass AND d.objid=t.oid AND d.objsubid=0)
` + captureStorageInstalledGuard + `
   AND EXISTS (SELECT FROM pg_catalog.pg_trigger paid WHERE paid.tgrelid=t.effects AND paid.tgname='project_notification_paid'
      AND paid.tgfoid=p.oid AND NOT paid.tgisinternal AND paid.tgenabled='O' AND paid.tgtype=5
      AND paid.tgconstraint<>0 AND paid.tgparentid=0 AND paid.tgdeferrable AND paid.tginitdeferred
      AND pg_catalog.pg_get_triggerdef(paid.oid,false)=(` + paidHookDefinitionSQL + `))
)
SELECT COALESCE((SELECT oid::pg_catalog.int8 FROM hook),0),
       NOT EXISTS(SELECT FROM hook) OR EXISTS(SELECT FROM facts)
`

// attachInvoiceCreatedInstalled and detachInvoiceCreatedInstalled are not wired to a
// binary or operator command. Only one exact, independently qualified hook
// can change; existing paid notifications and the backlog are not touched.
func attachInvoiceCreatedInstalled(ctx context.Context, db *sql.DB, runtimeRole string,
	verifyCore func(context.Context, *sql.Tx, uint32) error) error {
	return setInvoiceCreatedHookInstalled(ctx, db, runtimeRole, true, verifyCore)
}

func detachInvoiceCreatedInstalled(ctx context.Context, db *sql.DB, runtimeRole string,
	verifyCore func(context.Context, *sql.Tx, uint32) error) error {
	return setInvoiceCreatedHookInstalled(ctx, db, runtimeRole, false, verifyCore)
}

// setInvoiceCreatedHookInstalled shares one owner transaction and external writer
// fence for both reversible operations. verifyCore must check the same Installed
// OFF ledger, compiled pin, mandatory catalog and privileges, projecting only
// its snapshot-local exact hook OID. Uncertain COMMIT requires exact readback
// of the core plus hook state before another owner operation.
func setInvoiceCreatedHookInstalled(ctx context.Context, db *sql.DB, runtimeRole string, enabled bool,
	verifyCore func(context.Context, *sql.Tx, uint32) error) error {
	if ctx == nil || db == nil || runtimeRole == "" || verifyCore == nil {
		return errInvoiceHookInstalled
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return errInvoiceHookInstalled
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog, pg_temp; SET LOCAL lock_timeout='1s'; SELECT pg_catalog.pg_advisory_xact_lock(79544089313281)"); err != nil {
		return errInvoiceHookInstalled
	}
	var roleLiteral string
	var valid bool
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(schema+"\x00"+triggerDDL+"\x00"+grants)))
	if err := tx.QueryRowContext(ctx, invoiceCreatedAttachInstalledSQL, runtimeRole, checksum).Scan(&roleLiteral, &valid); err != nil || !valid {
		return errInvoiceHookInstalled
	}
	if _, err := tx.ExecContext(ctx, "LOCK TABLE huetix_m0.orders IN ACCESS EXCLUSIVE MODE NOWAIT; LOCK TABLE huetix_notify.project_bindings, huetix_notify.project_intents IN SHARE MODE NOWAIT"); err != nil {
		return errInvoiceHookInstalled
	}
	oid, err := CheckInvoiceCreatedHookInstalled(ctx, tx, runtimeRole)
	if err != nil || verifyCore(ctx, tx, oid) != nil {
		return errInvoiceHookInstalled
	}
	if (oid != 0) != enabled {
		ddl := invoiceHookDropDDL
		if enabled {
			ddl = strings.Replace(invoiceHookDDL, "{{role_literal}}", roleLiteral, 1)
		}
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return errInvoiceHookInstalled
		}
		oid, err = CheckInvoiceCreatedHookInstalled(ctx, tx, runtimeRole)
		if err != nil || (oid != 0) != enabled || verifyCore(ctx, tx, oid) != nil {
			return errInvoiceHookInstalled
		}
	}
	// pg_stat_activity observations can be cached inside this transaction.
	// Refresh the census; only the externally held role fence is admission.
	if _, err := tx.ExecContext(ctx, "SELECT pg_catalog.pg_stat_clear_snapshot()"); err != nil {
		return errInvoiceHookInstalled
	}
	var quiet bool
	if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
	 SELECT FROM pg_catalog.pg_stat_activity a WHERE a.datname=pg_catalog.current_database()
	   AND a.pid<>pg_catalog.pg_backend_pid())`).Scan(&quiet); err != nil || !quiet {
		return errInvoiceHookInstalled
	}
	if err := tx.Commit(); err != nil {
		return errInvoiceHookInstalledCommitUnknown
	}
	return nil
}

const invoiceCreatedAttachInstalledSQL = `
SELECT pg_catalog.quote_literal($1::pg_catalog.text),
 (current_user=session_user
   AND (SELECT nspowner=current_user::pg_catalog.regrole FROM pg_catalog.pg_namespace WHERE nspname='huetix_m0')
   AND (SELECT nspowner=current_user::pg_catalog.regrole FROM pg_catalog.pg_namespace WHERE nspname='huetix_notify')
   AND EXISTS (SELECT FROM pg_catalog.pg_roles r WHERE r.rolname=current_user AND r.rolcanlogin
     AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls))
   AND EXISTS (SELECT FROM pg_catalog.pg_roles r WHERE r.rolname=$1::pg_catalog.name AND r.rolcanlogin AND r.rolconnlimit=0
     AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls))
   AND EXISTS (SELECT FROM huetix_notify.capture_version WHERE singleton AND runtime_role=$1::pg_catalog.name AND checksum=$2::pg_catalog.text)
   AND (SELECT count(*)=22 AND max(version)=22 AND min(version)=1 AND bool_and(runtime_role=$1::pg_catalog.name)
        AND count(*) FILTER (WHERE version=22 AND name='fixed-fiat-manual-common-v2'
         AND checksum='57db21e2a2e971d632151a401f5d06f6f7764b490563e2a12265f53baaace977')=1
        FROM huetix_m0.schema_migrations)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_activity a
      WHERE a.datname=pg_catalog.current_database() AND a.pid<>pg_catalog.pg_backend_pid())
 ) IS TRUE
`
