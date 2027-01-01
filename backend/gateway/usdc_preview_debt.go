package gateway

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

// USDCPreviewDebtMigration appends only to the explicitly selected full
// schema profile, after reviewing the backfill pause. The ordinary payment
// writer needs no new rights.
func USDCPreviewDebtMigration() database.Step {
	return database.Step{Name: "bsc-usdc-preview-debt", DDL: usdcPreviewDebtSchema, Grants: `
GRANT SELECT ON huetix_m0.usdc_preview_debt TO {{runtime}};`}
}

const usdcPreviewDebtSchema = `
-- Fence both possible writes before the same transaction backfills and arms
-- tracking. A timeout rolls back the whole append; no partial sidecar exists.
SET LOCAL lock_timeout = '3s';
LOCK TABLE huetix_m0.usdc_inbox IN SHARE ROW EXCLUSIVE MODE;
LOCK TABLE huetix_m0.settlement_results IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE huetix_m0.usdc_preview_debt (
 chain_id bigint NOT NULL CHECK(chain_id=56), tx_hash text NOT NULL, ordinal bigint NOT NULL,
 recipient text NOT NULL REFERENCES huetix_m0.usdc_scan_cursors(recipient),
 incident boolean NOT NULL,
 PRIMARY KEY(chain_id,tx_hash,ordinal),
 FOREIGN KEY(chain_id,tx_hash,ordinal) REFERENCES huetix_m0.usdc_inbox(chain_id,tx_hash,ordinal)
);
CREATE INDEX m0_usdc_preview_debt_actionable ON huetix_m0.usdc_preview_debt(recipient) WHERE NOT incident;

-- A shared key alone is not USDC evidence. Equate the complete staged and
-- canonical payload as the stock USDC post-COMMIT reconciliation does.
CREATE VIEW huetix_m0.usdc_preview_terminal AS
 SELECT u.chain_id,u.tx_hash,u.ordinal
 FROM huetix_m0.usdc_inbox u
 JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
 JOIN huetix_m0.settlement_results z USING(chain_id,tx_hash,ordinal)
 WHERE i.state='usdc_recorded'
   AND (i.contract,i.topics,i.data,i.sender,i.recipient,i.raw_amount,i.block_hash,
        i.block_height,i.block_time,i.tx_index,i.global_index)
      =(u.contract,u.topics,u.data,u.sender,u.recipient,u.raw_amount,u.block_hash,
        u.block_height,u.block_time,u.tx_index,u.global_index);

INSERT INTO huetix_m0.usdc_preview_debt(chain_id,tx_hash,ordinal,recipient,incident)
 SELECT u.chain_id,u.tx_hash,u.ordinal,u.recipient,u.incident
 FROM huetix_m0.usdc_inbox u
 WHERE NOT EXISTS (SELECT 1 FROM huetix_m0.usdc_preview_terminal terminal
   WHERE (terminal.chain_id,terminal.tx_hash,terminal.ordinal)=(u.chain_id,u.tx_hash,u.ordinal));

CREATE FUNCTION huetix_m0.usdc_preview_debt_stage() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $f$
BEGIN
 IF TG_OP='INSERT' THEN
   IF NOT EXISTS (SELECT 1 FROM huetix_m0.usdc_preview_terminal
     WHERE (chain_id,tx_hash,ordinal)=(NEW.chain_id,NEW.tx_hash,NEW.ordinal)) THEN
     INSERT INTO huetix_m0.usdc_preview_debt(chain_id,tx_hash,ordinal,recipient,incident)
       VALUES(NEW.chain_id,NEW.tx_hash,NEW.ordinal,NEW.recipient,NEW.incident);
   END IF;
 ELSE
   -- Quarantined unresolved evidence is retained; only the optional quota
   -- proof ignores it. Historical dispositions are never touched.
   UPDATE huetix_m0.usdc_preview_debt SET incident=NEW.incident
     WHERE (chain_id,tx_hash,ordinal)=(NEW.chain_id,NEW.tx_hash,NEW.ordinal);
 END IF;
 RETURN NULL;
END $f$;

CREATE FUNCTION huetix_m0.usdc_preview_debt_dispose() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $f$
BEGIN
 -- An indexed key miss also covers USDT and other non-USDC effects.
 -- Never modify canonical data, and only retire exact canonical USDC.
 DELETE FROM huetix_m0.usdc_preview_debt d
  WHERE (d.chain_id,d.tx_hash,d.ordinal)=(NEW.chain_id,NEW.tx_hash,NEW.ordinal)
  AND EXISTS (SELECT 1 FROM huetix_m0.usdc_preview_terminal AS terminal
    WHERE (terminal.chain_id,terminal.tx_hash,terminal.ordinal)=(NEW.chain_id,NEW.tx_hash,NEW.ordinal));
 RETURN NULL;
END $f$;
REVOKE ALL ON FUNCTION huetix_m0.usdc_preview_debt_stage() FROM PUBLIC;
REVOKE ALL ON FUNCTION huetix_m0.usdc_preview_debt_dispose() FROM PUBLIC;

CREATE TRIGGER m0_usdc_preview_debt_create AFTER INSERT ON huetix_m0.usdc_inbox
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.usdc_preview_debt_stage();
CREATE TRIGGER m0_usdc_preview_debt_incident AFTER UPDATE OF incident ON huetix_m0.usdc_inbox
 FOR EACH ROW WHEN (OLD.incident IS DISTINCT FROM NEW.incident) EXECUTE FUNCTION huetix_m0.usdc_preview_debt_stage();
CREATE TRIGGER m0_usdc_preview_debt_disposed AFTER INSERT ON huetix_m0.settlement_results
 FOR EACH ROW WHEN (NEW.chain_id=56) EXECUTE FUNCTION huetix_m0.usdc_preview_debt_dispose();
`

// USDCPreviewDebtIdle is a conservative read-only advisory check.
// Existing USDC catch-up/receipt verification are separate. Only non-incident
// watch scopes active in this process consume the shared budget. excluded is
// the worker's authoritative, current transient hold list, not buyer input.
// Never relax the predicate on error, capacity/timeout or missing schema.
func USDCPreviewDebtIdle(ctx context.Context, db *sql.DB, excluded []string) bool {
	if ctx == nil || db == nil || len(excluded) > 256 {
		return false
	}
	check, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	var idle bool
	err := db.QueryRowContext(check, `WITH scopes AS MATERIALIZED (
 SELECT recipient FROM huetix_m0.usdc_scan_cursors WHERE NOT incident ORDER BY height,recipient LIMIT 257
 ), scoped AS (
   SELECT recipient, recipient=ANY(coalesce($1::text[],'{}')) AS held FROM scopes
 )
 SELECT count(*) BETWEEN 1 AND 256 AND count(*) FILTER (WHERE NOT s.held)>0 AND NOT coalesce(bool_or(
   NOT s.held AND EXISTS (SELECT FROM huetix_m0.usdc_preview_debt d WHERE d.recipient=s.recipient AND NOT d.incident)
 ),false) FROM scoped s`, excluded).Scan(&idle)
	return err == nil && check.Err() == nil && idle
}
