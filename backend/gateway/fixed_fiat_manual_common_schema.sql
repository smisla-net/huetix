-- Unregistered additive successor to the exact V21 OFF storage. Existing
-- release DDL, signed callback bytes and existing row meanings do not change.
-- No policy, runtime EXECUTE grant, role change, mount or activation here.
SET LOCAL search_path TO pg_catalog,pg_temp;
SELECT pg_catalog.pg_stat_clear_snapshot();

DO $manual_common_predecessor$
DECLARE
    ro oid;
    actor oid;
    orders oid:='huetix_m0.orders'::regclass;
    callbacks oid:='huetix_m0.fixed_fiat_callback_versions'::regclass;
    legacy_order constant text:=$legacy_order$(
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
    ) IS TRUE$legacy_order$;
    common_order constant text:=$common_order$
(fixed_fiat_terms_v1 IS NOT NULL AND fixed_fiat_callback_version>0
 AND fixed_fiat_callback_version=callback_version
 AND method='usdt.bep20' AND chain_id=56 AND token_contract='0x55d398326f99059ff775485246999027b3197955'
 AND recipient IS NOT NULL AND start_height>0 AND price_usd IS NULL AND rate_usd_per_usdt IS NULL
 AND pg_catalog.jsonb_typeof(fixed_fiat_terms_v1)='object' AND pg_catalog.octet_length(fixed_fiat_terms_v1::text)<=8192
 AND fixed_fiat_terms_v1->>'schema'='huetix-bsc-usdt-manual-fiat-terms-v2'
 AND fixed_fiat_terms_v1#>>'{original_money,schema}'='huetix-manual-original-money-v2'
 AND fixed_fiat_terms_v1#>'{original_money,scale}'=pg_catalog.to_jsonb(CASE fixed_fiat_terms_v1#>>'{original_money,currency}' WHEN 'JPY' THEN 0 WHEN 'KRW' THEN 0 WHEN 'VND' THEN 0 WHEN 'CLP' THEN 0 WHEN 'KWD' THEN 3 WHEN 'BHD' THEN 3 WHEN 'OMR' THEN 3 WHEN 'USD' THEN 2 WHEN 'EUR' THEN 2 WHEN 'CHF' THEN 2 WHEN 'GBP' THEN 2 WHEN 'CNY' THEN 2 WHEN 'RUB' THEN 2 WHEN 'UAH' THEN 2 WHEN 'BYN' THEN 2 WHEN 'KZT' THEN 2 WHEN 'PLN' THEN 2 WHEN 'CZK' THEN 2 WHEN 'NOK' THEN 2 WHEN 'SEK' THEN 2 WHEN 'DKK' THEN 2 WHEN 'AUD' THEN 2 WHEN 'CAD' THEN 2 WHEN 'NZD' THEN 2 WHEN 'SGD' THEN 2 WHEN 'HKD' THEN 2 WHEN 'INR' THEN 2 WHEN 'TRY' THEN 2 WHEN 'AED' THEN 2 WHEN 'SAR' THEN 2 END)
 AND fixed_fiat_terms_v1#>>'{original_money,minor}' COLLATE pg_catalog."C" ~ '^[1-9][0-9]{0,31}$'
 AND (CASE fixed_fiat_terms_v1#>>'{original_money,scale}'
      WHEN '0' THEN fixed_fiat_terms_v1#>>'{original_money,decimal}' COLLATE pg_catalog."C" ~ '^[1-9][0-9]{0,28}$'
      WHEN '2' THEN fixed_fiat_terms_v1#>>'{original_money,decimal}' COLLATE pg_catalog."C" ~ '^(0|[1-9][0-9]{0,28})[.][0-9]{2}$'
      WHEN '3' THEN fixed_fiat_terms_v1#>>'{original_money,decimal}' COLLATE pg_catalog."C" ~ '^(0|[1-9][0-9]{0,28})[.][0-9]{3}$'
      ELSE false END)
 AND fixed_fiat_terms_v1#>>'{original_money,minor}'=pg_catalog.ltrim(pg_catalog.replace(fixed_fiat_terms_v1#>>'{original_money,decimal}','.',''),'0')
 AND fixed_fiat_terms_v1#>'{pair}'=pg_catalog.jsonb_build_object('fiat',fixed_fiat_terms_v1#>>'{original_money,currency}',
      'method','usdt.bep20','chain_id',56,'token_contract','0x55d398326f99059ff775485246999027b3197955','asset_decimals',18,'rate_direction','fiat_per_asset')
 AND fixed_fiat_terms_v1#>'{manual_rule,pair}'=fixed_fiat_terms_v1#>'{pair}'
 AND fixed_fiat_terms_v1#>>'{manual_rule,project_id}'=project_id
 AND fixed_fiat_terms_v1#>>'{manual_rule,project_revision}'=quote_source_version
 AND amount_policy='bsc-usdt-manual-fiat-cent-half-up-v2'
 AND fixed_fiat_terms_v1#>>'{allocation,algorithm}'=amount_policy
 AND fixed_fiat_terms_v1#>>'{allocation,policy_revision}'=fixed_fiat_terms_v1#>>'{manual_rule,policy_revision}'
 AND base_usdt IS NOT NULL AND adjustment_usdt IS NOT NULL AND base_usdt>0 AND base_usdt<'Infinity'::numeric
 AND base_usdt=pg_catalog.trunc(base_usdt,2) AND adjustment_usdt BETWEEN 0 AND 0.04
 AND adjustment_usdt=pg_catalog.trunc(adjustment_usdt,2) AND payable_usdt=base_usdt+adjustment_usdt
 AND fixed_fiat_terms_v1#>>'{allocation,base_asset}'=pg_catalog.trunc(base_usdt,2)::text
 AND fixed_fiat_terms_v1#>>'{allocation,adjustment_asset}'=pg_catalog.trunc(adjustment_usdt,2)::text
 AND fixed_fiat_terms_v1#>>'{allocation,payable_asset}'=pg_catalog.trunc(payable_usdt,2)::text
 AND fixed_fiat_terms_v1#>>'{allocation,payable_raw}'=pg_catalog.trunc(payable_raw)::text
 AND fixed_fiat_terms_v1#>'{allocation,adjustment_cents}'=pg_catalog.to_jsonb((adjustment_usdt*100)::integer)
 AND created_at=pg_catalog.date_trunc('second',created_at) AND expires_at=created_at+interval '1200 seconds'
) IS TRUE$common_order$;
    legacy_callback constant text:=$legacy_cb$profile='huetix-paid-v2'$legacy_cb$;
