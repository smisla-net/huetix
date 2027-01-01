-- Install the USDC registry in an independent step, never edit migration 14.
ALTER TABLE huetix_m0.orders
 ALTER COLUMN eth_typed SET EXPRESSION AS (method IN ('usdt.erc20','usdc.erc20')),
 ADD CONSTRAINT eth_usdc_quote_source CHECK (
   method <> 'usdc.erc20' OR quote_source_version='kraken-spot-usdc-usd-eth-v1'
 );
ALTER TABLE huetix_m0.eth_amount_reservations
 DROP CONSTRAINT eth_amount_reservations_method_check,
 ADD CONSTRAINT eth_amount_reservations_token_method CHECK (method IN ('usdt.erc20','usdc.erc20'));
ALTER TABLE huetix_m0.eth_scan_watch
 DROP CONSTRAINT eth_scan_watch_method_check,
 ADD CONSTRAINT eth_scan_watch_token_method CHECK (method IN ('usdt.erc20','usdc.erc20'));
ALTER TABLE huetix_m0.eth_inbox
 DROP CONSTRAINT eth_inbox_method_check,
 DROP CONSTRAINT eth_inbox_contract_check,
 ADD CONSTRAINT eth_inbox_exact_token CHECK (
   (method='usdt.erc20' AND contract='0xdac17f958d2ee523a2206206994597c13d831ec7')
   OR
   (method='usdc.erc20' AND contract='0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48')
 );
