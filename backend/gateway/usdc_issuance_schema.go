package gateway

import "github.com/smisla-net/huetix/backend/gateway/database"

// USDCIssuanceMigration extends the order and callback schema for BSC USDC.
// The runtime applies it after USDCMigration.
func USDCIssuanceMigration() database.Step {
	return database.Step{Name: "bsc-usdc-issuance", DDL: bscUSDCIssuanceSchema}
}

const bscUSDCIssuanceSchema = `
ALTER TABLE huetix_m0.callback_versions
  ADD COLUMN bsc_usdc_profile text CHECK (bsc_usdc_profile='epusdt-bsc-usdc-v1'),
  ADD UNIQUE(project_id,version,bsc_usdc_profile);

ALTER TABLE huetix_m0.orders
  ADD COLUMN usdc_watch_recipient text,
  ADD COLUMN usdc_callback_profile text,
  ADD COLUMN usdc_rate_usd_per_asset numeric,
  ADD COLUMN usdc_base_amount numeric,
  ADD COLUMN usdc_adjustment_amount numeric,
  ADD COLUMN usdc_payable_amount numeric,
  ADD FOREIGN KEY(project_id,usdc_watch_recipient)
    REFERENCES huetix_m0.usdc_scan_cursors(project_id,recipient),
  ADD FOREIGN KEY(project_id,callback_version,usdc_callback_profile)
    REFERENCES huetix_m0.callback_versions(project_id,version,bsc_usdc_profile),
  DROP CONSTRAINT orders_token_contract_check,
  ADD CONSTRAINT m0_order_evm_contract_v3 CHECK (token_contract IN (
    '0x55d398326f99059ff775485246999027b3197955', '0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d'
  )),
  DROP CONSTRAINT m0_order_rail_shape_v2,
  ADD CONSTRAINT m0_order_rail_shape_v3 CHECK (
    (
      (
    (method='usdt.bep20'
      AND chain_id IS NOT NULL AND token_contract IS NOT NULL AND recipient IS NOT NULL
      AND rate_usd_per_usdt IS NOT NULL AND payable_usdt IS NOT NULL AND start_height IS NOT NULL
      AND ton_owner_raw IS NULL AND ton_friendly IS NULL AND ton_memo IS NULL AND ton_rate_usd_per_asset IS NULL
      AND ton_payable_amount IS NULL AND ton_payment_contract IS NULL AND ton_payment_uri IS NULL
      AND ton_start_lt IS NULL AND ton_start_hash IS NULL
      AND ton_jetton_wallet_raw IS NULL AND ton_jetton_master_raw IS NULL)
    OR
    (method IN ('ton.gram','usdt.ton') AND chain_id IS NULL AND token_contract IS NULL AND recipient IS NULL AND rate_usd_per_usdt IS NULL
      AND base_usdt IS NULL AND adjustment_usdt IS NULL AND payable_usdt IS NULL AND start_height IS NULL
      AND ton_owner_raw IS NOT NULL AND ton_friendly IS NOT NULL AND ton_friendly ~ '^[A-Za-z0-9_-]{48}$'
      AND ton_memo IS NOT NULL AND ton_memo ~ '^[1-9][0-9]{7}$'
      AND ton_rate_usd_per_asset IS NOT NULL AND ton_rate_usd_per_asset > 0
      AND ton_payable_amount IS NOT NULL AND payable_raw <= 1329227995784915872903807060280344575
      AND amount_policy='ton-invoice-exact-v1'
      AND ton_payment_contract IS NOT NULL AND ton_payment_contract='ton-memo-v1'
      AND ton_payment_uri IS NOT NULL AND ton_start_lt IS NOT NULL AND ton_start_lt>=0 AND ton_start_lt=trunc(ton_start_lt)
      AND ton_start_lt<=18446744073709551615 AND (ton_start_lt=0)=(ton_start_hash IS NULL)
      AND (ton_start_hash IS NULL OR octet_length(ton_start_hash)=32)
      AND created_at=date_trunc('second',created_at) AND expires_at=created_at+interval '1200 seconds'
      AND (
        (method='ton.gram' AND ton_jetton_wallet_raw IS NULL AND ton_jetton_master_raw IS NULL
          AND ton_payable_amount * 1000000000 = payable_raw
          AND ton_payment_uri = 'ton://transfer/' || ton_friendly || '?amount=' || trunc(payable_raw)::text || '&text=' || ton_memo)
        OR
        (method='usdt.ton' AND ton_jetton_wallet_raw IS NOT NULL AND ton_jetton_master_raw IS NOT NULL
          AND ton_jetton_master_raw='0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe'
          AND ton_payable_amount * 1000000 = payable_raw
          AND ton_payment_uri = 'ton://transfer/' || ton_friendly || '?jetton=EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs&amount=' || trunc(payable_raw)::text || '&text=' || ton_memo)
      )
    )
      )
      AND (method <> 'usdt.bep20' OR token_contract='0x55d398326f99059ff775485246999027b3197955')
      AND usdc_watch_recipient IS NULL AND usdc_callback_profile IS NULL
      AND usdc_rate_usd_per_asset IS NULL AND usdc_base_amount IS NULL
      AND usdc_adjustment_amount IS NULL AND usdc_payable_amount IS NULL
    )
    OR
    (method='usdc.bep20' AND chain_id IS NOT NULL AND chain_id=56
      AND token_contract IS NOT NULL AND token_contract='0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d'
      AND recipient IS NOT NULL AND usdc_watch_recipient IS NOT NULL AND recipient=usdc_watch_recipient
      AND start_height IS NOT NULL AND start_height>0
      AND rate_usd_per_usdt IS NULL AND base_usdt IS NULL AND adjustment_usdt IS NULL AND payable_usdt IS NULL
      AND ton_owner_raw IS NULL AND ton_friendly IS NULL AND ton_memo IS NULL AND ton_rate_usd_per_asset IS NULL
      AND ton_payable_amount IS NULL AND ton_payment_contract IS NULL AND ton_payment_uri IS NULL
      AND ton_start_lt IS NULL AND ton_start_hash IS NULL AND ton_jetton_wallet_raw IS NULL AND ton_jetton_master_raw IS NULL
      AND usdc_callback_profile IS NOT NULL AND usdc_callback_profile='epusdt-bsc-usdc-v1'
      AND usdc_rate_usd_per_asset IS NOT NULL AND usdc_rate_usd_per_asset>0 AND usdc_rate_usd_per_asset<'Infinity'::numeric
      AND usdc_base_amount IS NOT NULL AND usdc_base_amount>=0.01 AND usdc_base_amount=trunc(usdc_base_amount,2)
      AND usdc_adjustment_amount IS NOT NULL AND usdc_adjustment_amount BETWEEN 0 AND 1
      AND usdc_adjustment_amount=trunc(usdc_adjustment_amount,2)
      AND usdc_payable_amount IS NOT NULL AND usdc_payable_amount=usdc_base_amount+usdc_adjustment_amount
      AND usdc_payable_amount*1000000000000000000=payable_raw
      AND amount_policy='m0-usdc-cent-allocation-v1'
      AND created_at=date_trunc('second',created_at) AND expires_at=created_at+interval '1200 seconds')
  );
`
