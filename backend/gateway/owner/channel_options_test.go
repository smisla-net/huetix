package owner

import (
	"strings"
	"testing"
)

func TestQueueSeparateRecipientsPostgres(t *testing.T) {
	ctx := t.Context()
	db := isolatedDashboardPostgres(t, ctx)
	seed := SchemaSQL + `
 CREATE SCHEMA huetix_coss;
 CREATE SCHEMA huetix_utxo;
 CREATE TABLE huetix_m0.orders (project_id text, trade_id text,created_at timestamptz,status text);
 CREATE TABLE huetix_utxo.invoices (project_id text,trade_id text,created_at timestamptz);
 CREATE TABLE huetix_utxo.callback_outbox (trade_id text);
 ` + strings.ReplaceAll(WorkspaceSchema, "TO huetix_runtime", "TO CURRENT_USER") + `
 INSERT INTO huetix_coss.preferences(scope,section,revision,settings,sealed) VALUES
 ('shop','telegram',2,'{"chat":"111","recipients":["222"],"created":true}',decode('01','hex'));
 INSERT INTO huetix_m0.orders VALUES ('shop','one',clock_timestamp(),'waiting');
 `
	for _, sql := range []string{seed, queueBotEvents, `UPDATE huetix_coss.telegram_queue SET sent=now() WHERE target='111'`, queueBotEvents} {
		if _, err := db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var delivered, pending int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE sent IS NOT NULL AND target='111'),count(*) FILTER(WHERE sent IS NULL AND target='222') FROM huetix_coss.telegram_queue`).Scan(&delivered, &pending); err != nil || delivered != 1 || pending != 1 {
		t.Fatal(delivered, pending, err)
	}
}
