package orderstore

import (
	"context"
	"database/sql"
	"strings"
)

const (
	legacyCallbackVersion            = `b.key_ref='project-callback' AND b.key_version=o.callback_version::text`
	legacyCallbackVersionDestination = `b.key_ref='project-callback' AND b.key_version=v.version::text AND b.destination=v.destination`
)

// Keep the legacy query independent of Workspace relations. An installation may
// have the stock rails schema without the optional link ledger or grants.
func invoiceCallbackV2Query(ctx context.Context, db *sql.DB, legacy, legacyBinding string) (string, error) {
	const capability = `SELECT count(*)=2
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE (n.nspname,c.relname) IN (('huetix_coss','link_contracts'),('huetix_m0','paylinks'))
 AND pg_catalog.has_schema_privilege(n.oid,'USAGE') AND pg_catalog.has_table_privilege(c.oid,'SELECT')`
	var supported bool
	if err := db.QueryRowContext(ctx, capability).Scan(&supported); err != nil {
		return "", err
	}
	return composeInvoiceCallbackV2Query(legacy, legacyBinding, supported)
}

func composeInvoiceCallbackV2Query(legacy, legacyBinding string, supported bool) (string, error) {
	if !supported {
		return legacy, nil
	}
	const outboxStart = `LEFT JOIN huetix_m0.callback_outbox b`
	if strings.Count(legacy, outboxStart) == 0 || strings.Count(legacy, outboxStart) != strings.Count(legacy, legacyBinding) {
		return "", ErrUnavailable
	}
	// The same immutable route binding used by the settlement overlay must
	// cover this already joined project/trade/effect. A V2 profile label alone
	// cannot turn a foreign or mismatched outbox row into callback evidence.
	const linkTables = `LEFT JOIN huetix_coss.link_contracts cv2 ON cv2.external_id=o.external_order_id
 LEFT JOIN huetix_m0.paylinks lv2 ON lv2.id=cv2.link_id
 `
	const v2Binding = `b.key_ref='huetix-paylink-v2' AND octet_length(b.signed_body)>0
  AND (b.key_version,b.destination)=(cv2.key_version,cv2.destination)
  AND lv2.details->>'format'='huetix-paylink-v2'
  AND coalesce(lv2.routes->>lv2.selected_method,lv2.project_id)=o.project_id
  AND lv2.selected_method=o.method AND lv2.selected_amount::numeric=o.price_usd
  AND (lv2.trade_id IS NULL OR lv2.trade_id=o.trade_id)
  AND ((lv2.fixed_amount IS NULL AND cv2.quote IS NULL)
    OR (lv2.fixed_amount=lv2.selected_amount AND cv2.quote->>'usd'=lv2.fixed_amount))`
	query := strings.ReplaceAll(legacy, outboxStart, linkTables+outboxStart)
	return strings.ReplaceAll(query, legacyBinding, "(((lv2.id IS NULL OR (lv2.project_id<>o.project_id AND NOT EXISTS(SELECT FROM jsonb_each_text(lv2.routes) r WHERE r.value=o.project_id))) AND "+legacyBinding+") OR ("+v2Binding+"))"), nil
}
