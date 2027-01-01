package gateway

// Appended after the five deployed BSC migrations; never change those checksums.
// Keep the existing order/effect/outbox keys and all old BSC rows untouched.
const tonSchema = `
CREATE TABLE huetix_m0.ton_owners (
  owner_raw text PRIMARY KEY CHECK (owner_raw ~ '^0:[0-9a-f]{64}$'),
  project_id text NOT NULL REFERENCES huetix_m0.projects(id),
  friendly text NOT NULL CHECK (friendly ~ '^[A-Za-z0-9_-]{48}$'),
  UNIQUE(project_id,owner_raw), UNIQUE(project_id,owner_raw,friendly)
);
ALTER TABLE huetix_m0.projects ADD COLUMN current_ton_owner_raw text,
  ADD FOREIGN KEY(id,current_ton_owner_raw) REFERENCES huetix_m0.ton_owners(project_id,owner_raw);
ALTER TABLE huetix_m0.callback_versions ADD COLUMN ton_profile text CHECK (ton_profile='epusdt-ton-memo-v1');

CREATE TABLE huetix_m0.ton_watch (
  network text NOT NULL DEFAULT 'ton-mainnet' CHECK (network='ton-mainnet'),
  account_raw text NOT NULL REFERENCES huetix_m0.ton_owners(owner_raw),
  last_lt numeric NOT NULL CHECK (last_lt>=0 AND last_lt=trunc(last_lt) AND last_lt<=18446744073709551615),
  last_hash bytea CHECK (octet_length(last_hash)=32),
  last_fingerprint bytea CHECK (octet_length(last_fingerprint)=32),
  mc_seqno bigint NOT NULL CHECK (mc_seqno BETWEEN 1 AND 4294967295),
  source_profile text NOT NULL CHECK (length(source_profile) BETWEEN 1 AND 100),
  checked_at timestamptz NOT NULL,
  receive_ready boolean NOT NULL DEFAULT false,
  source_state text NOT NULL DEFAULT 'verifying'
    CHECK (source_state IN ('verifying','ready','unsupported_wallet','provider_unavailable','source_gap','held')),
  incident boolean NOT NULL DEFAULT false,
  PRIMARY KEY(network,account_raw),
  CHECK ((last_lt=0)=(last_hash IS NULL) AND (last_hash IS NULL)=(last_fingerprint IS NULL))
);

CREATE TABLE huetix_m0.ton_backfill (
  network text NOT NULL, account_raw text NOT NULL,
  head_lt numeric NOT NULL CHECK(head_lt>0 AND head_lt=trunc(head_lt) AND head_lt<=18446744073709551615),
  head_hash bytea NOT NULL CHECK(octet_length(head_hash)=32),
  head_fingerprint bytea NOT NULL CHECK(octet_length(head_fingerprint)=32),
  pin_mc_seqno bigint NOT NULL CHECK(pin_mc_seqno BETWEEN 1 AND 4294967295),
  pin_at timestamptz NOT NULL,
  head_receive_ready boolean NOT NULL,
  next_lt numeric NOT NULL CHECK(next_lt>0 AND next_lt=trunc(next_lt) AND next_lt<=head_lt),
  next_hash bytea NOT NULL CHECK(octet_length(next_hash)=32),
  PRIMARY KEY(network,account_raw),
  FOREIGN KEY(network,account_raw) REFERENCES huetix_m0.ton_watch(network,account_raw)
);
ALTER TABLE huetix_m0.orders
  ALTER COLUMN chain_id DROP NOT NULL,
  ALTER COLUMN token_contract DROP NOT NULL,
  ALTER COLUMN recipient DROP NOT NULL,
  ALTER COLUMN rate_usd_per_usdt DROP NOT NULL,
  ALTER COLUMN payable_usdt DROP NOT NULL,
  ALTER COLUMN start_height DROP NOT NULL,
  ADD COLUMN method text NOT NULL DEFAULT 'usdt.bep20',
  ADD COLUMN ton_owner_raw text,
  ADD COLUMN ton_friendly text,
  ADD COLUMN ton_memo text UNIQUE,
  ADD COLUMN ton_rate_usd_per_asset numeric,
  ADD COLUMN ton_payable_amount numeric,
  ADD COLUMN ton_payment_contract text,
  ADD COLUMN ton_payment_uri text,
  ADD COLUMN ton_start_lt numeric,
  ADD COLUMN ton_start_hash bytea,
  ADD UNIQUE(trade_id,project_id,ton_owner_raw),
  ADD FOREIGN KEY(project_id,ton_owner_raw,ton_friendly) REFERENCES huetix_m0.ton_owners(project_id,owner_raw,friendly),
  ADD CONSTRAINT m0_order_rail_shape CHECK (
    (method='usdt.bep20'
      AND chain_id IS NOT NULL AND token_contract IS NOT NULL AND recipient IS NOT NULL
      AND rate_usd_per_usdt IS NOT NULL AND payable_usdt IS NOT NULL AND start_height IS NOT NULL
      AND ton_owner_raw IS NULL AND ton_friendly IS NULL AND ton_memo IS NULL AND ton_rate_usd_per_asset IS NULL
      AND ton_payable_amount IS NULL AND ton_payment_contract IS NULL AND ton_payment_uri IS NULL
      AND ton_start_lt IS NULL AND ton_start_hash IS NULL)
    OR
    (method='ton.gram' AND chain_id IS NULL AND token_contract IS NULL AND recipient IS NULL AND rate_usd_per_usdt IS NULL
      AND base_usdt IS NULL AND adjustment_usdt IS NULL AND payable_usdt IS NULL AND start_height IS NULL
      AND ton_owner_raw IS NOT NULL AND ton_friendly IS NOT NULL AND ton_friendly ~ '^[A-Za-z0-9_-]{48}$'
      AND ton_memo IS NOT NULL AND ton_memo ~ '^[1-9][0-9]{7}$'
      AND ton_rate_usd_per_asset IS NOT NULL AND ton_rate_usd_per_asset > 0
      AND ton_payable_amount IS NOT NULL AND ton_payable_amount * 1000000000 = payable_raw
      AND payable_raw <= 1329227995784915872903807060280344575
      AND amount_policy='ton-invoice-exact-v1'
      AND ton_payment_contract IS NOT NULL AND ton_payment_contract='ton-memo-v1'
      AND ton_payment_uri IS NOT NULL AND ton_payment_uri =
        'ton://transfer/' || ton_friendly || '?amount=' || trunc(payable_raw)::text || '&text=' || ton_memo
      AND ton_start_lt IS NOT NULL AND ton_start_lt>=0 AND ton_start_lt=trunc(ton_start_lt)
      AND ton_start_lt<=18446744073709551615 AND (ton_start_lt=0)=(ton_start_hash IS NULL)
      AND (ton_start_hash IS NULL OR octet_length(ton_start_hash)=32)
      AND created_at=date_trunc('second',created_at)
      AND expires_at=created_at+interval '1200 seconds')
  );

CREATE TABLE huetix_m0.ton_inbox (
  network text NOT NULL CHECK (network='ton-mainnet'),
  account_raw text NOT NULL,
  tx_hash bytea NOT NULL CHECK (octet_length(tx_hash)=32),
  lt numeric NOT NULL CHECK (lt>0 AND lt=trunc(lt) AND lt<=18446744073709551615),
  prev_lt numeric NOT NULL CHECK (prev_lt>=0 AND prev_lt=trunc(prev_lt) AND prev_lt<lt),
  prev_hash bytea CHECK (octet_length(prev_hash)=32),
  inbound_hash bytea CHECK (octet_length(inbound_hash)=32),
  tx_at timestamptz NOT NULL,
  mc_seqno bigint NOT NULL CHECK (mc_seqno BETWEEN 1 AND 4294967295),
  shard text NOT NULL,
  block_seqno bigint NOT NULL CHECK (block_seqno BETWEEN 1 AND 4294967295),
  raw_amount numeric CHECK (raw_amount>=0 AND raw_amount=trunc(raw_amount) AND raw_amount<=1329227995784915872903807060280344575),
  memo bytea CHECK (octet_length(memo)<=1024),
  mode text NOT NULL,
  review text NOT NULL,
  source_profile text NOT NULL,
  decoder_version text NOT NULL,
  fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),
  original jsonb NOT NULL CHECK (octet_length(original::text)<=262144),
  incident boolean NOT NULL DEFAULT false,
  PRIMARY KEY(network,account_raw,tx_hash), UNIQUE(network,account_raw,lt),
  FOREIGN KEY(network,account_raw) REFERENCES huetix_m0.ton_watch(network,account_raw),
  CHECK ((prev_lt=0)=(prev_hash IS NULL))
);
CREATE TABLE huetix_m0.ton_incidents (
  network text NOT NULL, account_raw text NOT NULL,
  tx_hash bytea NOT NULL CHECK (octet_length(tx_hash)=32),
  observed jsonb NOT NULL CHECK (octet_length(observed::text)<=262144),
  reason text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  UNIQUE(network,account_raw,tx_hash,reason),
  FOREIGN KEY(network,account_raw) REFERENCES huetix_m0.ton_watch(network,account_raw)
);
ALTER TABLE huetix_m0.payment_effects
  ALTER COLUMN chain_id DROP NOT NULL,
  ALTER COLUMN tx_hash DROP NOT NULL,
  ALTER COLUMN ordinal DROP NOT NULL,
  ADD COLUMN ton_network text,
  ADD COLUMN ton_account_raw text,
  ADD COLUMN ton_tx_hash bytea,
  ADD UNIQUE(ton_network,ton_account_raw,ton_tx_hash),
  ADD FOREIGN KEY(trade_id,project_id,ton_account_raw) REFERENCES huetix_m0.orders(trade_id,project_id,ton_owner_raw),
  ADD FOREIGN KEY(ton_network,ton_account_raw,ton_tx_hash) REFERENCES huetix_m0.ton_inbox(network,account_raw,tx_hash),
  ADD CONSTRAINT m0_effect_rail_shape CHECK (
    (chain_id IS NOT NULL AND tx_hash IS NOT NULL AND ordinal IS NOT NULL
      AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL)
    OR
    (chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
      AND ton_network='ton-mainnet' AND ton_network IS NOT NULL AND ton_account_raw IS NOT NULL AND ton_tx_hash IS NOT NULL)
  );
CREATE TABLE huetix_m0.ton_dispositions (
  network text NOT NULL, account_raw text NOT NULL, tx_hash bytea NOT NULL,
  disposition text NOT NULL CHECK (disposition IN ('booked','unmatched','invalid_execution','underpayment','overpayment','late','cancelled','already_paid','legacy_boundary','missing_memo')),
  project_id text, trade_id text, paid_event_id text UNIQUE,
  PRIMARY KEY(network,account_raw,tx_hash),
  FOREIGN KEY(network,account_raw,tx_hash) REFERENCES huetix_m0.ton_inbox(network,account_raw,tx_hash),
  FOREIGN KEY(paid_event_id,project_id,trade_id) REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
  CHECK ((disposition='booked')=(paid_event_id IS NOT NULL)),
  CHECK (paid_event_id IS NULL OR (project_id IS NOT NULL AND trade_id IS NOT NULL))
);
CREATE TRIGGER protect_ton_disposition BEFORE UPDATE OR DELETE ON huetix_m0.ton_dispositions
  FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
`

const tonGrants = `
GRANT UPDATE(current_ton_owner_raw) ON huetix_m0.projects TO {{runtime}};
GRANT SELECT,INSERT ON huetix_m0.ton_owners,huetix_m0.ton_watch,huetix_m0.ton_inbox,
  huetix_m0.ton_incidents,huetix_m0.ton_dispositions TO {{runtime}};
GRANT SELECT,INSERT,DELETE ON huetix_m0.ton_backfill TO {{runtime}};
GRANT UPDATE(next_lt,next_hash) ON huetix_m0.ton_backfill TO {{runtime}};
GRANT UPDATE(last_lt,last_hash,last_fingerprint,mc_seqno,checked_at,receive_ready,source_state,incident) ON huetix_m0.ton_watch TO {{runtime}};
GRANT UPDATE(incident) ON huetix_m0.ton_inbox TO {{runtime}};
`
