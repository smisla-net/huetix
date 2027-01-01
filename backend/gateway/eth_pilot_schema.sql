
CREATE TABLE huetix_m0.evm_address_owners (
 address text PRIMARY KEY, project_id text NOT NULL REFERENCES huetix_m0.projects(id), UNIQUE(project_id,address)
);
INSERT INTO huetix_m0.evm_address_owners SELECT address,project_id FROM huetix_m0.recipients;
CREATE FUNCTION huetix_m0.assign_evm_address() RETURNS trigger LANGUAGE plpgsql AS $f$
DECLARE addr text;
BEGIN
 IF TG_TABLE_NAME='recipients' THEN addr=NEW.address; ELSE addr=NEW.recipient_hex; END IF;
 INSERT INTO huetix_m0.evm_address_owners(address,project_id) VALUES(addr,NEW.project_id) ON CONFLICT(address) DO NOTHING;
 IF NOT EXISTS(SELECT 1 FROM huetix_m0.evm_address_owners WHERE address=addr AND project_id=NEW.project_id) THEN
  RAISE EXCEPTION 'EVM address already assigned' USING ERRCODE='23505',CONSTRAINT='evm_address_historical_owner';
 END IF;
 RETURN NEW;
END $f$;
CREATE TRIGGER assign_bsc_address_owner BEFORE INSERT ON huetix_m0.recipients FOR EACH ROW EXECUTE FUNCTION huetix_m0.assign_evm_address();
-- Ethereum is appended after the deployed thirteen-step BSC/TON profile.
-- A recipient never changes owner, even if removed from the active project configuration.
CREATE TABLE huetix_m0.eth_recipients (
  recipient_hex text PRIMARY KEY CHECK (
    recipient_hex ~ '^0x[0-9a-f]{40}$' AND recipient_hex <> '0x0000000000000000000000000000000000000000'
  ),
  project_id text NOT NULL REFERENCES huetix_m0.projects(id),
  recipient_display text NOT NULL UNIQUE CHECK (recipient_display ~ '^0x[0-9a-fA-F]{40}$' AND lower(recipient_display)=recipient_hex),
  UNIQUE(project_id,recipient_hex),
  UNIQUE(project_id,recipient_hex,recipient_display)
);
ALTER TABLE huetix_m0.projects ADD COLUMN current_eth_recipient text,
  ADD FOREIGN KEY(id,current_eth_recipient) REFERENCES huetix_m0.eth_recipients(project_id,recipient_hex);
ALTER TABLE huetix_m0.callback_versions
  ADD COLUMN eth_profile text CHECK (eth_profile='epusdt-ethereum-v1'),
  ADD UNIQUE(project_id,version,eth_profile);
ALTER TABLE huetix_m0.projects ADD COLUMN eth_callback_version bigint,
  ADD FOREIGN KEY(id,eth_callback_version) REFERENCES huetix_m0.callback_versions(project_id,version);

