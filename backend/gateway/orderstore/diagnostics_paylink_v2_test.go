package orderstore

import (
	"strings"
	"testing"
)

func TestPayLinkV2DiagnosticCompositions(t *testing.T) {
	for _, q := range []struct {
		query, legacy string
		count         int
	}{
		{bnbInvoiceDiagnosticsSQL, legacyCallbackVersionDestination, 1},
		{tonInvoiceDiagnosticsSQL, legacyCallbackVersion, 1},
		{tronInvoiceDiagnosticsSQL, legacyCallbackVersion, 1},
		{ethereumTokenInvoiceDiagnosticsSQL, legacyCallbackVersion, 1},
		{ethereumNativeInvoiceDiagnosticsSQL + " UNION ALL " + ethereumDelegatedInvoiceDiagnosticsSQL, legacyCallbackVersionDestination, 2},
	} {
		old, err := composeInvoiceCallbackV2Query(q.query, q.legacy, false)
		if err != nil || old != q.query {
			t.Fatal("legacy diagnostics depend on optional Workspace tables")
		}
		next, err := composeInvoiceCallbackV2Query(q.query, q.legacy, true)
		if err != nil || strings.Count(next, "huetix_coss.link_contracts") != q.count || strings.Count(next, "lv2.id IS NULL") != q.count || strings.Count(next, "r.value=o.project_id") != q.count {
			t.Fatal("every selected evidence path needs one isolated V2 binding")
		}
	}
}

func TestPayLinkV2DiagnosticBindingMountedPG(t *testing.T) {
	ctx := t.Context()
	db := OpenIsolatedOrdersPostgres(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE diag_order (trade_id text,project_id text,external_order_id text,method text,price_usd numeric,callback_version bigint);
 CREATE TABLE huetix_m0.callback_outbox (event_id text,trade_id text,project_id text,key_ref text,key_version text,destination text,signed_body bytea);
 INSERT INTO diag_order VALUES('trade','project','paylink2:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','bsc.bnb',10.01,1);
 INSERT INTO huetix_m0.callback_outbox VALUES('event','trade','project','project-callback','1','https://legacy.example/notify',decode('a1','hex'));`)
	const diagnostic = `SELECT b.trade_id IS NOT NULL FROM diag_order o
 LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.trade_id,b.project_id)=('event',o.trade_id,o.project_id)
 AND ` + legacyCallbackVersion
	check := func(wanted bool) {
		t.Helper()
		query, err := invoiceCallbackV2Query(ctx, db, diagnostic, legacyCallbackVersion)
		if err != nil {
			t.Fatal(err)
		}
		var recognized bool
		if err := db.QueryRowContext(ctx, query).Scan(&recognized); err != nil || recognized != wanted {
			t.Fatalf("callback evidence=%t want %t: %v", recognized, wanted, err)
		}
	}
	check(true)
	exec(`CREATE SCHEMA huetix_coss;
 CREATE TABLE huetix_m0.paylinks (id text,project_id text,details jsonb,routes jsonb,selected_method text,selected_amount text,fixed_amount text,trade_id text);
 CREATE TABLE huetix_coss.link_contracts (link_id text,external_id text,key_version text,destination text,quote jsonb);
 INSERT INTO huetix_m0.paylinks VALUES('link','anchor','{"format":"huetix-paylink-v2"}','{"bsc.bnb":"project"}','bsc.bnb','10.01','10.01',NULL);
 INSERT INTO huetix_coss.link_contracts VALUES('link','paylink2:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','new','https://merchant.example/notify','{"usd":"10.01"}');`)
	check(false)
	exec(`UPDATE huetix_m0.paylinks SET routes='{"bsc.bnb":"other"}'`)
	check(true)
	exec(`UPDATE huetix_m0.paylinks SET routes='{"bsc.bnb":"project"}'`)
	exec(`UPDATE huetix_m0.callback_outbox SET key_ref='huetix-paylink-v2',key_version='new',destination='https://merchant.example/notify'`)
	check(true)
	exec(`UPDATE huetix_m0.paylinks SET trade_id='different-trade'`)
	check(false)
	exec(`UPDATE huetix_m0.paylinks SET trade_id='trade',routes='{"bsc.bnb":"foreign"}'`)
	check(false)
	exec(`UPDATE huetix_m0.paylinks SET routes='{"bsc.bnb":"project"}',selected_amount='10.02'`)
	check(false)
	exec(`UPDATE huetix_m0.paylinks SET selected_amount='10.01'; UPDATE huetix_m0.callback_outbox SET key_version='wrong'`)
	check(false)
	exec(`UPDATE huetix_m0.callback_outbox SET key_version='new',destination='https://different.example/notify'`)
	check(false)
	exec(`UPDATE huetix_m0.callback_outbox SET destination='https://merchant.example/notify'`)
	check(true)
	exec(`UPDATE diag_order SET external_order_id='ordinary'; UPDATE huetix_m0.callback_outbox SET key_ref='project-callback',key_version='1',destination='https://legacy.example/notify'`)
	check(true)
}
