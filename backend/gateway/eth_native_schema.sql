-- Schema 16 adds native ETH to the existing order identity. Applied token
-- migrations (14 and 15) remain unchanged, including every original term.
ALTER TABLE huetix_m0.orders
 ALTER COLUMN eth_typed SET EXPRESSION AS (method IN ('usdt.erc20','usdc.erc20','ethereum.eth'));
DO $native$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO STRICT old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.orders'::regclass AND conname='eth_order_terms' AND contype='c' AND convalidated;
 ALTER TABLE huetix_m0.orders DROP CONSTRAINT eth_order_terms;
 EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT eth_order_terms_native CHECK (
   (method<>%1$L AND (%2$s))
   OR
   (method=%1$L AND eth_recipient_hex IS NOT NULL AND eth_recipient_display IS NOT NULL
    AND eth_start_height IS NOT NULL AND eth_start_height>0
    AND eth_rate IS NOT NULL AND eth_rate>0 AND eth_rate<%3$L::numeric
    AND eth_base IS NOT NULL AND eth_base>=0.000001 AND eth_base=trunc(eth_base,6)
    AND eth_adjustment IS NOT NULL AND eth_adjustment BETWEEN 0 AND 0.000100 AND eth_adjustment=trunc(eth_adjustment,6)
    AND eth_amount IS NOT NULL AND eth_amount=eth_base+eth_adjustment
    AND payable_raw=eth_amount*1000000000000000000
    AND price_usd>=0.01 AND price_usd<%3$L::numeric AND price_usd=trunc(price_usd,2)
    AND (eth_base=0.000001 OR (eth_base-0.0000005)*eth_rate<=price_usd)
    AND price_usd<(eth_base+0.0000005)*eth_rate
    AND eth_callback_profile IS NOT NULL AND eth_callback_profile=%4$L
    AND amount_policy=%5$L AND quote_source_version=%6$L
    AND created_at=date_trunc(%7$L,created_at)
    AND expires_at=created_at+interval %8$L)
  )','ethereum.eth',old_check,'Infinity','epusdt-ethereum-v1','ethereum-native-micro-allocation-v1',
    'kraken-spot-eth-usd-eth-v1','second','1200 seconds');
END $native$;
ALTER TABLE huetix_m0.eth_amount_reservations
 DROP CONSTRAINT eth_amount_reservations_token_method,
 ADD CONSTRAINT eth_amount_reservations_ethereum_method CHECK (method IN ('usdt.erc20','usdc.erc20','ethereum.eth'));
ALTER TABLE huetix_m0.eth_scan_watch
 DROP CONSTRAINT eth_scan_watch_token_method,
 ADD CONSTRAINT eth_scan_watch_ethereum_method CHECK (method IN ('usdt.erc20','usdc.erc20','ethereum.eth')),
 ADD COLUMN native_code_checked_at timestamptz,
 ADD COLUMN native_code_epoch text,
 ADD COLUMN native_code_attempted_at timestamptz,
 ADD COLUMN native_cursor_time bigint CHECK(native_cursor_time>0),
 ADD CONSTRAINT eth_native_enrollment_shape CHECK ((native_code_checked_at IS NULL)=(native_code_epoch IS NULL)
    AND (method='ethereum.eth' OR (native_code_checked_at IS NULL AND native_code_attempted_at IS NULL AND native_cursor_time IS NULL)));
