package gateway

// This is an appended step. Do not edit checksums or signed records of the
// six BSC/native steps. Persist the identity derived from the pinned master,
// independently of the buyer owner address and of any mutable owner setting.
const tonUSDTSchema = `
CREATE TABLE huetix_m0.ton_usdt_bindings (
  network text NOT NULL DEFAULT 'ton-mainnet' CHECK (network='ton-mainnet'),
  owner_raw text NOT NULL REFERENCES huetix_m0.ton_owners(owner_raw),
  wallet_raw text NOT NULL CHECK (wallet_raw ~ '^0:[0-9a-f]{64}$' AND wallet_raw<>owner_raw),
  master_raw text NOT NULL CHECK (master_raw='0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe'),
  lookup_mc_seqno bigint NOT NULL CHECK (lookup_mc_seqno BETWEEN 1 AND 4294967295),
  lookup_root bytea NOT NULL CHECK (octet_length(lookup_root)=32),
  source_profile text NOT NULL CHECK (length(source_profile) BETWEEN 1 AND 100),
  PRIMARY KEY(network,owner_raw), UNIQUE(network,wallet_raw),
  UNIQUE(network,owner_raw,wallet_raw), UNIQUE(owner_raw,wallet_raw,master_raw)
);
CREATE TRIGGER protect_ton_usdt_binding BEFORE UPDATE OR DELETE ON huetix_m0.ton_usdt_bindings
  FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();

ALTER TABLE huetix_m0.ton_watch
  DROP CONSTRAINT ton_watch_account_raw_fkey,
  ADD COLUMN method text NOT NULL DEFAULT 'ton.gram',
  ADD COLUMN jetton_owner_raw text,
  ADD COLUMN native_owner_raw text GENERATED ALWAYS AS (CASE WHEN method='ton.gram' THEN account_raw END) STORED,
  ADD FOREIGN KEY(native_owner_raw) REFERENCES huetix_m0.ton_owners(owner_raw),
  ADD FOREIGN KEY(network,jetton_owner_raw,account_raw) REFERENCES huetix_m0.ton_usdt_bindings(network,owner_raw,wallet_raw),
  ADD UNIQUE(network,account_raw,method),
  ADD CHECK ((method='ton.gram' AND jetton_owner_raw IS NULL) OR (method='usdt.ton' AND jetton_owner_raw IS NOT NULL));

ALTER TABLE huetix_m0.orders
  ADD COLUMN ton_jetton_wallet_raw text,
  ADD COLUMN ton_jetton_master_raw text,
  ADD COLUMN ton_receiving_account text GENERATED ALWAYS AS
    (CASE method WHEN 'ton.gram' THEN ton_owner_raw WHEN 'usdt.ton' THEN ton_jetton_wallet_raw END) STORED,
  ADD UNIQUE(trade_id,project_id,ton_receiving_account),
  ADD FOREIGN KEY(ton_owner_raw,ton_jetton_wallet_raw,ton_jetton_master_raw)
    REFERENCES huetix_m0.ton_usdt_bindings(owner_raw,wallet_raw,master_raw),
  DROP CONSTRAINT m0_order_rail_shape,
  ADD CONSTRAINT m0_order_rail_shape_v2 CHECK (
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
  );
CREATE INDEX m0_orders_ton_receiving ON huetix_m0.orders (ton_receiving_account) WHERE method IN ('ton.gram','usdt.ton');

ALTER TABLE huetix_m0.ton_inbox
  ADD COLUMN method text NOT NULL DEFAULT 'ton.gram',
  ADD COLUMN jetton_owner_raw text,
  ADD COLUMN jetton_master_raw text,
  ADD COLUMN jetton_code_hash bytea CHECK (octet_length(jetton_code_hash)=32),
  ADD COLUMN jetton_verified_mc bigint CHECK (jetton_verified_mc BETWEEN 1 AND 4294967295),
  ADD COLUMN jetton_query_id numeric CHECK (jetton_query_id>=0 AND jetton_query_id=trunc(jetton_query_id) AND jetton_query_id<=18446744073709551615),
  ADD COLUMN jetton_forward_ton numeric CHECK (jetton_forward_ton>=0 AND jetton_forward_ton=trunc(jetton_forward_ton) AND jetton_forward_ton<=1329227995784915872903807060280344575),
  ADD FOREIGN KEY(network,account_raw,method) REFERENCES huetix_m0.ton_watch(network,account_raw,method),
  ADD FOREIGN KEY(jetton_owner_raw,account_raw,jetton_master_raw)
    REFERENCES huetix_m0.ton_usdt_bindings(owner_raw,wallet_raw,master_raw),
  ADD CHECK (
    (method='ton.gram' AND jetton_owner_raw IS NULL AND jetton_master_raw IS NULL
      AND jetton_code_hash IS NULL AND jetton_verified_mc IS NULL AND jetton_query_id IS NULL AND jetton_forward_ton IS NULL)
    OR (method='usdt.ton' AND jetton_owner_raw IS NOT NULL AND jetton_master_raw IS NOT NULL
      AND jetton_verified_mc IS NOT NULL
      AND (review<>'' OR (jetton_code_hash IS NOT NULL AND jetton_query_id IS NOT NULL AND jetton_forward_ton IS NOT NULL)))
  );
ALTER TABLE huetix_m0.payment_effects
  DROP CONSTRAINT payment_effects_trade_id_project_id_ton_account_raw_fkey,
  ADD FOREIGN KEY(trade_id,project_id,ton_account_raw) REFERENCES huetix_m0.orders(trade_id,project_id,ton_receiving_account);
`

const tonUSDTGrants = `
GRANT SELECT,INSERT ON huetix_m0.ton_usdt_bindings TO {{runtime}};
`