BEGIN
    LOCK TABLE huetix_m0.orders,huetix_m0.fixed_fiat_callback_versions IN ACCESS EXCLUSIVE MODE NOWAIT;
    IF current_user<>session_user OR pg_catalog.current_setting('server_version_num')<>'180006'
       OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
       OR pg_catalog.getdatabaseencoding()<>'UTF8'
       OR pg_catalog.pg_is_in_recovery()
       OR EXISTS (SELECT FROM pg_catalog.pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid())
       OR NOT ((SELECT count(*)=21 AND min(version)=1 AND max(version)=21 AND count(DISTINCT runtime_role)=1
          AND count(*) FILTER (WHERE version=21 AND name='fixed-fiat-manual-rub-issuer-v1'
            AND checksum='ec5a47752050fb8c36d712b565b1e105fa2ea0c7c0065b4aebb24c5384a7e031')=1
          FROM huetix_m0.schema_migrations) IS TRUE) THEN
        RAISE EXCEPTION 'common manual fiat exact predecessor required' USING ERRCODE='HMC01';
    END IF;
    SELECT nspowner INTO ro FROM pg_namespace WHERE nspname='huetix_m0' AND pg_get_userbyid(nspowner)=current_user;
    SELECT r.oid INTO actor FROM pg_roles r JOIN huetix_m0.schema_migrations l
      ON l.version=21 AND l.runtime_role=r.rolname
      WHERE r.rolname<>session_user AND r.rolcanlogin
        AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
        AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE r.oid IN (m.member,m.roleid));
    IF ro IS NULL OR actor IS NULL OR NOT has_schema_privilege(actor,'huetix_m0','USAGE')
       OR has_schema_privilege(actor,'huetix_m0','CREATE,USAGE WITH GRANT OPTION')
       OR has_function_privilege(actor,'huetix_m0.issue_manual_rub_v1(text,text,text,text,bigint,bigint,jsonb)','EXECUTE')
       OR has_table_privilege(actor,orders,'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
       OR has_column_privilege(actor,orders,'fixed_fiat_terms_v1','INSERT,UPDATE,REFERENCES')
       OR has_column_privilege(actor,orders,'fixed_fiat_callback_version','INSERT,UPDATE,REFERENCES')
       OR has_table_privilege(actor,callbacks,'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
       OR has_any_column_privilege(actor,callbacks,'INSERT,UPDATE,REFERENCES')
       OR NOT ((SELECT count(*)=2 AND bool_and(relowner=ro AND relkind='r' AND relpersistence='p' AND NOT relispartition
                         AND NOT relrowsecurity AND NOT relforcerowsecurity AND NOT relhasrules)
                 FROM pg_class WHERE oid IN (orders,callbacks)) IS TRUE)
       OR NOT EXISTS (SELECT FROM pg_constraint c WHERE c.conrelid=orders
            AND c.conname='m0_fixed_fiat_read_drain_order_callback' AND c.contype='f' AND c.confrelid=callbacks
            AND c.convalidated AND c.conenforced AND NOT c.condeferrable) THEN
        RAISE EXCEPTION 'common manual fiat fenced owner and runtime required' USING ERRCODE='HMC02';
    END IF;

    -- Reparse only the exact known prior check expressions into temporary
    -- constraints on the same attributes. Compare trusted PG deparse bytes
    -- before replacing either validated historical expression, without
    -- normalizing quotes or guessing the identity of a callback check.
    EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_common_legacy_order_witness CHECK (%s) NOT VALID',legacy_order);
    EXECUTE format('ALTER TABLE huetix_m0.fixed_fiat_callback_versions ADD CONSTRAINT m0_common_legacy_callback_witness CHECK (%s) NOT VALID',legacy_callback);
    IF NOT ((SELECT count(*)=2 AND bool_and(
      old.convalidated AND old.conenforced AND NOT old.condeferrable AND old.conislocal
      AND witness.conenforced AND witness.conislocal
      AND pg_catalog.convert_to(pg_catalog.pg_get_expr(old.conbin,old.conrelid),'UTF8')=
          pg_catalog.convert_to(pg_catalog.pg_get_expr(witness.conbin,witness.conrelid),'UTF8'))
      FROM pg_constraint old JOIN pg_constraint witness ON witness.conrelid=old.conrelid
      WHERE old.contype='c' AND witness.contype='c' AND
        ((old.conrelid=orders AND old.conname='m0_fixed_fiat_read_drain_order_shape'
           AND witness.conname='m0_common_legacy_order_witness') OR
         (old.conrelid=callbacks AND old.conname='fixed_fiat_callback_versions_profile_check'
           AND witness.conname='m0_common_legacy_callback_witness'))) IS TRUE) THEN
        RAISE EXCEPTION 'common manual fiat legacy predicate mismatch' USING ERRCODE='HMC03';
    END IF;
    ALTER TABLE huetix_m0.orders DROP CONSTRAINT m0_common_legacy_order_witness,
      DROP CONSTRAINT m0_fixed_fiat_read_drain_order_shape;
    EXECUTE format('ALTER TABLE huetix_m0.orders ADD CONSTRAINT m0_fixed_fiat_read_drain_order_shape CHECK (((%s) OR (%s)) IS TRUE)',legacy_order,common_order);
    ALTER TABLE huetix_m0.fixed_fiat_callback_versions DROP CONSTRAINT m0_common_legacy_callback_witness,
      DROP CONSTRAINT fixed_fiat_callback_versions_profile_check,
      ADD CONSTRAINT fixed_fiat_callback_versions_profile_check CHECK (profile IN ('huetix-paid-v2','huetix-paid-v3'));
END $manual_common_predecessor$;

CREATE FUNCTION huetix_m0.manual_fiat_minor_scale_v2(code text) RETURNS integer
LANGUAGE sql IMMUTABLE STRICT SET search_path=pg_catalog,pg_temp
AS $scale$ SELECT CASE code COLLATE pg_catalog."C" WHEN 'USD' THEN 2
    WHEN 'EUR' THEN 2
    WHEN 'CHF' THEN 2
    WHEN 'GBP' THEN 2
    WHEN 'JPY' THEN 0
    WHEN 'CNY' THEN 2
    WHEN 'RUB' THEN 2
    WHEN 'UAH' THEN 2
    WHEN 'BYN' THEN 2
    WHEN 'KZT' THEN 2
    WHEN 'PLN' THEN 2
    WHEN 'CZK' THEN 2
    WHEN 'NOK' THEN 2
    WHEN 'SEK' THEN 2
    WHEN 'DKK' THEN 2
    WHEN 'AUD' THEN 2
    WHEN 'CAD' THEN 2
    WHEN 'NZD' THEN 2
    WHEN 'SGD' THEN 2
    WHEN 'HKD' THEN 2
    WHEN 'INR' THEN 2
    WHEN 'TRY' THEN 2
    WHEN 'AED' THEN 2
    WHEN 'SAR' THEN 2
    WHEN 'KWD' THEN 3
    WHEN 'BHD' THEN 3
    WHEN 'OMR' THEN 3
    WHEN 'KRW' THEN 0
    WHEN 'VND' THEN 0
    WHEN 'CLP' THEN 0
    ELSE NULL END $scale$;

CREATE FUNCTION huetix_m0.manual_fiat_utc_v2(at_time timestamptz) RETURNS text
LANGUAGE sql IMMUTABLE STRICT SET search_path=pg_catalog,pg_temp
AS $utc$
 SELECT pg_catalog.to_char(at_time AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS') ||
    CASE WHEN micro='' THEN '' ELSE '.'||micro END || 'Z'
 FROM (SELECT pg_catalog.rtrim(pg_catalog.to_char(at_time AT TIME ZONE 'UTC','US'),'0') AS micro) f
$utc$;

-- No default rate. The singleton generation is a policy/origin pin, not a
-- global price. Each eligible pair needs an explicit current project rule.
CREATE TABLE huetix_m0.manual_fiat_installation_v2 (
    singleton boolean PRIMARY KEY CHECK (singleton),
    revision text COLLATE pg_catalog."C" NOT NULL CHECK (revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'),
    checkout_origin text COLLATE pg_catalog."C" NOT NULL,
    CHECK (pg_catalog.octet_length(checkout_origin)<=480
       AND checkout_origin ~ '^https://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?[.])+([a-z][a-z0-9-]{0,61}[a-z0-9])(:[1-9][0-9]{0,4})?$'
       AND pg_catalog.length(pg_catalog.split_part(pg_catalog.substr(checkout_origin,9),':',1))<=253
       AND pg_catalog.split_part(pg_catalog.substr(checkout_origin,9),':',1) !~ '[.](localhost|local|internal|home[.]arpa)$'
       AND (CASE WHEN pg_catalog.split_part(pg_catalog.substr(checkout_origin,9),':',2)='' THEN true
                 WHEN pg_catalog.split_part(pg_catalog.substr(checkout_origin,9),':',2) ~ '^[1-9][0-9]{0,4}$'
                 THEN pg_catalog.split_part(pg_catalog.substr(checkout_origin,9),':',2)::integer<=65535
                 ELSE false END))
);

CREATE TABLE huetix_m0.manual_fiat_rule_revision_v2 (
    project_id text COLLATE pg_catalog."C" NOT NULL REFERENCES huetix_m0.projects(id),
    fiat text COLLATE pg_catalog."C" NOT NULL,
    minor_scale smallint NOT NULL,
    project_revision text COLLATE pg_catalog."C" NOT NULL,
    global_revision text COLLATE pg_catalog."C" NOT NULL,
    policy_revision text COLLATE pg_catalog."C" NOT NULL,
    actor_id text COLLATE pg_catalog."C" NOT NULL,
    recipient text COLLATE pg_catalog."C" NOT NULL,
    callback_version bigint NOT NULL CHECK (callback_version>0),
    fiat_per_asset text COLLATE pg_catalog."C" NOT NULL,
    recorded_at timestamptz NOT NULL,
    starts_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    min_fiat_minor text COLLATE pg_catalog."C" NOT NULL,
    max_fiat_minor text COLLATE pg_catalog."C" NOT NULL,
    min_fiat_per_asset text COLLATE pg_catalog."C" NOT NULL,
    max_fiat_per_asset text COLLATE pg_catalog."C" NOT NULL,
    max_adjustment_cents smallint NOT NULL CHECK (max_adjustment_cents BETWEEN 0 AND 4),
    PRIMARY KEY (project_id,fiat,project_revision),
    FOREIGN KEY (project_id,recipient) REFERENCES huetix_m0.recipients(project_id,address),
    FOREIGN KEY (project_id,callback_version) REFERENCES huetix_m0.fixed_fiat_callback_versions(project_id,version),
    CHECK ((minor_scale=huetix_m0.manual_fiat_minor_scale_v2(fiat)) IS TRUE),
    CHECK (project_revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'
       AND global_revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'
       AND policy_revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'
       AND actor_id ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'),
    CHECK (recipient ~ '^0x[0-9a-f]{40}$'
       AND recipient NOT IN ('0x0000000000000000000000000000000000000000','0x55d398326f99059ff775485246999027b3197955')),
    CHECK (recorded_at>'0001-01-01T00:00:00Z'::timestamptz AND recorded_at<=starts_at AND starts_at<expires_at
       AND expires_at<'10000-01-01T00:00:00Z'::timestamptz),
    CHECK (CASE WHEN min_fiat_minor ~ '^[1-9][0-9]{0,31}$' AND max_fiat_minor ~ '^[1-9][0-9]{0,31}$'
                  AND greatest(pg_catalog.length(min_fiat_minor),pg_catalog.length(max_fiat_minor))<=29+minor_scale
                  THEN min_fiat_minor::numeric<=max_fiat_minor::numeric ELSE false END),
    CHECK (CASE WHEN fiat_per_asset ~ '^(0|[1-9][0-9]*)([.][0-9]+)?$'
         AND min_fiat_per_asset ~ '^(0|[1-9][0-9]*)([.][0-9]+)?$'
         AND max_fiat_per_asset ~ '^(0|[1-9][0-9]*)([.][0-9]+)?$'
         AND greatest(pg_catalog.octet_length(pg_catalog.replace(fiat_per_asset,'.','')),
             pg_catalog.octet_length(pg_catalog.replace(min_fiat_per_asset,'.','')),
             pg_catalog.octet_length(pg_catalog.replace(max_fiat_per_asset,'.','')))<=64
         THEN min_fiat_per_asset::numeric>0 AND fiat_per_asset::numeric BETWEEN min_fiat_per_asset::numeric AND max_fiat_per_asset::numeric
         ELSE false END)
);

CREATE TABLE huetix_m0.manual_fiat_rule_head_v2 (
    project_id text COLLATE pg_catalog."C" NOT NULL,
    fiat text COLLATE pg_catalog."C" NOT NULL,
    project_revision text COLLATE pg_catalog."C" NOT NULL,
    PRIMARY KEY (project_id,fiat),
    FOREIGN KEY (project_id,fiat,project_revision)
        REFERENCES huetix_m0.manual_fiat_rule_revision_v2(project_id,fiat,project_revision)
);

-- Publish heads only under the same authenticated project lock used for
-- issues. The installation publisher never acquires project/recipient locks
-- after updating the shared generation. A deleted head means OFF, not use
-- another project's or currency's rule. Old revisions cannot be modified.
CREATE FUNCTION huetix_m0.manual_fiat_rule_fence_v2() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,pg_temp
AS $rule_fence$
DECLARE
    project text;
BEGIN
    IF TG_TABLE_SCHEMA<>'huetix_m0' OR TG_TABLE_NAME NOT IN ('manual_fiat_rule_head_v2','manual_fiat_rule_revision_v2')
       OR (TG_TABLE_NAME='manual_fiat_rule_revision_v2' AND TG_OP<>'INSERT') THEN
        RAISE EXCEPTION 'manual fiat revision is immutable' USING ERRCODE='HMC04';
    END IF;
    IF TG_OP='DELETE' THEN project:=OLD.project_id;
    ELSE
        project:=NEW.project_id;
        IF TG_OP='UPDATE' AND (OLD.project_id,OLD.fiat) IS DISTINCT FROM (NEW.project_id,NEW.fiat) THEN
            RAISE EXCEPTION 'manual fiat rule scope is immutable' USING ERRCODE='HMC04';
        END IF;
    END IF;
    PERFORM FROM huetix_m0.projects p WHERE p.id=project FOR UPDATE;
    IF NOT FOUND THEN RAISE EXCEPTION 'manual fiat rule scope missing' USING ERRCODE='HMC04'; END IF;
    IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$rule_fence$;

CREATE TRIGGER manual_fiat_rule_revision_fence_v2 BEFORE INSERT OR UPDATE OR DELETE ON huetix_m0.manual_fiat_rule_revision_v2
FOR EACH ROW EXECUTE FUNCTION huetix_m0.manual_fiat_rule_fence_v2();
CREATE TRIGGER manual_fiat_rule_head_fence_v2 BEFORE INSERT OR UPDATE OR DELETE ON huetix_m0.manual_fiat_rule_head_v2
FOR EACH ROW EXECUTE FUNCTION huetix_m0.manual_fiat_rule_fence_v2();

CREATE FUNCTION huetix_m0.manual_fiat_role_v2() RETURNS boolean
LANGUAGE sql STABLE SECURITY INVOKER SET search_path=pg_catalog,pg_temp
AS $authority$
 SELECT current_user<>session_user AND pg_catalog.current_setting('transaction_isolation')='read committed'
    AND EXISTS (
      SELECT FROM huetix_m0.schema_migrations l JOIN pg_catalog.pg_roles r ON r.rolname=l.runtime_role
      WHERE l.name='fixed-fiat-manual-common-v2' AND r.rolname=session_user AND r.rolcanlogin
        AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
        AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members x WHERE r.oid IN (x.roleid,x.member))
        AND NOT pg_catalog.has_schema_privilege(r.oid,'huetix_m0','CREATE,USAGE WITH GRANT OPTION')
        AND NOT pg_catalog.has_table_privilege(r.oid,'huetix_m0.orders','INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
        AND NOT pg_catalog.has_column_privilege(r.oid,'huetix_m0.orders','fixed_fiat_terms_v1','INSERT,UPDATE,REFERENCES')
        AND NOT pg_catalog.has_column_privilege(r.oid,'huetix_m0.orders','fixed_fiat_callback_version','INSERT,UPDATE,REFERENCES')
        AND NOT pg_catalog.has_table_privilege(r.oid,'huetix_m0.fixed_fiat_callback_versions',
                  'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
        AND NOT pg_catalog.has_any_column_privilege(r.oid,'huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,REFERENCES')
        AND NOT EXISTS (SELECT FROM pg_catalog.pg_class c WHERE c.oid IN (
            'huetix_m0.manual_fiat_installation_v2'::regclass,'huetix_m0.manual_fiat_rule_revision_v2'::regclass,
            'huetix_m0.manual_fiat_rule_head_v2'::regclass)
          AND (pg_catalog.has_table_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
            OR pg_catalog.has_any_column_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
    )
$authority$;

-- Shared, owner-only rule selector. Roles with the two separate capabilities
-- below still need normal outer merchant authorization; neither capability
-- grants private rule table access, changes a head, or takes a cursor lock.
CREATE FUNCTION huetix_m0.manual_fiat_select_v2(p_project text,p_method text,p_fiat text)
RETURNS TABLE(doc jsonb,bound_version bigint,bound_recipient text,bound_origin text)
LANGUAGE plpgsql VOLATILE SECURITY INVOKER SET search_path=pg_catalog,pg_temp
AS $select_rule$
DECLARE
    r huetix_m0.manual_fiat_rule_revision_v2%ROWTYPE;
    i huetix_m0.manual_fiat_installation_v2%ROWTYPE;
    addr text;
    now_at timestamptz;
    pair jsonb;
BEGIN
    IF NOT huetix_m0.manual_fiat_role_v2() OR p_method IS DISTINCT FROM 'usdt.bep20'
       OR p_project IS NULL OR p_project COLLATE pg_catalog."C" !~ '^prj_[0-9a-f]{32}$'
       OR p_fiat IS NULL OR pg_catalog.octet_length(p_fiat)<>3
       OR huetix_m0.manual_fiat_minor_scale_v2(p_fiat) IS NULL THEN RETURN; END IF;
    SELECT p.current_address INTO addr FROM huetix_m0.projects p WHERE p.id=p_project FOR UPDATE OF p;
    IF NOT FOUND OR addr IS NULL THEN RETURN; END IF;
    SELECT h.* INTO r FROM huetix_m0.manual_fiat_rule_head_v2 a
      JOIN huetix_m0.manual_fiat_rule_revision_v2 h USING(project_id,fiat,project_revision)
      WHERE a.project_id=p_project AND a.fiat=p_fiat;
    IF NOT FOUND OR r.recipient IS DISTINCT FROM addr OR NOT EXISTS (SELECT
      FROM huetix_m0.fixed_fiat_callback_versions x JOIN huetix_m0.callback_versions c USING(project_id,version)
      WHERE x.project_id=p_project AND x.version=r.callback_version AND x.profile='huetix-paid-v3') THEN RETURN; END IF;
    SELECT x.* INTO i FROM huetix_m0.manual_fiat_installation_v2 x WHERE x.singleton FOR SHARE OF x;
    IF NOT FOUND OR i.revision IS DISTINCT FROM r.global_revision THEN RETURN; END IF;
    now_at:=pg_catalog.clock_timestamp();
    IF now_at<r.starts_at OR now_at>=r.expires_at THEN RETURN; END IF;
    pair:=pg_catalog.jsonb_build_object('fiat',r.fiat,'method','usdt.bep20','chain_id',56,
      'token_contract','0x55d398326f99059ff775485246999027b3197955','asset_decimals',18,'rate_direction','fiat_per_asset');
    doc:=pg_catalog.jsonb_build_object('pair',pair,'project_id',r.project_id,
      'global_revision',r.global_revision,'project_revision',r.project_revision,
      'actor_id',r.actor_id,'policy_revision',r.policy_revision,'fiat_per_asset',r.fiat_per_asset,
      'recorded_at',huetix_m0.manual_fiat_utc_v2(r.recorded_at),'starts_at',huetix_m0.manual_fiat_utc_v2(r.starts_at),
      'expires_at',huetix_m0.manual_fiat_utc_v2(r.expires_at),
      'bounds',pg_catalog.jsonb_build_object('min_fiat_minor',r.min_fiat_minor,'max_fiat_minor',r.max_fiat_minor,
         'min_fiat_per_asset',r.min_fiat_per_asset,'max_fiat_per_asset',r.max_fiat_per_asset,
         'max_adjustment_cents',r.max_adjustment_cents));
    bound_version:=r.callback_version; bound_recipient:=r.recipient; bound_origin:=i.checkout_origin;
    RETURN NEXT;
END;
$select_rule$;

CREATE FUNCTION huetix_m0.read_manual_fiat_rule_v2(p_project text,p_method text,p_fiat text)
RETURNS TABLE(rule jsonb,callback_version bigint)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,pg_temp SET TimeZone='UTC' SET DateStyle='ISO, YMD'
AS $read_rule$
 SELECT s.doc,s.bound_version FROM huetix_m0.manual_fiat_select_v2(p_project,p_method,p_fiat) s
$read_rule$;

-- Authority path is the same ordinary authorized transaction that already
-- owns the project and recipient locks. A false result may never be
-- committed as a new order by the caller. No clock proof from the caller,
-- case-insensitive currency remodule, repeat finance writer or catch-all
-- order fallback exists in this capability.
CREATE FUNCTION huetix_m0.issue_manual_fiat_v2(
    p_project text,p_recipient text,p_trade text,p_external text,p_height bigint,p_callback bigint,p_terms jsonb
) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,pg_temp SET TimeZone='UTC' SET DateStyle='ISO, YMD'
AS $issue_common$
DECLARE
    choice record;
    addr text;
    locked_height bigint;
    fiat text;
    scale integer;
    original text;
    minor_text text;
    issued_text text;
    rate_text text;
    minor numeric;
    numerator numeric;
    divisor numeric;
    base_cents numeric;
    max_step integer;
    chosen integer;
    raw numeric;
    issued timestamptz;
    created timestamptz;
    expires timestamptz;
    starts_at timestamptz;
    ends_at timestamptz;
    final_at timestamptz;
    expected jsonb;
    n bigint;
    token constant text:='0x55d398326f99059ff775485246999027b3197955';
    rail constant text:='usdt.bep20';
    alg constant text:='bsc-usdt-manual-fiat-cent-half-up-v2';
    quantum constant numeric:=10000000000000000;
    raw_cap constant numeric:=115792089237316195423570985008687907853269984665640564039457584007913129639935;
BEGIN
    IF NOT huetix_m0.manual_fiat_role_v2() OR NOT ((
      p_project COLLATE pg_catalog."C" ~ '^prj_[0-9a-f]{32}$'
      AND p_trade COLLATE pg_catalog."C" ~ '^[A-Za-z0-9]{18}$'
      AND p_recipient COLLATE pg_catalog."C" ~ '^0x[0-9a-f]{40}$'
      AND p_recipient NOT IN ('0x0000000000000000000000000000000000000000',token)
      AND p_height>0 AND p_callback>0
      AND pg_catalog.octet_length(p_external) BETWEEN 1 AND 128
      AND p_external COLLATE pg_catalog."C" !~ U&'[\0001-\001F\007F-\009F]'
      AND p_external COLLATE pg_catalog."C"=pg_catalog.btrim(p_external,
             U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000')
      AND pg_catalog.jsonb_typeof(p_terms)='object'
      AND pg_catalog.octet_length(p_terms::text) BETWEEN 1 AND 8192
      AND p_terms->>'schema'='huetix-bsc-usdt-manual-fiat-terms-v2'
    ) IS TRUE) THEN RETURN false; END IF;
    fiat:=p_terms#>>'{original_money,currency}';
    IF fiat IS NULL OR pg_catalog.octet_length(fiat)<>3 THEN RETURN false; END IF;
    scale:=huetix_m0.manual_fiat_minor_scale_v2(fiat);
    original:=p_terms#>>'{original_money,decimal}';
    minor_text:=p_terms#>>'{original_money,minor}';
    issued_text:=p_terms->>'issued_at';
    IF NOT ((
         CASE scale WHEN 0 THEN original COLLATE pg_catalog."C" ~ '^[1-9][0-9]{0,28}$'
            WHEN 2 THEN original COLLATE pg_catalog."C" ~ '^(0|[1-9][0-9]{0,28})[.][0-9]{2}$'
            WHEN 3 THEN original COLLATE pg_catalog."C" ~ '^(0|[1-9][0-9]{0,28})[.][0-9]{3}$'
            ELSE false END
         AND minor_text COLLATE pg_catalog."C" ~ '^[1-9][0-9]{0,31}$'
         AND pg_catalog.length(minor_text)<=29+scale
         AND minor_text COLLATE pg_catalog."C"=pg_catalog.ltrim(pg_catalog.replace(original,'.',''),'0')
         AND issued_text COLLATE pg_catalog."C" ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,6})?Z$'
    ) IS TRUE) THEN RETURN false; END IF;
    BEGIN
        issued:=issued_text::timestamptz;
        created:=pg_catalog.date_trunc('second',issued);
        expires:=created+interval '1200 seconds';
    EXCEPTION WHEN invalid_datetime_format OR datetime_field_overflow THEN RETURN false;
    END;
    IF issued_text IS DISTINCT FROM huetix_m0.manual_fiat_utc_v2(issued)
       OR issued<pg_catalog.transaction_timestamp()
       OR expires>='10000-01-01T00:00:00Z'::timestamptz THEN RETURN false; END IF;
    minor:=minor_text::numeric;

    SELECT p.current_address INTO addr FROM huetix_m0.projects p WHERE p.id=p_project FOR UPDATE OF p;
    IF NOT FOUND OR addr IS DISTINCT FROM p_recipient THEN RETURN false; END IF;
    SELECT r.start_height INTO locked_height FROM huetix_m0.recipients r
      WHERE r.project_id=p_project AND r.address=p_recipient FOR UPDATE OF r;
    IF NOT FOUND OR locked_height IS DISTINCT FROM p_height THEN RETURN false; END IF;
    SELECT s.* INTO choice FROM huetix_m0.manual_fiat_select_v2(p_project,rail,fiat) s;
    IF NOT FOUND OR choice.bound_recipient IS DISTINCT FROM p_recipient OR choice.bound_version IS DISTINCT FROM p_callback
       OR pg_catalog.convert_to((p_terms->'manual_rule')::text,'UTF8') IS DISTINCT FROM pg_catalog.convert_to(choice.doc::text,'UTF8')
       OR minor<(choice.doc#>>'{bounds,min_fiat_minor}')::numeric
       OR minor>(choice.doc#>>'{bounds,max_fiat_minor}')::numeric THEN RETURN false; END IF;
    starts_at:=(choice.doc->>'starts_at')::timestamptz;
    ends_at:=(choice.doc->>'expires_at')::timestamptz;
    IF issued<starts_at OR issued>=ends_at THEN RETURN false; END IF;

    -- Exact integer ratio. Normalizing crypto to cents does not assume
    -- that fiat is 2-decimal, and numeric division never rounds this ratio.
    rate_text:=choice.doc->>'fiat_per_asset';
    divisor:=pg_catalog.replace(rate_text,'.','')::numeric * ('1'||pg_catalog.repeat('0',scale))::numeric;
    numerator:=minor * ('1'||pg_catalog.repeat('0',2+pg_catalog.length(pg_catalog.split_part(rate_text,'.',2))))::numeric;
    base_cents:=pg_catalog.div(numerator,divisor)
        +CASE WHEN 2*pg_catalog.mod(numerator,divisor)>=divisor THEN 1 ELSE 0 END;
    max_step:=(choice.doc#>>'{bounds,max_adjustment_cents}')::integer;
    IF base_cents<1 OR (base_cents+max_step)*quantum>raw_cap THEN RETURN false; END IF;

    -- No fiat namespace in the reservation key. The allocation shares the
    -- same exact slots and stock receipt matching with RUB/V1 and USD/V1.
    -- The caller may release expired holds using the old ordinary path
    -- inside this transaction. This capability never deletes one.
    LOCK TABLE huetix_m0.orders,huetix_m0.amount_reservations IN ROW EXCLUSIVE MODE;
    SELECT a.step INTO chosen FROM pg_catalog.generate_series(0,max_step) a(step)
      WHERE NOT EXISTS (SELECT FROM huetix_m0.amount_reservations r
        WHERE r.chain_id=56 AND r.token_contract=token AND r.recipient=p_recipient AND r.payable_raw=(base_cents+a.step)*quantum)
      AND NOT EXISTS (SELECT FROM huetix_m0.orders o
        WHERE o.chain_id=56 AND o.token_contract=token AND o.recipient=p_recipient
          AND o.payable_raw=(base_cents+a.step)*quantum AND o.expires_at>created)
      ORDER BY a.step LIMIT 1;
    IF NOT FOUND THEN RETURN false; END IF;
    raw:=(base_cents+chosen)*quantum;
    expected:=pg_catalog.jsonb_build_object(
      'schema','huetix-bsc-usdt-manual-fiat-terms-v2',
      'original_money',pg_catalog.jsonb_build_object('schema','huetix-manual-original-money-v2',
        'currency',fiat,'minor',minor_text,'decimal',original,'scale',scale),
      'pair',choice.doc->'pair','manual_rule',choice.doc,'issued_at',issued_text,
      'allocation',pg_catalog.jsonb_build_object('algorithm',alg,'policy_revision',choice.doc->>'policy_revision',
        'base_asset',pg_catalog.trunc(base_cents*0.01,2)::text,
        'adjustment_asset',pg_catalog.trunc(chosen*0.01,2)::text,
        'payable_asset',pg_catalog.trunc((base_cents+chosen)*0.01,2)::text,
        'payable_raw',pg_catalog.trunc(raw)::text,'adjustment_cents',chosen));
    IF pg_catalog.convert_to(p_terms::text,'UTF8') IS DISTINCT FROM pg_catalog.convert_to(expected::text,'UTF8') THEN
        RETURN false;
    END IF;

    -- Do not lock the cursor (scanner and settlement use opposite domains).
    -- The guarded final insert uses the current readiness snapshot instead.
    BEGIN
        WITH sampled AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at), writing AS (
          INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,payable_raw,
            price_usd,rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,
            quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status,
            fixed_fiat_terms_v1,fixed_fiat_callback_version)
          SELECT p_trade,p_project,p_external,rail,56,token,p_recipient,raw,NULL,NULL,
            pg_catalog.trunc(base_cents*0.01,2),pg_catalog.trunc(chosen*0.01,2),pg_catalog.trunc((base_cents+chosen)*0.01,2),
            alg,choice.doc->>'project_revision',starts_at,choice.bound_origin||'/pay/checkout/'||p_trade,p_height,p_callback,
            created,expires,'waiting',expected,p_callback
          FROM sampled q WHERE issued<=q.at AND q.at>=starts_at AND q.at<ends_at AND q.at<expires
            AND EXISTS (SELECT FROM huetix_m0.recipients r JOIN huetix_m0.scan_cursors c ON c.recipient=r.address
              WHERE r.project_id=p_project AND r.address=p_recipient AND r.start_height=p_height
                AND c.checked AND NOT c.incident AND c.last_error IS NULL)
          ON CONFLICT DO NOTHING
          RETURNING trade_id,chain_id,token_contract,recipient,payable_raw,expires_at
        )
        INSERT INTO huetix_m0.amount_reservations(chain_id,token_contract,recipient,payable_raw,trade_id,expires_at)
          SELECT chain_id,token_contract,recipient,payable_raw,trade_id,expires_at FROM writing;
        GET DIAGNOSTICS n=ROW_COUNT;
        IF n NOT IN (0,1) THEN RAISE EXCEPTION 'manual fiat common cardinality' USING ERRCODE='HMC04'; END IF;
        IF n=0 THEN RAISE EXCEPTION 'manual fiat common not admitted' USING ERRCODE='HMC05'; END IF;
        final_at:=pg_catalog.clock_timestamp();
        IF final_at>=ends_at OR final_at>=expires OR final_at<issued OR final_at<starts_at THEN
            RAISE EXCEPTION 'manual fiat common issue window elapsed' USING ERRCODE='HMC05';
        END IF;
    EXCEPTION WHEN SQLSTATE 'HMC05' THEN RETURN false;
    END;
    RETURN true;
END;
$issue_common$;

REVOKE ALL ON TABLE huetix_m0.manual_fiat_installation_v2,huetix_m0.manual_fiat_rule_revision_v2,huetix_m0.manual_fiat_rule_head_v2 FROM PUBLIC;
REVOKE ALL ON FUNCTION
  huetix_m0.manual_fiat_minor_scale_v2(text),huetix_m0.manual_fiat_utc_v2(timestamptz),
  huetix_m0.manual_fiat_rule_fence_v2(),huetix_m0.manual_fiat_role_v2(),
  huetix_m0.manual_fiat_select_v2(text,text,text),huetix_m0.read_manual_fiat_rule_v2(text,text,text),
  huetix_m0.issue_manual_fiat_v2(text,text,text,text,bigint,bigint,jsonb) FROM PUBLIC;

DO $manual_common_acl$
BEGIN
    IF EXISTS (SELECT FROM pg_catalog.pg_class c
       CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
       WHERE c.oid IN ('huetix_m0.manual_fiat_installation_v2'::regclass,'huetix_m0.manual_fiat_rule_revision_v2'::regclass,
                       'huetix_m0.manual_fiat_rule_head_v2'::regclass) AND a.grantee<>c.relowner)
       OR EXISTS (SELECT FROM pg_catalog.pg_proc p
       CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
       WHERE p.oid IN ('huetix_m0.manual_fiat_minor_scale_v2(text)'::regprocedure,
                       'huetix_m0.manual_fiat_utc_v2(timestamptz)'::regprocedure,'huetix_m0.manual_fiat_rule_fence_v2()'::regprocedure,
                       'huetix_m0.manual_fiat_role_v2()'::regprocedure,'huetix_m0.manual_fiat_select_v2(text,text,text)'::regprocedure,
                       'huetix_m0.read_manual_fiat_rule_v2(text,text,text)'::regprocedure,
                       'huetix_m0.issue_manual_fiat_v2(text,text,text,text,bigint,bigint,jsonb)'::regprocedure)
          AND a.grantee<>p.proowner) THEN
       RAISE EXCEPTION 'common manual fiat unexpected default grants' USING ERRCODE='HMC02';
    END IF;
END $manual_common_acl$;