CREATE TABLE huetix_m0.eth_native_inbox (
 tx_id text PRIMARY KEY CHECK (tx_id~'^0x[0-9a-f]{64}$' AND tx_id<>'0x'||repeat('0',64)),
 method text GENERATED ALWAYS AS ('ethereum.eth'::text) STORED,
 sender text NOT NULL CHECK(sender~'^0x[0-9a-f]{40}$' AND sender<>('0x'||repeat('0',40))),
 recipient_hex text NOT NULL,
 amount_raw numeric NOT NULL CHECK(amount_raw>0 AND amount_raw=trunc(amount_raw) AND amount_raw<=115792089237316195423570985008687907853269984665640564039457584007913129639935),
 block_number bigint NOT NULL CHECK(block_number>0),
 block_time bigint NOT NULL CHECK(block_time>0),
 block_hash text NOT NULL CHECK(block_hash~'^0x[0-9a-f]{64}$'),
 tx_index bigint NOT NULL CHECK(tx_index>=0),
 tx_type bigint NOT NULL, gas_limit bigint NOT NULL, gas_used bigint NOT NULL,
 disposition text NOT NULL, reason text NOT NULL CHECK(length(reason)<=96),
 verified boolean GENERATED ALWAYS AS(disposition='verified') STORED,
 CHECK ((verified AND tx_type IN (0,1,2) AND gas_limit=21000 AND gas_used=21000 AND reason='' AND sender<>recipient_hex)
       OR (disposition IN ('unsupported','reverted') AND reason<>'')),
 UNIQUE (tx_id,recipient_hex,amount_raw,verified),
 FOREIGN KEY(method,recipient_hex) REFERENCES huetix_m0.eth_scan_watch
);
CREATE TRIGGER protect_eth_native_inbox BEFORE UPDATE OR DELETE ON huetix_m0.eth_native_inbox
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
ALTER TABLE huetix_m0.payment_effects
 ADD COLUMN eth_native_tx_id text UNIQUE,
 ADD COLUMN eth_native_recipient text,
 ADD COLUMN eth_native_raw numeric,
 ADD COLUMN eth_native_method text GENERATED ALWAYS AS (CASE WHEN eth_native_tx_id IS NOT NULL THEN 'ethereum.eth' END) STORED,
 ADD COLUMN eth_native_verified boolean GENERATED ALWAYS AS (CASE WHEN eth_native_tx_id IS NOT NULL THEN true END) STORED;
ALTER TABLE huetix_m0.payment_effects
 ALTER COLUMN eth_typed SET EXPRESSION AS (eth_tx_id IS NOT NULL OR eth_native_tx_id IS NOT NULL),
 ADD FOREIGN KEY(eth_native_tx_id,eth_native_recipient,eth_native_raw,eth_native_verified)
   REFERENCES huetix_m0.eth_native_inbox(tx_id,recipient_hex,amount_raw,verified),
 ADD FOREIGN KEY(trade_id,project_id,eth_native_method,eth_native_recipient,eth_native_raw)
   REFERENCES huetix_m0.orders(trade_id,project_id,method,eth_recipient_hex,payable_raw);
DO $native$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO STRICT old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.payment_effects'::regclass AND conname='m0_effect_rail_shape_eth' AND contype='c' AND convalidated;
 ALTER TABLE huetix_m0.payment_effects DROP CONSTRAINT m0_effect_rail_shape_eth;
 EXECUTE format('ALTER TABLE huetix_m0.payment_effects ADD CONSTRAINT m0_effect_rail_shape_eth_native CHECK (
    (eth_native_tx_id IS NULL AND eth_native_recipient IS NULL AND eth_native_raw IS NULL AND (%s))
    OR
    (eth_native_tx_id IS NOT NULL AND eth_native_recipient IS NOT NULL AND eth_native_raw IS NOT NULL
      AND chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
      AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL
      AND tron_tx_id IS NULL AND bnb_tx_hash IS NULL AND bnb_recipient IS NULL AND bnb_raw_wei IS NULL
      AND eth_network IS NULL AND eth_tx_id IS NULL AND eth_event_kind IS NULL AND eth_event_index IS NULL
      AND eth_method IS NULL AND eth_recipient_hex IS NULL AND eth_raw IS NULL
      AND event_id=%L || eth_native_tx_id || %L)
 )',old_check,'ethereum-mainnet:',':native_transfer');
END $native$;
CREATE TABLE huetix_m0.eth_native_dispositions (
 tx_id text PRIMARY KEY REFERENCES huetix_m0.eth_native_inbox(tx_id),
 disposition text NOT NULL, project_id text NOT NULL REFERENCES huetix_m0.projects(id), trade_id text,
 paid_event_id text UNIQUE,
 FOREIGN KEY(trade_id,project_id) REFERENCES huetix_m0.orders(trade_id,project_id),
 FOREIGN KEY(paid_event_id,project_id,trade_id) REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
 CHECK ((disposition='booked' AND trade_id IS NOT NULL AND paid_event_id=('ethereum-mainnet:'||tx_id||':native_transfer') AND paid_event_id IS NOT NULL)
    OR (disposition IN ('cancelled','already_paid') AND trade_id IS NOT NULL AND paid_event_id IS NULL)
    OR (disposition IN ('unmatched','ambiguous','legacy_boundary') AND trade_id IS NULL AND paid_event_id IS NULL))
);
CREATE TRIGGER protect_eth_native_disposition BEFORE UPDATE OR DELETE ON huetix_m0.eth_native_dispositions
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
