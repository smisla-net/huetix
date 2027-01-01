package bnbstore

import "github.com/smisla-net/huetix/backend/gateway/database"

// SettlementMigration adds native BNB settlement after Migration.
// The following IssuanceMigration extends the common order constraint to
// allow bsc.bnb.
func SettlementMigration() database.Step {
	return database.Step{Name: "bsc-native-bnb-settlement", DDL: nativeSettlementSQL, Grants: nativeSettlementGrants}
}

const nativeSettlementSQL = `
-- This production candidate differs from the old unmounted strict BNB
-- draft. A BNB receiver capability binds an existing immutable callback
-- instead of allocating or advancing the shared callback version.
CREATE TABLE huetix_m0.bnb_gross_pilot (
 singleton boolean PRIMARY KEY CHECK(singleton),
 profile text NOT NULL CHECK(profile='bsc-bnb-gross-direct-v1'),
 project_id text NOT NULL,
 recipient text NOT NULL,
 callback_version bigint NOT NULL,
 callback_profile text NOT NULL CHECK(callback_profile='epusdt-bsc-bnb-v1'),
 source_digest text NOT NULL CHECK(source_digest~'^[0-9a-f]{64}$'),
 UNIQUE(project_id,callback_version,callback_profile),
 FOREIGN KEY(project_id,recipient) REFERENCES huetix_m0.bnb_watch(project_id,recipient),
 FOREIGN KEY(project_id,callback_version) REFERENCES huetix_m0.callback_versions(project_id,version)
);
CREATE TRIGGER protect_bnb_gross_pilot BEFORE UPDATE OR DELETE ON huetix_m0.bnb_gross_pilot
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();

ALTER TABLE huetix_m0.orders
 ADD COLUMN bnb_callback_profile text,
 ADD COLUMN bnb_recipient text GENERATED ALWAYS AS
   (CASE WHEN method='bsc.bnb' THEN recipient END) STORED,
 ADD COLUMN bnb_typed boolean GENERATED ALWAYS AS (method='bsc.bnb') STORED,
 ADD UNIQUE (trade_id,bnb_typed),
 ADD UNIQUE (trade_id,project_id,bnb_recipient,payable_raw),
 ADD FOREIGN KEY (project_id,bnb_recipient) REFERENCES huetix_m0.bnb_watch(project_id,recipient),
 ADD FOREIGN KEY (project_id,callback_version,bnb_callback_profile)
   REFERENCES huetix_m0.bnb_gross_pilot(project_id,callback_version,callback_profile),
 ADD CONSTRAINT bnb_order_settlement_shape CHECK (
   (method <> 'bsc.bnb' AND bnb_callback_profile IS NULL)
   OR
   (method = 'bsc.bnb' AND chain_id IS NOT NULL AND chain_id=56 AND token_contract IS NULL
    AND bnb_recipient IS NOT NULL AND bnb_callback_profile IS NOT NULL
    AND bnb_callback_profile='epusdt-bsc-bnb-v1'
    AND start_height IS NOT NULL AND start_height>1
    AND rate_usd_per_usdt IS NULL AND base_usdt IS NULL AND adjustment_usdt IS NULL AND payable_usdt IS NULL
    AND ton_owner_raw IS NULL AND ton_friendly IS NULL AND ton_memo IS NULL AND ton_rate_usd_per_asset IS NULL
    AND ton_payable_amount IS NULL AND ton_payment_contract IS NULL AND ton_payment_uri IS NULL
    AND ton_start_lt IS NULL AND ton_start_hash IS NULL
    AND ton_jetton_wallet_raw IS NULL AND ton_jetton_master_raw IS NULL
    AND price_usd >= 0.01 AND price_usd < 'Infinity'::numeric AND price_usd=trunc(price_usd,2)
    AND mod(payable_raw,10000000000)=0 AND amount_policy='bsc-bnb-rounded-up-reserve-v1'
    AND quote_source_version='kraken-spot-bnb-usd-v1' AND quote_observed_at < created_at+interval '1 second'
    AND created_at=date_trunc('second',created_at) AND expires_at=created_at+interval '1200 seconds')
 );
CREATE INDEX bnb_order_match ON huetix_m0.orders
 (project_id,bnb_recipient,payable_raw,created_at,expires_at) WHERE method='bsc.bnb';

ALTER TABLE huetix_m0.bnb_observations
 ADD UNIQUE (tx_hash,project_id,recipient,raw_wei);

ALTER TABLE huetix_m0.payment_effects
 ADD COLUMN bnb_tx_hash text UNIQUE,
 ADD COLUMN bnb_recipient text,
 ADD COLUMN bnb_raw_wei numeric,
 ADD COLUMN bnb_typed boolean GENERATED ALWAYS AS (bnb_tx_hash IS NOT NULL) STORED,
 ADD FOREIGN KEY (trade_id,bnb_typed) REFERENCES huetix_m0.orders(trade_id,bnb_typed),
 ADD FOREIGN KEY (bnb_tx_hash,project_id,bnb_recipient,bnb_raw_wei)
   REFERENCES huetix_m0.bnb_observations(tx_hash,project_id,recipient,raw_wei),
 ADD FOREIGN KEY (trade_id,project_id,bnb_recipient,bnb_raw_wei)
   REFERENCES huetix_m0.orders(trade_id,project_id,bnb_recipient,payable_raw),
 DROP CONSTRAINT m0_effect_rail_shape,
 ADD CONSTRAINT m0_effect_rail_shape_v_bnb CHECK (
  (bnb_tx_hash IS NULL AND bnb_recipient IS NULL AND bnb_raw_wei IS NULL AND (
    (chain_id IS NOT NULL AND tx_hash IS NOT NULL AND ordinal IS NOT NULL
      AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL)
    OR
    (chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
      AND ton_network='ton-mainnet' AND ton_network IS NOT NULL AND ton_account_raw IS NOT NULL AND ton_tx_hash IS NOT NULL)
  ))
  OR
  (chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
   AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL
   AND bnb_tx_hash IS NOT NULL AND bnb_recipient IS NOT NULL AND bnb_raw_wei IS NOT NULL
   AND event_id = 'bsc.bnb:56:' || bnb_tx_hash)
 );

CREATE TABLE huetix_m0.bnb_settlement_results (
 chain_id bigint NOT NULL CHECK (chain_id=56),
 method text NOT NULL CHECK (method='bsc.bnb'),
 tx_hash text NOT NULL,
 project_id text NOT NULL,
 recipient text NOT NULL,
 raw_wei numeric NOT NULL,
 disposition text NOT NULL,
 trade_id text,
 paid_event_id text UNIQUE,
 PRIMARY KEY(chain_id,method,tx_hash),
 FOREIGN KEY(tx_hash,project_id,recipient,raw_wei)
   REFERENCES huetix_m0.bnb_observations(tx_hash,project_id,recipient,raw_wei),
 FOREIGN KEY(trade_id,project_id,recipient,raw_wei)
   REFERENCES huetix_m0.orders(trade_id,project_id,bnb_recipient,payable_raw),
 FOREIGN KEY(paid_event_id,project_id,trade_id)
   REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
 CHECK (
   (disposition='booked' AND trade_id IS NOT NULL AND paid_event_id IS NOT NULL
    AND paid_event_id='bsc.bnb:56:' || tx_hash)
   OR
   (disposition IN ('cancelled_order','already_paid') AND trade_id IS NOT NULL AND paid_event_id IS NULL)
   OR
   (disposition IN ('unmatched','ambiguous') AND trade_id IS NULL AND paid_event_id IS NULL)
 )
);
CREATE TRIGGER protect_bnb_settlement_result BEFORE UPDATE OR DELETE ON huetix_m0.bnb_settlement_results
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
`

const nativeSettlementGrants = `
GRANT SELECT,INSERT ON huetix_m0.bnb_settlement_results,huetix_m0.bnb_gross_pilot TO {{runtime}};
`