ALTER TABLE huetix_m0.orders
  ADD COLUMN eth_recipient_hex text,
  ADD COLUMN eth_recipient_display text,
  ADD COLUMN eth_start_height bigint,
  ADD COLUMN eth_rate numeric,
  ADD COLUMN eth_base numeric,
  ADD COLUMN eth_adjustment numeric,
  ADD COLUMN eth_amount numeric,
  ADD COLUMN eth_callback_profile text,
  ADD COLUMN eth_typed boolean GENERATED ALWAYS AS (method IN ('usdt.erc20')) STORED,
  ADD UNIQUE(trade_id,eth_typed),
  ADD UNIQUE(trade_id,project_id),
  ADD UNIQUE(trade_id,project_id,method,eth_recipient_hex,payable_raw),
  ADD UNIQUE(trade_id,project_id,method,eth_recipient_hex,payable_raw,expires_at),
  ADD FOREIGN KEY(project_id,eth_recipient_hex,eth_recipient_display)
    REFERENCES huetix_m0.eth_recipients(project_id,recipient_hex,recipient_display),
  ADD FOREIGN KEY(project_id,callback_version,eth_callback_profile)
    REFERENCES huetix_m0.callback_versions(project_id,version,eth_profile),
  ADD CONSTRAINT eth_order_terms CHECK (
    (NOT eth_typed AND eth_recipient_hex IS NULL AND eth_recipient_display IS NULL
      AND eth_start_height IS NULL AND eth_rate IS NULL AND eth_base IS NULL
      AND eth_adjustment IS NULL AND eth_amount IS NULL AND eth_callback_profile IS NULL)
    OR
    (eth_typed AND eth_recipient_hex IS NOT NULL AND eth_recipient_display IS NOT NULL
      AND eth_start_height IS NOT NULL AND eth_start_height>0
      AND eth_rate IS NOT NULL AND eth_rate>0 AND eth_rate<'Infinity'::numeric
      AND eth_base IS NOT NULL AND eth_base>=0.01 AND eth_base=trunc(eth_base,2)
      AND eth_adjustment IS NOT NULL AND eth_adjustment BETWEEN 0 AND 1 AND eth_adjustment=trunc(eth_adjustment,2)
      AND eth_amount IS NOT NULL AND eth_amount=eth_base+eth_adjustment
      AND payable_raw=eth_amount*1000000

      AND price_usd>=0.01 AND price_usd<'Infinity'::numeric AND price_usd=trunc(price_usd,2)
      AND (eth_base=0.01 OR (eth_base-0.005)*eth_rate<=price_usd)
      AND price_usd<(eth_base+0.005)*eth_rate
      AND eth_callback_profile IS NOT NULL AND eth_callback_profile='epusdt-ethereum-v1'
      AND amount_policy='ethereum-token-cent-allocation-v1'
      AND created_at=date_trunc('second',created_at)
      AND expires_at=created_at+interval '1200 seconds')
  );

-- Preserve the previously validated complete expression byte-for-byte as a
-- logical branch for existing rails. New Ethereum rows may not carry foreign terms.
DO $eth$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.orders'::regclass AND conname='m0_order_rail_shape_tron'
   AND contype='c' AND convalidated;
 IF NOT FOUND OR old_check NOT LIKE '%bsc.bnb%' OR old_check NOT LIKE '%usdc.bep20%'
   OR old_check NOT LIKE '%usdt.bep20%' OR old_check NOT LIKE '%ton.gram%'
   OR old_check NOT LIKE '%usdt.ton%' OR old_check NOT LIKE '%tron_typed%' OR old_check LIKE '%usdt.erc20%' THEN
   RAISE EXCEPTION 'expected validated thirteen-step order rail shape';
 END IF;
 ALTER TABLE huetix_m0.orders DROP CONSTRAINT m0_order_rail_shape_tron;
 EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_order_rail_shape_eth CHECK (
    (NOT eth_typed AND (%s))
    OR
    (eth_typed
      AND chain_id IS NULL AND token_contract IS NULL AND recipient IS NULL
      AND rate_usd_per_usdt IS NULL AND base_usdt IS NULL AND adjustment_usdt IS NULL
      AND payable_usdt IS NULL AND start_height IS NULL
      AND ton_owner_raw IS NULL AND ton_friendly IS NULL AND ton_memo IS NULL
      AND ton_rate_usd_per_asset IS NULL AND ton_payable_amount IS NULL
      AND ton_payment_contract IS NULL AND ton_payment_uri IS NULL
      AND ton_start_lt IS NULL AND ton_start_hash IS NULL
      AND ton_jetton_wallet_raw IS NULL AND ton_jetton_master_raw IS NULL
      AND tron_recipient_hex IS NULL AND bnb_callback_profile IS NULL AND usdc_watch_recipient IS NULL AND usdc_callback_profile IS NULL AND usdc_rate_usd_per_asset IS NULL
      AND usdc_base_amount IS NULL AND usdc_adjustment_amount IS NULL AND usdc_payable_amount IS NULL)
 )',old_check);
END $eth$;

