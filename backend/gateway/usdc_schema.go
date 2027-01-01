package gateway

import "github.com/smisla-net/huetix/backend/gateway/database"

// USDCMigration adds BSC USDC observation storage. USDCRuntimeMigrations
// selects it together with USDCIssuanceMigration when the USDC schema is enabled.
// Keep the installed migration payload unchanged.
func USDCMigration() database.Step {
	return database.Step{Name: "bsc-usdc", DDL: bscUSDCSchema, Grants: bscUSDCGrants}
}

const bscUSDCSchema = `
CREATE TABLE huetix_m0.usdc_scan_cursors (
  recipient text PRIMARY KEY,
  project_id text NOT NULL,
  start_height bigint NOT NULL CHECK (start_height > 0),
  height bigint NOT NULL CHECK (height >= start_height-1),
  block_hash text NOT NULL CHECK (block_hash ~ '^0x[0-9a-f]{64}$' AND block_hash <> ('0x' || repeat('0',64))),
  block_time bigint NOT NULL CHECK (block_time > 0),
  checked boolean NOT NULL DEFAULT false,
  incident boolean NOT NULL DEFAULT false,
  UNIQUE(project_id,recipient),
  FOREIGN KEY(project_id,recipient) REFERENCES huetix_m0.recipients(project_id,address)
);
CREATE INDEX m0_usdc_cursor_due ON huetix_m0.usdc_scan_cursors(height,recipient) WHERE NOT incident;

-- Staged observations are not stock USDT settlement input. Integration must
-- explicitly arbitrate this canonical key with the old inbox before enabling
-- simultaneous writers and using it to create a shared payment effect.
CREATE TABLE huetix_m0.usdc_inbox (
  chain_id bigint NOT NULL CHECK (chain_id=56),
  tx_hash text NOT NULL CHECK (tx_hash ~ '^0x[0-9a-f]{64}$' AND tx_hash <> ('0x' || repeat('0',64))),
  ordinal bigint NOT NULL CHECK (ordinal BETWEEN 0 AND 4294967295),
  event_id text NOT NULL UNIQUE CHECK (event_id ~ '^[0-9a-f]{64}$'),
  contract text NOT NULL CHECK (contract='0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d'),
  topics jsonb NOT NULL CHECK (jsonb_typeof(topics)='array' AND jsonb_array_length(topics)=3),
  data text NOT NULL CHECK (data ~ '^0x[0-9a-f]{64}$'),
  sender text NOT NULL CHECK (sender ~ '^0x[0-9a-f]{40}$'),
  recipient text NOT NULL,
  project_id text NOT NULL,
  raw_amount numeric NOT NULL CHECK (raw_amount=trunc(raw_amount) AND raw_amount BETWEEN 0 AND
    115792089237316195423570985008687907853269984665640564039457584007913129639935),
  block_hash text NOT NULL CHECK (block_hash ~ '^0x[0-9a-f]{64}$' AND block_hash <> ('0x' || repeat('0',64))),
  block_height bigint NOT NULL CHECK (block_height > 0),
  block_time bigint NOT NULL CHECK (block_time > 0),
  tx_index bigint NOT NULL CHECK (tx_index >= 0),
  global_index bigint NOT NULL CHECK (global_index >= 0),
  incident boolean NOT NULL DEFAULT false,
  PRIMARY KEY(chain_id,tx_hash,ordinal),
  FOREIGN KEY(project_id,recipient) REFERENCES huetix_m0.usdc_scan_cursors(project_id,recipient)
);
CREATE INDEX m0_usdc_inbox_recipient_height ON huetix_m0.usdc_inbox(recipient,block_height);

CREATE TABLE huetix_m0.usdc_scan_incidents (
  recipient text NOT NULL REFERENCES huetix_m0.usdc_scan_cursors(recipient),
  cursor_height bigint NOT NULL CHECK (cursor_height >= 0),
  kind text NOT NULL CHECK (kind IN ('canonical_key_conflict','finalized_header_changed')),
  tx_hash text NOT NULL DEFAULT '',
  ordinal bigint NOT NULL DEFAULT -1,
  recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY(recipient,cursor_height,kind,tx_hash,ordinal)
);
`

const bscUSDCGrants = `
GRANT SELECT, INSERT ON huetix_m0.usdc_scan_cursors, huetix_m0.usdc_inbox,
    huetix_m0.usdc_scan_incidents TO {{runtime}};
GRANT UPDATE(height,block_hash,block_time,checked,incident)
    ON huetix_m0.usdc_scan_cursors TO {{runtime}};
GRANT UPDATE(incident) ON huetix_m0.usdc_inbox TO {{runtime}};
`
