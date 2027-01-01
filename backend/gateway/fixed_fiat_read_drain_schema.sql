-- Unregistered successor. Only the exact isolated hard-OFF predecessor
-- with an already narrowed application role can admit this migration.
DO $fixed_fiat_read_drain$
DECLARE
  role_name pg_catalog.name;
  role_id pg_catalog.oid;
  oid_orders pg_catalog.oid := 'huetix_m0.orders'::pg_catalog.regclass;
  oid_binding pg_catalog.oid := 'huetix_m0.fixed_fiat_callback_versions'::pg_catalog.regclass;
  legacy constant pg_catalog.text[] := pg_catalog.string_to_array('__STOCK_COLUMNS__',' ');
  original pg_catalog.text;
  expected pg_catalog.text;
  needle constant pg_catalog.text := '(rate_usd_per_usdt IS NOT NULL)';
BEGIN
  PERFORM pg_catalog.set_config('search_path','pg_catalog,pg_temp',true);
  LOCK TABLE huetix_m0.orders, huetix_m0.fixed_fiat_callback_versions IN ACCESS EXCLUSIVE MODE NOWAIT;
  IF NOT ((SELECT count(*)=19 AND min(version)=1 AND max(version)=19 AND count(DISTINCT runtime_role)=1
      AND count(*) FILTER (WHERE version=19 AND name='fixed-fiat-hard-off-v1'
        AND checksum='0360ecd00f9e7b419b60872b758d38842e9479d674d7b12df69654cab267fae1')=1
      FROM huetix_m0.schema_migrations) IS TRUE)
  THEN RAISE EXCEPTION 'fixed fiat read/drain predecessor mismatch' USING ERRCODE='HTF01'; END IF;
  SELECT runtime_role::name INTO STRICT role_name FROM huetix_m0.schema_migrations WHERE version=19;
  SELECT oid INTO role_id FROM pg_roles r WHERE rolname=role_name AND rolcanlogin
    AND NOT (rolinherit OR rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
    AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE r.oid IN (m.member,m.roleid));

  IF NOT ((
    role_id IS NOT NULL AND role_name<>current_user AND current_user=session_user
    AND NOT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid())
    AND EXISTS (SELECT FROM pg_namespace WHERE nspname='huetix_m0' AND pg_get_userbyid(nspowner)=current_user)
    AND has_schema_privilege(role_id,'huetix_m0','USAGE') AND NOT has_schema_privilege(role_id,'huetix_m0','CREATE')
    AND (SELECT count(*)=2 AND bool_and(relkind='r' AND relpersistence='p' AND NOT relispartition
       AND NOT relrowsecurity AND NOT relforcerowsecurity AND pg_get_userbyid(relowner)=current_user)
       FROM pg_class WHERE oid IN (oid_orders,oid_binding))
    AND (SELECT count(*)=2 AND count(DISTINCT p.oid)=2
       AND bool_and(g.grantee=role_id AND g.grantor=p.relowner AND g.privilege_type='SELECT' AND NOT g.is_grantable)
       FROM pg_class p CROSS JOIN LATERAL aclexplode(COALESCE(p.relacl,acldefault('r',p.relowner))) g
       WHERE p.oid IN (oid_orders,oid_binding) AND g.grantee<>p.relowner)
    AND NOT has_table_privilege(role_id,oid_orders,'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
    AND NOT has_table_privilege(role_id,oid_binding,'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
    AND NOT has_any_column_privilege(role_id,oid_binding,'INSERT,UPDATE,REFERENCES')
    AND (SELECT count(*)=69 AND count(*) FILTER (WHERE attname::text=ANY(legacy))=67
       AND count(*) FILTER (WHERE attname IN ('fixed_fiat_terms_v1','fixed_fiat_callback_version')
         AND atttypid=CASE attname WHEN 'fixed_fiat_terms_v1' THEN 'jsonb'::regtype ELSE 'int8'::regtype END
         AND NOT attnotnull AND NOT atthasdef AND attidentity='' AND attgenerated=''
         AND COALESCE(cardinality(attacl),0)=0)=2
       AND bool_and(has_column_privilege(role_id,oid_orders,attnum,'SELECT')
         AND has_column_privilege(role_id,oid_orders,attnum,'INSERT')=(attname::text=ANY(legacy))
         AND has_column_privilege(role_id,oid_orders,attnum,'UPDATE')=(attname='status')
         AND NOT has_column_privilege(role_id,oid_orders,attnum,'REFERENCES,INSERT WITH GRANT OPTION,UPDATE WITH GRANT OPTION,SELECT WITH GRANT OPTION'))
       FROM pg_attribute WHERE attrelid=oid_orders AND attnum>0 AND NOT attisdropped)
    AND (SELECT count(*)=68 AND count(*) FILTER (WHERE g.privilege_type='INSERT')=67
       AND count(*) FILTER (WHERE g.privilege_type='UPDATE' AND a.attname='status')=1
       AND bool_and(a.attname::text=ANY(legacy) AND g.grantee=role_id AND g.grantor=p.relowner AND NOT g.is_grantable)
       FROM pg_class p JOIN pg_attribute a ON a.attrelid=p.oid
       CROSS JOIN LATERAL aclexplode(CASE WHEN cardinality(a.attacl)>0 THEN a.attacl END) g
       WHERE p.oid=oid_orders AND a.attnum>0 AND NOT a.attisdropped)
    ) IS TRUE)
  THEN RAISE EXCEPTION 'fixed fiat read/drain requires an exact isolated application fence' USING ERRCODE='HTF02'; END IF;

  IF NOT ((
    EXISTS (SELECT FROM pg_constraint c WHERE c.conrelid=oid_orders AND c.conname='m0_fixed_fiat_orders_off_v1'
      AND c.contype='c' AND c.convalidated AND c.conenforced AND c.conislocal AND NOT c.connoinherit
      AND c.conparentid=0 AND c.coninhcount=0
      AND convert_to(pg_get_expr(c.conbin,c.conrelid,false),'UTF8')
        =convert_to('((fixed_fiat_terms_v1 IS NULL) AND (fixed_fiat_callback_version IS NULL))','UTF8'))
    AND (SELECT count(*)=3 AND bool_and(a.attnotnull AND NOT a.atthasdef AND a.attidentity='' AND a.attgenerated=''
      AND a.atttypmod=-1 AND a.attcollation=t.typcollation
      AND COALESCE(cardinality(a.attacl),0)=0 AND CASE a.attnum
        WHEN 1 THEN a.attname='project_id' AND a.atttypid='text'::regtype
        WHEN 2 THEN a.attname='version' AND a.atttypid='int8'::regtype
        WHEN 3 THEN a.attname='profile' AND a.atttypid='text'::regtype
        ELSE FALSE END)
      FROM pg_attribute a JOIN pg_type t ON t.oid=a.atttypid
      WHERE a.attrelid=oid_binding AND a.attnum>0 AND NOT a.attisdropped)
    AND (SELECT count(*)=3 AND bool_and((c.convalidated AND c.conenforced AND c.conislocal
          AND c.conparentid=0 AND c.coninhcount=0 AND NOT c.condeferrable AND NOT c.condeferred
          AND CASE c.contype
            WHEN 'p' THEN c.conname='fixed_fiat_callback_versions_pkey' AND c.conkey=ARRAY[1,2]::int2[]
            WHEN 'f' THEN c.conname='fixed_fiat_callback_versions_project_id_version_fkey'
              AND c.conkey=ARRAY[1,2]::int2[] AND c.confrelid='huetix_m0.callback_versions'::regclass
              AND c.confkey=ARRAY[
                (SELECT attnum FROM pg_attribute WHERE attrelid=c.confrelid AND NOT attisdropped AND attname='project_id'),
                (SELECT attnum FROM pg_attribute WHERE attrelid=c.confrelid AND NOT attisdropped AND attname='version')]
              AND c.confmatchtype='s' AND c.confupdtype='a' AND c.confdeltype='a'
            WHEN 'c' THEN c.conname='fixed_fiat_callback_versions_profile_check'
              AND c.conkey=ARRAY[3]::int2[] AND NOT c.connoinherit
              AND convert_to(pg_get_expr(c.conbin,c.conrelid,false),'UTF8')
                =convert_to('(profile = ''huetix-paid-v2''::text)','UTF8')
            ELSE FALSE END) IS TRUE)
      FROM pg_constraint c WHERE c.conrelid=oid_binding AND c.contype IN ('p','f','c','u','x'))
    AND NOT EXISTS (SELECT FROM huetix_m0.fixed_fiat_callback_versions)
    ) IS TRUE)
  THEN RAISE EXCEPTION 'fixed fiat read/drain hard-OFF storage mismatch' USING ERRCODE='HTF03'; END IF;

  -- Exact literal expansion of the released USDC v3, BNB, TRON and
  -- Ethereum order CHECK bodies. PostgreSQL parses and deparses the
  -- trusted comparator on the same relation before the original is touched.
  ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_fixed_fiat_rd_predecessor_literal CHECK (
(
    (NOT eth_typed AND ((
    (NOT tron_typed AND ((((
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
  )) OR (method='bsc.bnb' AND usdc_watch_recipient IS NULL AND usdc_callback_profile IS NULL
  AND usdc_rate_usd_per_asset IS NULL AND usdc_base_amount IS NULL AND usdc_adjustment_amount IS NULL
  AND usdc_payable_amount IS NULL))))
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
 )))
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
 )
  ) NOT VALID;

  SELECT pg_get_expr(c.conbin,c.conrelid,false) INTO original
    FROM pg_constraint c WHERE c.conrelid='huetix_m0.orders'::regclass
      AND c.conname='m0_order_rail_shape_eth' AND c.contype='c' AND c.convalidated
      AND c.conenforced AND c.conislocal AND NOT c.connoinherit AND c.conparentid=0 AND c.coninhcount=0;
  SELECT pg_get_expr(c.conbin,c.conrelid,false) INTO STRICT expected
    FROM pg_constraint c WHERE c.conrelid='huetix_m0.orders'::regclass
      AND c.conname='m0_fixed_fiat_rd_predecessor_literal' AND c.contype='c';
  IF original IS NULL OR convert_to(original,'UTF8')<>convert_to(expected,'UTF8')
      OR length(original)-length(replace(original,needle,''))<>length(needle)
  THEN RAISE EXCEPTION 'fixed fiat read/drain original rail predicate mismatch' USING ERRCODE='HTF04'; END IF;

  ALTER TABLE huetix_m0.orders
    DROP CONSTRAINT m0_fixed_fiat_rd_predecessor_literal,
    DROP CONSTRAINT m0_fixed_fiat_orders_off_v1,
    DROP CONSTRAINT m0_order_rail_shape_eth,
    ALTER COLUMN price_usd DROP NOT NULL;
  EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_order_rail_shape_eth_fixed_fiat_read_drain CHECK (%s)',
    replace(expected,needle,'((rate_usd_per_usdt IS NOT NULL) OR (fixed_fiat_terms_v1 IS NOT NULL))'));

  -- SQL validates the immutable order envelope, not full quote authority.
  -- Future opted-in Go readers/writers must still validate complete saved
  -- terms, project authority, exact quote time and reservation.
  ALTER TABLE huetix_m0.orders
  ADD CONSTRAINT m0_fixed_fiat_read_drain_order_shape CHECK ((
    (fixed_fiat_terms_v1 IS NULL AND fixed_fiat_callback_version IS NULL AND price_usd IS NOT NULL)
    OR
    (fixed_fiat_terms_v1 IS NOT NULL AND fixed_fiat_callback_version IS NOT NULL
      AND fixed_fiat_callback_version=callback_version AND fixed_fiat_callback_version>0
      AND method='usdt.bep20' AND chain_id=56
      AND token_contract='0x55d398326f99059ff775485246999027b3197955'
      AND recipient IS NOT NULL AND start_height>0
      AND price_usd IS NULL AND rate_usd_per_usdt IS NULL
      AND jsonb_typeof(fixed_fiat_terms_v1)='object' AND octet_length(fixed_fiat_terms_v1::text)<=8192
      AND fixed_fiat_terms_v1->>'schema'='huetix-bsc-usdt-fixed-fiat-terms-v1'
      AND fixed_fiat_terms_v1#>>'{original_money,schema}'='huetix-original-money-v1'
      AND fixed_fiat_terms_v1#>>'{original_money,currency}'='RUB'
      AND fixed_fiat_terms_v1#>'{original_money,scale}'='2'::jsonb
      AND fixed_fiat_terms_v1#>>'{original_money,minor}' ~ '^[1-9][0-9]{0,30}$'
      AND fixed_fiat_terms_v1#>>'{original_money,decimal}' ~ '^(0|[1-9][0-9]{0,28})[.][0-9]{2}$'
      AND fixed_fiat_terms_v1#>>'{original_money,minor}'=
        ltrim(replace(fixed_fiat_terms_v1#>>'{original_money,decimal}','.',''),'0')
      AND fixed_fiat_terms_v1#>'{pair}' =
        '{"fiat":"RUB","method":"usdt.bep20","chain_id":56,"token_contract":"0x55d398326f99059ff775485246999027b3197955","asset_decimals":18,"rate_direction":"fiat_per_asset"}'::jsonb
      AND fixed_fiat_terms_v1#>'{quote_evidence,qualified_pair}'=fixed_fiat_terms_v1#>'{pair}'
      AND fixed_fiat_terms_v1#>>'{quote_evidence,mode}'='MANUAL'
      AND fixed_fiat_terms_v1#>>'{quote_evidence,source}'='operator-manual'
      AND fixed_fiat_terms_v1#>>'{quote_evidence,source_revision}'=quote_source_version
      AND amount_policy='bsc-usdt-fiat-cent-half-up-v1'
      AND fixed_fiat_terms_v1#>>'{allocation,algorithm}'=amount_policy
      AND base_usdt IS NOT NULL AND adjustment_usdt IS NOT NULL
      AND base_usdt>0 AND base_usdt<'Infinity'::numeric AND base_usdt=trunc(base_usdt,2)
      AND adjustment_usdt>=0 AND adjustment_usdt<=0.04 AND adjustment_usdt=trunc(adjustment_usdt,2)
      AND payable_usdt=base_usdt+adjustment_usdt
      AND fixed_fiat_terms_v1#>>'{allocation,base_asset}'=trunc(base_usdt,2)::text
      AND fixed_fiat_terms_v1#>>'{allocation,adjustment_asset}'=trunc(adjustment_usdt,2)::text
      AND fixed_fiat_terms_v1#>>'{allocation,payable_asset}'=trunc(payable_usdt,2)::text
      AND fixed_fiat_terms_v1#>>'{allocation,payable_raw}'=trunc(payable_raw)::text
      AND fixed_fiat_terms_v1#>'{allocation,adjustment_cents}'=to_jsonb((adjustment_usdt*100)::integer)
      AND created_at=date_trunc('second',created_at) AND expires_at=created_at+interval '1200 seconds')
    ) IS TRUE),
  ADD CONSTRAINT m0_fixed_fiat_read_drain_order_callback FOREIGN KEY(project_id,fixed_fiat_callback_version)
    REFERENCES huetix_m0.fixed_fiat_callback_versions(project_id,version);
END $fixed_fiat_read_drain$;
