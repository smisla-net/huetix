-- One authorized UTC invoice-created cohort. Status changes after issuance
-- (waiting, expired, paid, cancelled) do not shrink its denominator.
WITH project_scope AS NOT MATERIALIZED (
  SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2
), cohort AS MATERIALIZED (
  SELECT o.project_id,o.trade_id
  -- OPTIONAL_CHECKOUT_ANALYTICS_COLUMNS
  FROM project_scope p JOIN huetix_m0.orders o ON o.project_id=p.id
  WHERE o.created_at >= $3::timestamptz AND o.created_at < $4::timestamptz AND o.created_at <= $5::timestamptz
    AND o.trade_id ~ '^[A-Za-z0-9]{18}$' AND o.payable_raw>0 AND o.payable_raw<'Infinity'::numeric AND o.payable_raw=trunc(o.payable_raw) AND o.expires_at>o.created_at
    AND o.payment_url<>''
    AND o.method IN ('usdt.bep20','usdc.bep20','bsc.bnb','ton.gram','usdt.ton','usdt.trc20',
                     'tron.trx','usdt.erc20','usdc.erc20','ethereum.eth')
), identity_conflict AS (
  SELECT 1 FROM cohort o
  JOIN huetix_m0.payment_effects e ON e.trade_id=o.trade_id
  WHERE e.project_id IS DISTINCT FROM o.project_id
), facts AS MATERIALIZED (
    SELECT p.id AS project_id,o.trade_id,e.event_id,o.status,o.payable_raw,evidence.raw,evidence.included_epoch,
           count(*) OVER (PARTITION BY e.event_id) AS linked_rows
    FROM project_scope p
    JOIN cohort k ON k.project_id=p.id
    JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(p.id,k.trade_id)
    JOIN huetix_m0.orders o ON (o.project_id,o.trade_id)=(e.project_id,e.trade_id)
    -- Keep this evidence fragment byte-for-byte aligned with merchant_report.sql.
    LEFT JOIN LATERAL (
        SELECT b.raw_amount AS raw, b.block_time::numeric AS included_epoch
        FROM huetix_m0.inbox b
        WHERE o.method='usdt.bep20' AND (b.chain_id,b.tx_hash,b.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
            AND (b.contract,b.recipient)=(o.token_contract,o.recipient) AND b.state='settled'
            AND EXISTS (SELECT 1 FROM huetix_m0.settlement_results r
                WHERE (r.chain_id,r.tx_hash,r.ordinal)=(b.chain_id,b.tx_hash,b.ordinal) AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        UNION ALL
        SELECT b.raw_amount, b.block_time::numeric
        FROM huetix_m0.usdc_inbox b
        JOIN huetix_m0.inbox canonical
          ON (canonical.chain_id,canonical.tx_hash,canonical.ordinal)=(b.chain_id,b.tx_hash,b.ordinal)
            AND (canonical.contract,canonical.recipient,canonical.raw_amount,canonical.block_time)
                 =(b.contract,b.recipient,b.raw_amount,b.block_time)
            AND canonical.state='usdc_recorded'
        WHERE o.method='usdc.bep20' AND (b.chain_id,b.tx_hash,b.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
            AND (b.project_id,b.recipient,b.contract)=(p.id,o.usdc_watch_recipient,o.token_contract)
            AND EXISTS (SELECT 1 FROM huetix_m0.settlement_results r
                WHERE (r.chain_id,r.tx_hash,r.ordinal)=(b.chain_id,b.tx_hash,b.ordinal) AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        UNION ALL
        SELECT b.raw_wei, b.block_time::numeric
        FROM huetix_m0.bnb_observations b
        WHERE o.method='bsc.bnb' AND (b.chain_id,b.method,b.tx_hash)=(56,o.method,e.bnb_tx_hash)
            AND (b.project_id,b.recipient,b.raw_wei)=(p.id,e.bnb_recipient,e.bnb_raw_wei)
            AND b.recipient=o.bnb_recipient
            AND EXISTS (SELECT 1 FROM huetix_m0.bnb_settlement_results r
                WHERE (r.chain_id,r.method,r.tx_hash)=(b.chain_id,b.method,b.tx_hash) AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        UNION ALL
        SELECT t.raw_amount, extract(epoch FROM t.tx_at)
        FROM huetix_m0.ton_inbox t
        WHERE o.method IN ('ton.gram','usdt.ton')
            AND (t.network,t.account_raw,t.tx_hash)=(e.ton_network,e.ton_account_raw,e.ton_tx_hash)
            AND (t.method,t.account_raw)=(o.method,o.ton_receiving_account) AND t.review=''
            AND EXISTS (SELECT 1 FROM huetix_m0.ton_dispositions r
                WHERE (r.network,r.account_raw,r.tx_hash)=(t.network,t.account_raw,t.tx_hash) AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        UNION ALL
        SELECT t.amount_raw, t.block_time_ms::numeric * 0.001
        FROM huetix_m0.tron_inbox t
        WHERE o.method IN ('usdt.trc20','tron.trx')
            AND (t.network,t.tx_id,t.event_kind,t.event_index)=(e.tron_network,e.tron_tx_id,e.tron_event_kind,e.tron_event_index)
            AND (t.method,t.recipient_hex,t.amount_raw)=(o.method,o.tron_recipient_hex,e.tron_raw)
            AND EXISTS (SELECT 1 FROM huetix_m0.tron_dispositions r
                WHERE (r.network,r.tx_id,r.event_kind,r.event_index)=(t.network,t.tx_id,t.event_kind,t.event_index) AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        UNION ALL
        SELECT t.amount_raw, t.block_time::numeric
        FROM huetix_m0.eth_inbox t
        WHERE o.method IN ('usdt.erc20','usdc.erc20')
            AND (t.network,t.tx_id,t.event_kind,t.event_index)=(e.eth_network,e.eth_tx_id,e.eth_event_kind,e.eth_event_index)
            AND (t.method,t.recipient_hex,t.amount_raw)=(o.method,o.eth_recipient_hex,e.eth_raw)
            AND EXISTS (SELECT 1 FROM huetix_m0.eth_dispositions r
                WHERE (r.network,r.tx_id,r.event_kind,r.event_index)=(t.network,t.tx_id,t.event_kind,t.event_index) AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        UNION ALL
        SELECT t.amount_raw, t.block_time::numeric
        FROM huetix_m0.eth_native_inbox t
        WHERE o.method='ethereum.eth' AND t.tx_id=e.eth_native_tx_id AND t.verified
            AND (t.recipient_hex,t.amount_raw)=(o.eth_recipient_hex,e.eth_native_raw)
            AND EXISTS (SELECT 1 FROM huetix_m0.eth_native_dispositions r
                WHERE r.tx_id=t.tx_id AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
        -- OPTIONAL_DELEGATED_EVIDENCE
    ) evidence ON true
), callbacks AS (
  SELECT f.*, b.event_id AS outbox_event, d.event_id AS delivery_event, d.state, d.delivered_at
  FROM facts f
  LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(f.event_id,f.project_id,f.trade_id)
  LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
)
SELECT p.id, (SELECT count(DISTINCT trade_id) FROM cohort),
  (SELECT count(DISTINCT trade_id) FROM facts),
  (SELECT count(DISTINCT trade_id) FROM callbacks WHERE state='delivered' AND delivered_at IS NOT NULL),
  EXISTS(SELECT 1 FROM identity_conflict) OR EXISTS(
    SELECT 1 FROM callbacks
    WHERE linked_rows<>1 OR status<>'paid' OR raw IS NULL OR raw<=0 OR raw<>payable_raw
       OR included_epoch IS NULL OR included_epoch<=0 OR NOT included_epoch<'Infinity'::numeric
       OR outbox_event IS NULL
       OR (delivery_event IS NOT NULL AND (state IS NULL OR state NOT IN ('pending','sending','retry','delivered')
            OR ((state='delivered') IS DISTINCT FROM (delivered_at IS NOT NULL))
            OR delivered_at>$5::timestamptz))
  )
-- OPTIONAL_CHECKOUT_ANALYTICS_BREAKDOWN
FROM project_scope p;