CREATE TABLE huetix_m0.eth_amount_reservations (
  method text NOT NULL CHECK (method IN ('usdt.erc20')),
  recipient_hex text NOT NULL,
  payable_raw numeric NOT NULL,
  project_id text NOT NULL,
  trade_id text NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL,
  reserved_until timestamptz NOT NULL CHECK(reserved_until=expires_at+interval '30 minutes'),
  PRIMARY KEY(method,recipient_hex,payable_raw),
  FOREIGN KEY(trade_id,project_id,method,recipient_hex,payable_raw,expires_at)
    REFERENCES huetix_m0.orders(trade_id,project_id,method,eth_recipient_hex,payable_raw,expires_at)
);
CREATE INDEX m0_eth_amount_window ON huetix_m0.orders
  (method,eth_recipient_hex,payable_raw,created_at,expires_at) WHERE eth_typed;

CREATE TRIGGER assign_eth_address_owner BEFORE INSERT ON huetix_m0.eth_recipients FOR EACH ROW EXECUTE FUNCTION huetix_m0.assign_evm_address();
CREATE TABLE huetix_m0.eth_scan_watch (
 method text NOT NULL CHECK(method='usdt.erc20'), recipient_hex text NOT NULL REFERENCES huetix_m0.eth_recipients,
 start_height bigint NOT NULL CHECK(start_height>=0), cursor_height bigint NOT NULL CHECK(cursor_height>=start_height), cursor_hash text NOT NULL CHECK(cursor_hash ~ '^0x[0-9a-f]{64}$'),
 checked_at timestamptz, checked_epoch text, attempted_at timestamptz, latest_height bigint, latest_time bigint, finalized_height bigint, finalized_time bigint, held boolean NOT NULL DEFAULT false,
 PRIMARY KEY(method,recipient_hex)
);
CREATE TABLE huetix_m0.eth_inbox (
 network text NOT NULL CHECK(network='ethereum-mainnet'),tx_id text NOT NULL CHECK(tx_id ~ '^0x[0-9a-f]{64}$'),
 event_kind text NOT NULL CHECK(event_kind='erc20_log'),event_index integer NOT NULL CHECK(event_index>=0),
 method text NOT NULL CHECK(method='usdt.erc20'),contract text NOT NULL CHECK(contract='0xdac17f958d2ee523a2206206994597c13d831ec7'),
 sender text NOT NULL CHECK(sender ~ '^0x[0-9a-f]{40}$' AND sender<>'0x0000000000000000000000000000000000000000'),
 recipient_hex text NOT NULL CHECK(sender<>recipient_hex), amount_raw numeric NOT NULL CHECK(amount_raw>0 AND amount_raw=trunc(amount_raw) AND amount_raw<=115792089237316195423570985008687907853269984665640564039457584007913129639935),
 block_number bigint NOT NULL CHECK(block_number>0), block_time bigint NOT NULL CHECK(block_time>0),
 block_hash text NOT NULL CHECK(block_hash ~ '^0x[0-9a-f]{64}$'), tx_index bigint NOT NULL CHECK(tx_index>=0), log_index bigint NOT NULL CHECK(log_index>=0),
 PRIMARY KEY(network,tx_id,event_kind,event_index), FOREIGN KEY(method,recipient_hex) REFERENCES huetix_m0.eth_scan_watch
);
CREATE TRIGGER protect_eth_inbox BEFORE UPDATE OR DELETE ON huetix_m0.eth_inbox FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
ALTER TABLE huetix_m0.orders
  ADD FOREIGN KEY(method,eth_recipient_hex) REFERENCES huetix_m0.eth_scan_watch(method,recipient_hex);

ALTER TABLE huetix_m0.eth_inbox
  ADD UNIQUE(network,tx_id,event_kind,event_index,method,recipient_hex,amount_raw);

