package bnbstore

import "github.com/smisla-net/huetix/backend/gateway/database"

// IssuanceMigration adds native BNB issuance after the BNB observation and
// settlement steps. It relies on the common order schema installed for USDC.
func IssuanceMigration() database.Step {
	return database.Step{
		Name:   "bsc-native-bnb-issuance",
		DDL:    nativeIssuancePrecondition + nativeIssuanceSQL,
		Grants: nativeIssuanceGrants,
	}
}

const nativeIssuancePrecondition = `
DO $bnb$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.orders'::regclass AND conname='m0_order_rail_shape_v3'
   AND contype='c' AND convalidated;
 IF NOT FOUND OR old_check NOT LIKE '%usdc.bep20%' OR old_check NOT LIKE '%usdt.bep20%'
   OR old_check NOT LIKE '%ton.gram%' OR old_check NOT LIKE '%usdt.ton%'
   OR old_check LIKE '%bsc.bnb%' OR EXISTS (
     SELECT FROM pg_constraint WHERE conrelid='huetix_m0.orders'::regclass
     AND conname IN ('m0_order_rail_shape','m0_order_rail_shape_v2','m0_order_rail_shape_v3_bnb')) THEN
   RAISE EXCEPTION 'expected confirmed USDC v3 common order rail shape';
 END IF;
 -- The old expression stays intact for every legacy rail; BNB rows must not
 -- inherit any USDC financial or watch metadata. Dedicated native shape and
 -- composite FKs from the settlement step remain in effect.
 ALTER TABLE huetix_m0.orders DROP CONSTRAINT m0_order_rail_shape_v3;
 EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_order_rail_shape_v3_bnb CHECK
  ((%s) OR (method=%L AND usdc_watch_recipient IS NULL AND usdc_callback_profile IS NULL
  AND usdc_rate_usd_per_asset IS NULL AND usdc_base_amount IS NULL AND usdc_adjustment_amount IS NULL
  AND usdc_payable_amount IS NULL))',old_check,'bsc.bnb');
END $bnb$;
`

const nativeIssuanceSQL = `
ALTER TABLE huetix_m0.orders
 ADD COLUMN bnb_rate_usd_per_asset numeric,
 ADD COLUMN bnb_base_amount numeric,
 ADD COLUMN bnb_adjustment_amount numeric,
 ADD COLUMN bnb_payable_amount numeric,
 ADD UNIQUE (trade_id,project_id,bnb_recipient,payable_raw,expires_at),
 ADD CONSTRAINT bnb_order_invoice_terms CHECK (
   (method<>'bsc.bnb' AND bnb_rate_usd_per_asset IS NULL AND bnb_base_amount IS NULL
    AND bnb_adjustment_amount IS NULL AND bnb_payable_amount IS NULL)
   OR
   (method='bsc.bnb' AND bnb_rate_usd_per_asset IS NOT NULL AND bnb_rate_usd_per_asset>0
    AND bnb_rate_usd_per_asset<'Infinity'::numeric
    AND bnb_base_amount IS NOT NULL AND bnb_base_amount>=0.00000001 AND bnb_base_amount=trunc(bnb_base_amount,8)
    AND bnb_adjustment_amount IS NOT NULL AND bnb_adjustment_amount BETWEEN 0 AND 0.00000100
    AND bnb_adjustment_amount=trunc(bnb_adjustment_amount,8)
    AND bnb_payable_amount IS NOT NULL AND bnb_payable_amount=bnb_base_amount+bnb_adjustment_amount
    AND bnb_payable_amount*1000000000000000000=payable_raw
    AND bnb_base_amount*bnb_rate_usd_per_asset>=price_usd
    AND (bnb_base_amount-0.00000001)*bnb_rate_usd_per_asset<price_usd
    AND bnb_payable_amount*bnb_rate_usd_per_asset<=price_usd+least(0.01,price_usd/10)
    AND quote_observed_at>=created_at-interval '5 minutes')
 );

CREATE TABLE huetix_m0.bnb_amount_reservations (
 chain_id bigint NOT NULL CHECK (chain_id=56),
 method text NOT NULL CHECK (method='bsc.bnb'),
 project_id text NOT NULL,
 recipient text NOT NULL,
 payable_wei numeric NOT NULL,
 trade_id text NOT NULL UNIQUE,
 expires_at timestamptz NOT NULL,
 PRIMARY KEY(chain_id,method,recipient,payable_wei),
 FOREIGN KEY(trade_id,project_id,recipient,payable_wei,expires_at)
  REFERENCES huetix_m0.orders(trade_id,project_id,bnb_recipient,payable_raw,expires_at)
);
CREATE INDEX bnb_reservation_expiry ON huetix_m0.bnb_amount_reservations(project_id,recipient,expires_at);

CREATE TABLE huetix_m0.bnb_issuance_readiness (
 project_id text NOT NULL,
 recipient text NOT NULL,
 state text NOT NULL CHECK (state IN ('ready','unavailable','held')),
 height bigint,
 block_hash text,
 block_time bigint,
 watch_generation bigint,
 probe_ticket text CHECK (probe_ticket~'^[0-9a-f]{32}$'),
 checked_at timestamptz NOT NULL,
 PRIMARY KEY(project_id,recipient),
 FOREIGN KEY(project_id,recipient) REFERENCES huetix_m0.bnb_watch(project_id,recipient),
 CHECK (
   (state='ready' AND height IS NOT NULL AND height>1 AND block_hash IS NOT NULL AND block_hash~'^0x[0-9a-f]{64}$'
    AND block_time IS NOT NULL AND block_time>0 AND watch_generation IS NOT NULL AND watch_generation>0 AND probe_ticket IS NOT NULL)
   OR
   (state IN ('unavailable','held') AND height IS NULL AND block_hash IS NULL AND block_time IS NULL AND watch_generation IS NULL AND probe_ticket IS NULL)
 )
);
`

const nativeIssuanceGrants = `
GRANT SELECT,INSERT,DELETE ON huetix_m0.bnb_amount_reservations TO {{runtime}};
GRANT SELECT,INSERT ON huetix_m0.bnb_issuance_readiness TO {{runtime}};
GRANT UPDATE(state,height,block_hash,block_time,watch_generation,probe_ticket,checked_at)
 ON huetix_m0.bnb_issuance_readiness TO {{runtime}};
`
