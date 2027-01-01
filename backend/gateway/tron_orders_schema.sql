-- TRON is appended after the deployed twelve-step BSC/TON profile.
-- A recipient never changes owner, even if removed from the active project configuration.
CREATE TABLE huetix_m0.tron_recipients (
  recipient_hex text PRIMARY KEY CHECK (
    recipient_hex ~ '^41[0-9a-f]{40}$' AND recipient_hex <> '410000000000000000000000000000000000000000'
  ),
  project_id text NOT NULL REFERENCES huetix_m0.projects(id),
  recipient_base58 text NOT NULL UNIQUE CHECK (recipient_base58 ~ '^T[1-9A-HJ-NP-Za-km-z]{33}$'),
  UNIQUE(project_id,recipient_hex),
  UNIQUE(project_id,recipient_hex,recipient_base58)
);
ALTER TABLE huetix_m0.projects ADD COLUMN current_tron_recipient text,
  ADD FOREIGN KEY(id,current_tron_recipient) REFERENCES huetix_m0.tron_recipients(project_id,recipient_hex);
ALTER TABLE huetix_m0.callback_versions
  ADD COLUMN tron_profile text CHECK (tron_profile='epusdt-tron-amount-v1'),
  ADD UNIQUE(project_id,version,tron_profile);
ALTER TABLE huetix_m0.projects ADD COLUMN tron_callback_version bigint,
  ADD FOREIGN KEY(id,tron_callback_version) REFERENCES huetix_m0.callback_versions(project_id,version);

ALTER TABLE huetix_m0.orders
  ADD COLUMN tron_recipient_hex text,
  ADD COLUMN tron_recipient_base58 text,
  ADD COLUMN tron_start_height bigint,
  ADD COLUMN tron_rate numeric,
  ADD COLUMN tron_base numeric,
  ADD COLUMN tron_adjustment numeric,
  ADD COLUMN tron_amount numeric,
  ADD COLUMN tron_callback_profile text,
  ADD COLUMN tron_typed boolean GENERATED ALWAYS AS (method IN ('usdt.trc20','tron.trx')) STORED,
  ADD UNIQUE(trade_id,tron_typed),
  ADD UNIQUE(trade_id,project_id,method,tron_recipient_hex,payable_raw),
  ADD UNIQUE(trade_id,project_id,method,tron_recipient_hex,payable_raw,expires_at),
  ADD FOREIGN KEY(project_id,tron_recipient_hex,tron_recipient_base58)
    REFERENCES huetix_m0.tron_recipients(project_id,recipient_hex,recipient_base58),
  ADD FOREIGN KEY(project_id,callback_version,tron_callback_profile)
    REFERENCES huetix_m0.callback_versions(project_id,version,tron_profile),
  ADD CONSTRAINT tron_order_terms CHECK (
    (NOT tron_typed AND tron_recipient_hex IS NULL AND tron_recipient_base58 IS NULL
      AND tron_start_height IS NULL AND tron_rate IS NULL AND tron_base IS NULL
      AND tron_adjustment IS NULL AND tron_amount IS NULL AND tron_callback_profile IS NULL)
    OR
    (tron_typed AND tron_recipient_hex IS NOT NULL AND tron_recipient_base58 IS NOT NULL
      AND tron_start_height IS NOT NULL AND tron_start_height>0
      AND tron_rate IS NOT NULL AND tron_rate>0 AND tron_rate<'Infinity'::numeric
      AND tron_base IS NOT NULL AND tron_base>=0.01 AND tron_base=trunc(tron_base,2)
      AND tron_adjustment IS NOT NULL AND tron_adjustment BETWEEN 0 AND 1 AND tron_adjustment=trunc(tron_adjustment,2)
      AND tron_amount IS NOT NULL AND tron_amount=tron_base+tron_adjustment
      AND payable_raw=tron_amount*1000000
      AND (method<>'tron.trx' OR payable_raw<=9223372036854775807)
      AND price_usd>=0.01 AND price_usd<'Infinity'::numeric AND price_usd=trunc(price_usd,2)
      AND (tron_base=0.01 OR (tron_base-0.005)*tron_rate<=price_usd)
      AND price_usd<(tron_base+0.005)*tron_rate
      AND tron_callback_profile IS NOT NULL AND tron_callback_profile='epusdt-tron-amount-v1'
      AND amount_policy='tron-asset-cent-allocation-v1'
      AND created_at=date_trunc('milliseconds',created_at)
      AND expires_at=created_at+interval '1200 seconds')
  );

-- Preserve the previously validated complete expression byte-for-byte as a
-- logical branch for existing rails. New TRON rows may not carry foreign terms.
DO $tron$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.orders'::regclass AND conname='m0_order_rail_shape_v3_bnb'
   AND contype='c' AND convalidated;
 IF NOT FOUND OR old_check NOT LIKE '%bsc.bnb%' OR old_check NOT LIKE '%usdc.bep20%'
   OR old_check NOT LIKE '%usdt.bep20%' OR old_check NOT LIKE '%ton.gram%'
   OR old_check NOT LIKE '%usdt.ton%' OR old_check LIKE '%trc20%' THEN
   RAISE EXCEPTION 'expected validated twelve-step order rail shape';
 END IF;
 ALTER TABLE huetix_m0.orders DROP CONSTRAINT m0_order_rail_shape_v3_bnb;
 EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_order_rail_shape_tron CHECK (
    (NOT tron_typed AND (%s))
    OR
    (tron_typed
      AND chain_id IS NULL AND token_contract IS NULL AND recipient IS NULL
      AND rate_usd_per_usdt IS NULL AND base_usdt IS NULL AND adjustment_usdt IS NULL
      AND payable_usdt IS NULL AND start_height IS NULL
      AND ton_owner_raw IS NULL AND ton_friendly IS NULL AND ton_memo IS NULL
      AND ton_rate_usd_per_asset IS NULL AND ton_payable_amount IS NULL
      AND ton_payment_contract IS NULL AND ton_payment_uri IS NULL
      AND ton_start_lt IS NULL AND ton_start_hash IS NULL
      AND ton_jetton_wallet_raw IS NULL AND ton_jetton_master_raw IS NULL
      AND usdc_watch_recipient IS NULL AND usdc_callback_profile IS NULL AND usdc_rate_usd_per_asset IS NULL
      AND usdc_base_amount IS NULL AND usdc_adjustment_amount IS NULL AND usdc_payable_amount IS NULL)
 )',old_check);
END $tron$;

CREATE TABLE huetix_m0.tron_amount_reservations (
  method text NOT NULL CHECK (method IN ('usdt.trc20','tron.trx')),
  recipient_hex text NOT NULL,
  payable_raw numeric NOT NULL,
  project_id text NOT NULL,
  trade_id text NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL,
  PRIMARY KEY(method,recipient_hex,payable_raw),
  FOREIGN KEY(trade_id,project_id,method,recipient_hex,payable_raw,expires_at)
    REFERENCES huetix_m0.orders(trade_id,project_id,method,tron_recipient_hex,payable_raw,expires_at)
);
CREATE INDEX m0_tron_amount_window ON huetix_m0.orders
  (method,tron_recipient_hex,payable_raw,created_at,expires_at) WHERE tron_typed;
