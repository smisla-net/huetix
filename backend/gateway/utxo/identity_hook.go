package utxo

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed install.sql
var identityInstallSQL string

//go:embed identity_hook.sql
var identityHookSQL string

var errIdentityHook = errors.New("UTXO order identity registry does not match the Installed installation")

func identityHookBody() (string, bool) {
	// Compare pg_proc.prosrc to the shipped DDL, without taking any expected
	// checksums or identifiers from the database being checked.
	_, tail, ok := strings.Cut(identityInstallSQL, " AS $claim$")
	if !ok {
		return "", false
	}
	body, _, ok := strings.Cut(tail, "$claim$;")
	return body, ok && body != ""
}

// IdentityHookCatalog supplies the exact Installed registry guard and the body to
// bind into it. The caller must require a row and measure the Installed fingerprint,
// excluding only the returned OID, within the same SQL statement.
func IdentityHookCatalog(invoiceHookSelected bool) (query, body string, ok bool) {
	body, ok = identityHookBody()
	const arg = "$1::pg_catalog.text"
	const version = "__SUPPORTED_POSTGRESQL_RELEASE__"
	if !ok || strings.Count(identityHookSQL, arg) != 1 || strings.Count(identityHookSQL, version) != 1 {
		return "", "", false
	}
	query = strings.Replace(identityHookSQL, version, database.SupportedPostgreSQL18SQL, 1)
	switch {
	case invoiceHookSelected:
		query = strings.Replace(query, arg, "$4::pg_catalog.text", 1)
	default:
		query = strings.Replace(query, arg, "$3::pg_catalog.text", 1)
	}
	return query, body, true
}

// CheckIdentityBackfill detects a restored or incomplete registry before the
// first order write. Keep the scan out of per-request profile rechecks.
func CheckIdentityBackfill(ctx context.Context, tx *sql.Tx) error {
	const query = `
SELECT NOT EXISTS (
 SELECT FROM huetix_m0.orders o
 WHERE NOT EXISTS (
  SELECT FROM huetix_utxo.identities i
  WHERE i.trade_id=o.trade_id AND i.project_id=o.project_id
    AND i.external_order_id=o.external_order_id AND i.method='existing'
 )
) AND NOT EXISTS (
 SELECT FROM huetix_utxo.identities i
 WHERE i.method='existing' AND NOT EXISTS (
  SELECT FROM huetix_m0.orders o WHERE o.trade_id=i.trade_id
    AND o.project_id=i.project_id AND o.external_order_id=i.external_order_id
 )
)`
	var complete bool
	if err := tx.QueryRowContext(ctx, query).Scan(&complete); err != nil || !complete {
		return errIdentityHook
	}
	return nil
}