ALTER TABLE huetix_m0.payment_effects
  ADD COLUMN eth_network text,
  ADD COLUMN eth_tx_id text,
  ADD COLUMN eth_event_kind text,
  ADD COLUMN eth_event_index integer,
  ADD COLUMN eth_method text,
  ADD COLUMN eth_recipient_hex text,
  ADD COLUMN eth_raw numeric,
  ADD COLUMN eth_typed boolean GENERATED ALWAYS AS (eth_tx_id IS NOT NULL) STORED,
  ADD FOREIGN KEY(trade_id,eth_typed) REFERENCES huetix_m0.orders(trade_id,eth_typed),
  ADD UNIQUE(eth_network,eth_tx_id,eth_event_kind,eth_event_index),
  ADD FOREIGN KEY(eth_network,eth_tx_id,eth_event_kind,eth_event_index,eth_method,eth_recipient_hex,eth_raw)
    REFERENCES huetix_m0.eth_inbox(network,tx_id,event_kind,event_index,method,recipient_hex,amount_raw),
  ADD FOREIGN KEY(trade_id,project_id,eth_method,eth_recipient_hex,eth_raw)
    REFERENCES huetix_m0.orders(trade_id,project_id,method,eth_recipient_hex,payable_raw);

DO $eth$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.payment_effects'::regclass AND conname='m0_effect_rail_shape_tron'
   AND contype='c' AND convalidated;
 IF NOT FOUND OR old_check NOT LIKE '%tron_tx_id%' OR old_check NOT LIKE '%ton_tx_hash%' THEN
   RAISE EXCEPTION 'expected validated thirteen-step payment effect rail shape';
 END IF;
 ALTER TABLE huetix_m0.payment_effects DROP CONSTRAINT m0_effect_rail_shape_tron;
 EXECUTE format('ALTER TABLE huetix_m0.payment_effects ADD CONSTRAINT m0_effect_rail_shape_eth CHECK (
   (NOT eth_typed AND (%s)
     AND eth_network IS NULL AND eth_event_kind IS NULL AND eth_event_index IS NULL
     AND eth_method IS NULL AND eth_recipient_hex IS NULL AND eth_raw IS NULL)
   OR
   (eth_typed AND chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
     AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL
     AND tron_tx_id IS NULL AND bnb_tx_hash IS NULL AND bnb_recipient IS NULL AND bnb_raw_wei IS NULL
     AND eth_network IS NOT NULL AND eth_network=%L
     AND eth_event_kind IS NOT NULL AND eth_event_index IS NOT NULL AND eth_event_index>=0
     AND eth_method IS NOT NULL AND eth_recipient_hex IS NOT NULL AND eth_raw IS NOT NULL
     AND event_id=eth_network || '':'' || eth_tx_id || '':'' || eth_event_kind || '':'' || eth_event_index::text)
 )',old_check,'ethereum-mainnet');
END $eth$;

CREATE TABLE huetix_m0.eth_dispositions (
  network text NOT NULL,
  tx_id text NOT NULL,
  event_kind text NOT NULL,
  event_index integer NOT NULL,
  disposition text NOT NULL,
  project_id text NOT NULL REFERENCES huetix_m0.projects(id),
  trade_id text,
  FOREIGN KEY(trade_id,project_id) REFERENCES huetix_m0.orders(trade_id,project_id),
  paid_event_id text UNIQUE,
  PRIMARY KEY(network,tx_id,event_kind,event_index),
  FOREIGN KEY(network,tx_id,event_kind,event_index)
    REFERENCES huetix_m0.eth_inbox(network,tx_id,event_kind,event_index),
  FOREIGN KEY(paid_event_id,project_id,trade_id)
    REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
  CHECK ((disposition='booked' AND trade_id IS NOT NULL AND paid_event_id IS NOT NULL
     AND paid_event_id=network || ':' || tx_id || ':' || event_kind || ':' || event_index::text)
    OR (disposition IN ('cancelled','already_paid') AND trade_id IS NOT NULL AND paid_event_id IS NULL)
    OR (disposition IN ('unmatched','ambiguous','legacy_boundary') AND trade_id IS NULL AND paid_event_id IS NULL))
);
CREATE TRIGGER protect_eth_disposition BEFORE UPDATE OR DELETE ON huetix_m0.eth_dispositions
  FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
