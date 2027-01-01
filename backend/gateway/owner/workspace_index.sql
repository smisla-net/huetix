-- Both catalogues use one statement snapshot, with a UTC creation-date
-- window. Original-currency-only orders keep their separate typed history.
WITH local_projects AS (
 SELECT NULL::text project_id,NULL::bigint initial_version WHERE false
 /*demo_registry*/
), projects AS MATERIALIZED (
 SELECT p.id,p.name,p.current_address,p.callback_version,p.current_ton_owner_raw,p.current_tron_recipient,p.current_eth_recipient FROM huetix_m0.projects p WHERE p.owner_username=$1
 AND ($2::text[] IS NULL OR p.id=ANY($2))
), ordinary AS (
 SELECT o.project_id project,p.name,o.trade_id trade,o.external_order_id external,o.method,
 CASE o.method
 WHEN 'usdt.bep20' THEN o.payable_usdt WHEN 'usdc.bep20' THEN o.usdc_payable_amount
 WHEN 'bsc.bnb' THEN o.bnb_payable_amount WHEN 'ton.gram' THEN o.ton_payable_amount
 WHEN 'usdt.ton' THEN o.ton_payable_amount WHEN 'usdt.trc20' THEN o.tron_amount
 WHEN 'tron.trx' THEN o.tron_amount WHEN 'ethereum.eth' THEN o.eth_amount
 WHEN 'usdt.erc20' THEN o.eth_amount WHEN 'usdc.erc20' THEN o.eth_amount END amount,
 o.price_usd money,CASE WHEN o.status='waiting' AND o.expires_at<=statement_timestamp() THEN 'expired' ELSE o.status END state,
 o.created_at at,
 CASE WHEN o.status<>'paid' THEN 'not_started' WHEN b.event_id IS NULL THEN 'unavailable'
 WHEN d.state='delivered' THEN 'acknowledged' WHEN d.state='retry' THEN 'retry' ELSE 'pending' END delivery,
 coalesce(d.attempts,0) attempts,d.delivered_at acknowledged,o.callback_version
 FROM projects p JOIN huetix_m0.orders o ON o.project_id=p.id
 LEFT JOIN huetix_m0.callback_outbox b ON o.status='paid' AND b.project_id=p.id AND b.trade_id=o.trade_id
 LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
 WHERE o.price_usd IS NOT NULL AND o.created_at>=$3 AND o.created_at<$4
), coins AS (
 SELECT i.project_id,p.name,i.trade_id,i.external_order_id,i.method,i.atoms/100000000.00000000,i.price_usd,
 CASE WHEN b.event_id IS NOT NULL THEN 'paid' WHEN c.height>=i.last_eligible_height AND NOT EXISTS(
   SELECT FROM huetix_utxo.observations v WHERE v.trade_id=i.trade_id AND v.height>i.after_height AND v.height<=i.last_eligible_height)
 THEN 'expired' ELSE 'waiting' END,i.created_at,
 CASE WHEN b.event_id IS NULL THEN 'not_started' WHEN d.state='delivered' THEN 'acknowledged' WHEN d.state='retry' THEN 'retry' ELSE 'pending' END,
 coalesce(d.attempts,0),d.delivered_at,i.callback_version
 FROM projects p JOIN huetix_utxo.invoices i ON i.project_id=p.id
 LEFT JOIN huetix_utxo.cursor c ON c.network=i.network
 LEFT JOIN huetix_utxo.callback_outbox b ON b.trade_id=i.trade_id AND b.project_id=p.id
 LEFT JOIN huetix_utxo.callback_delivery d ON d.event_id=b.event_id
 WHERE i.network IN ('bitcoin:main','litecoin:main') AND i.created_at>=$3 AND i.created_at<$4
), issued AS (
 SELECT project,name,trade,external,method,trim_scale(amount)::text amount,money::text money,state,at,delivery,attempts,acknowledged,callback_version
 FROM (SELECT * FROM ordinary UNION ALL SELECT * FROM coins) i WHERE amount IS NOT NULL
), invoices AS (
 SELECT i.project,i.name,i.trade,i.external,i.method,i.amount,i.money,i.state,i.at,
  -- Keep the queue state consistent with the independent order detail API.
  -- merchant_hook controls the UI and filters, not the payment state.
  i.delivery,
  CASE WHEN h.is_local THEN 0 ELSE i.attempts END attempts,
  CASE WHEN NOT h.is_local THEN i.acknowledged END acknowledged,
  coalesce(c.quote->>'currency','USD') currency,coalesce(c.quote->>'amount',i.money) original,
  coalesce(c.mode<>'none',true) AND NOT h.is_local merchant_hook
 FROM issued i
 LEFT JOIN huetix_coss.link_contracts c ON c.external_id=i.external AND EXISTS(
   SELECT FROM huetix_m0.paylinks l WHERE l.id=c.link_id AND l.owner_username=$1
    AND l.details->>'format'='huetix-paylink-v2'
    AND (l.trade_id IS NULL OR l.trade_id=i.trade) AND l.selected_method=i.method AND l.selected_amount::numeric=i.money::numeric
    AND coalesce(l.routes->>l.selected_method,l.project_id)=i.project
    AND ((l.fixed_amount IS NULL AND c.quote IS NULL)
      OR (l.fixed_amount=l.selected_amount AND c.quote->>'usd'=l.fixed_amount)))
 CROSS JOIN LATERAL (SELECT EXISTS (
   SELECT FROM local_projects d
   JOIN huetix_m0.callback_versions a ON (a.project_id,a.version)=(d.project_id,d.initial_version)
   JOIN huetix_m0.callback_versions v ON v.project_id=i.project AND v.version::text=CASE WHEN c.mode='inherit' THEN c.key_version ELSE i.callback_version::text END
   WHERE d.project_id=i.project AND (v.destination,v.signing_key)=(a.destination,a.signing_key)
     AND (c.mode IS NULL OR (c.mode='inherit' AND (c.destination,c.signing_key)=(a.destination,a.signing_key)))
  ) is_local) h
)
