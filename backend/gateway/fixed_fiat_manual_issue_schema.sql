-- Unregistered tail for the exact read/drain predecessor. No configured rule,
-- issuer EXECUTE grant, route, worker, default profile or migration ordinal.
DO $require_manual_rub_predecessor$
DECLARE
    actor_oid pg_catalog.oid;
BEGIN
    PERFORM pg_catalog.set_config('search_path','pg_catalog,pg_temp',true);
    IF current_user IS DISTINCT FROM session_user
       OR pg_catalog.getdatabaseencoding()<>'UTF8'
       OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
       OR NOT EXISTS (
           SELECT FROM pg_catalog.pg_namespace n
           WHERE n.nspname='huetix_m0' AND pg_catalog.pg_get_userbyid(n.nspowner)=current_user
       )
       OR NOT ((
           SELECT pg_catalog.count(*)=20 AND pg_catalog.min(version)=1 AND pg_catalog.max(version)=20
             AND pg_catalog.count(DISTINCT runtime_role)=1
             AND pg_catalog.count(*) FILTER (WHERE version=20 AND name='fixed-fiat-read-drain-v1'
                  AND checksum='1559663262dc44b742e1edf9251ed7494213b40f97f01c45d3faae39a3715315')=1
           FROM huetix_m0.schema_migrations
       ) IS TRUE) THEN
        RAISE EXCEPTION 'manual RUB issue predecessor required' USING ERRCODE='HTI01';
    END IF;
    SELECT r.oid INTO actor_oid FROM pg_catalog.pg_roles r
      JOIN huetix_m0.schema_migrations m ON m.version=20 AND m.runtime_role=r.rolname
      WHERE r.rolname<>current_user AND r.rolcanlogin
        AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
        AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members x WHERE r.oid IN (x.roleid,x.member));
    IF actor_oid IS NULL
       OR pg_catalog.has_schema_privilege(actor_oid,'huetix_m0','CREATE')
       OR pg_catalog.has_table_privilege(actor_oid,'huetix_m0.orders','INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
       OR pg_catalog.has_column_privilege(actor_oid,'huetix_m0.orders','fixed_fiat_terms_v1','INSERT,UPDATE,REFERENCES')
       OR pg_catalog.has_column_privilege(actor_oid,'huetix_m0.orders','fixed_fiat_callback_version','INSERT,UPDATE,REFERENCES')
       OR pg_catalog.has_table_privilege(actor_oid,'huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
       OR pg_catalog.has_any_column_privilege(actor_oid,'huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,REFERENCES')
       OR NOT EXISTS (
           SELECT FROM pg_catalog.pg_constraint c
           WHERE c.conrelid='huetix_m0.orders'::pg_catalog.regclass
             AND c.conname='m0_fixed_fiat_read_drain_order_callback' AND c.contype='f'
             AND c.confrelid='huetix_m0.fixed_fiat_callback_versions'::pg_catalog.regclass
             AND c.convalidated AND c.conenforced AND NOT c.condeferrable
       ) THEN
        RAISE EXCEPTION 'manual RUB issue fenced runtime required' USING ERRCODE='HTI02';
    END IF;
END;
$require_manual_rub_predecessor$;

-- The installation gate/URL is not patchable by a project or the issuer.
-- The installation publisher must not acquire project/recipient locks
-- after locking this singleton; project publication starts at projects.
CREATE TABLE huetix_m0.manual_rub_issue_installation_v1 (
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

-- An installation operator must publish a separately authorized revision and
-- make it current under the same project lock. Nothing seeds these objects.
-- The scope of this table is permanently RUB / usdt.bep20 / 56 / MANUAL,
-- no polymorphic currency, source, signer or caller-provided URL.
CREATE TABLE huetix_m0.manual_rub_issue_revision_v1 (
    project_id text COLLATE pg_catalog."C" NOT NULL REFERENCES huetix_m0.projects(id),
    revision text COLLATE pg_catalog."C" NOT NULL,
    installation_revision text COLLATE pg_catalog."C" NOT NULL,
    amount_revision text COLLATE pg_catalog."C" NOT NULL,
    actor_id text COLLATE pg_catalog."C" NOT NULL,
    recipient text COLLATE pg_catalog."C" NOT NULL,
    callback_version bigint NOT NULL CHECK (callback_version>0),
    fiat_per_usdt text COLLATE pg_catalog."C" NOT NULL,
    recorded_at timestamptz NOT NULL,
    starts_at timestamptz NOT NULL,
    ends_at timestamptz NOT NULL,
    min_fiat_minor numeric NOT NULL,
    max_fiat_minor numeric NOT NULL,
    min_fiat_per_usdt numeric NOT NULL,
    max_fiat_per_usdt numeric NOT NULL,
    max_adjustment_cents smallint NOT NULL CHECK (max_adjustment_cents BETWEEN 0 AND 4),
    PRIMARY KEY (project_id,revision),
    FOREIGN KEY (project_id,recipient) REFERENCES huetix_m0.recipients(project_id,address),
    FOREIGN KEY (project_id,callback_version) REFERENCES huetix_m0.fixed_fiat_callback_versions(project_id,version),
    CHECK (revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'
       AND installation_revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'
       AND amount_revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'
       AND actor_id ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$'),
    CHECK (recipient ~ '^0x[0-9a-f]{40}$'
       AND recipient NOT IN ('0x0000000000000000000000000000000000000000','0x55d398326f99059ff775485246999027b3197955')),
    CHECK (recorded_at>='0001-01-01T00:00:00Z'::timestamptz AND recorded_at<=starts_at AND starts_at<ends_at
       AND ends_at<'10000-01-01T00:00:00Z'::timestamptz),
    CHECK (min_fiat_minor>=1 AND min_fiat_minor=pg_catalog.trunc(min_fiat_minor)
       AND max_fiat_minor>=min_fiat_minor AND max_fiat_minor=pg_catalog.trunc(max_fiat_minor)
       AND max_fiat_minor<10000000000000000000000000000000),
    CHECK (min_fiat_per_usdt>0 AND max_fiat_per_usdt>=min_fiat_per_usdt AND max_fiat_per_usdt<'Infinity'::numeric
       AND CASE WHEN fiat_per_usdt ~ '^(0|[1-9][0-9]*)([.][0-9]+)?$'
           AND pg_catalog.octet_length(pg_catalog.replace(fiat_per_usdt,'.',''))<=64
           THEN fiat_per_usdt::numeric BETWEEN min_fiat_per_usdt AND max_fiat_per_usdt
           ELSE false END)
);

CREATE TABLE huetix_m0.manual_rub_issue_head_v1 (
    project_id text COLLATE pg_catalog."C" PRIMARY KEY,
    revision text COLLATE pg_catalog."C" NOT NULL,
    FOREIGN KEY (project_id,revision) REFERENCES huetix_m0.manual_rub_issue_revision_v1(project_id,revision)
);
REVOKE ALL ON TABLE huetix_m0.manual_rub_issue_installation_v1,huetix_m0.manual_rub_issue_revision_v1,
  huetix_m0.manual_rub_issue_head_v1 FROM PUBLIC;

CREATE FUNCTION huetix_m0.manual_rub_issue_rule_guard_v1() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,pg_temp
AS $rule_guard$
DECLARE
    p text;
BEGIN
    IF TG_TABLE_SCHEMA<>'huetix_m0' OR TG_TABLE_NAME NOT IN ('manual_rub_issue_head_v1','manual_rub_issue_revision_v1')
       OR (TG_TABLE_NAME='manual_rub_issue_revision_v1' AND TG_OP<>'INSERT') THEN
        RAISE EXCEPTION 'manual RUB issue rule is immutable' USING ERRCODE='HTI03';
    END IF;
    IF TG_OP='DELETE' THEN
        p:=OLD.project_id;
    ELSE
        p:=NEW.project_id;
        IF TG_OP='UPDATE' AND OLD.project_id IS DISTINCT FROM p THEN
            RAISE EXCEPTION 'manual RUB issue project is immutable' USING ERRCODE='HTI03';
        END IF;
    END IF;
    PERFORM FROM huetix_m0.projects x WHERE x.id=p FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'manual RUB issue project missing' USING ERRCODE='HTI03';
    END IF;
    IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$rule_guard$;
REVOKE ALL ON FUNCTION huetix_m0.manual_rub_issue_rule_guard_v1() FROM PUBLIC;
CREATE TRIGGER manual_rub_issue_revision_keep_v1 BEFORE INSERT OR UPDATE OR DELETE ON huetix_m0.manual_rub_issue_revision_v1
  FOR EACH ROW EXECUTE FUNCTION huetix_m0.manual_rub_issue_rule_guard_v1();
CREATE TRIGGER manual_rub_issue_head_fence_v1 BEFORE INSERT OR UPDATE OR DELETE ON huetix_m0.manual_rub_issue_head_v1
  FOR EACH ROW EXECUTE FUNCTION huetix_m0.manual_rub_issue_rule_guard_v1();

-- The native authenticated app checks merchant authorization (including
-- revocation) in the same, held project transaction before this capability.
-- A DB owner or database login is not a merchant; no merchant token or web
-- session is passed here. This is a narrow construction capability, not an
-- independent replacement for HTTP auth and not an operator-config writer.
CREATE FUNCTION huetix_m0.issue_manual_rub_v1(
    p_project text,p_external text,p_trade text,p_recipient text,p_height bigint,p_callback bigint,p_terms jsonb
) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path=pg_catalog,pg_temp SET TimeZone='UTC' SET DateStyle='ISO, YMD'
AS $issue$
DECLARE
    rule huetix_m0.manual_rub_issue_revision_v1%ROWTYPE;
    bound_origin text;
    bound_installation text;
    addr text;
    locked_height bigint;
    orig text;
    minor_text text;
    issued_text text;
    started_text text;
    received_text text;
    ends_text text;
    fresh_text text;
    issued timestamptz;
    created timestamptz;
    expires timestamptz;
    minor numeric;
    numerator numeric;
    divisor numeric;
    base_cents numeric;
    chosen integer;
    raw numeric;
    expected jsonb;
    n bigint;
    final_at timestamptz;
    rail constant text:='usdt.bep20';
    token constant text:='0x55d398326f99059ff775485246999027b3197955';
    quantum constant numeric:=10000000000000000;
    raw_cap constant numeric:=115792089237316195423570985008687907853269984665640564039457584007913129639935;
    alg constant text:='bsc-usdt-fiat-cent-half-up-v1';
    iso constant text:='^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,6})?Z$';
    pair constant jsonb:='{"fiat":"RUB","method":"usdt.bep20","chain_id":56,"token_contract":"0x55d398326f99059ff775485246999027b3197955","asset_decimals":18,"rate_direction":"fiat_per_asset"}';
BEGIN
    IF current_user=session_user OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
       OR NOT EXISTS (
           SELECT FROM huetix_m0.schema_migrations m JOIN pg_catalog.pg_roles r ON r.rolname=m.runtime_role
           WHERE m.version=20 AND m.name='fixed-fiat-read-drain-v1'
             AND m.checksum='1559663262dc44b742e1edf9251ed7494213b40f97f01c45d3faae39a3715315'
             AND r.rolname=session_user AND r.rolcanlogin
             AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
             AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members x WHERE r.oid IN (x.roleid,x.member))
             AND NOT pg_catalog.has_schema_privilege(r.oid,'huetix_m0','CREATE')
             AND NOT pg_catalog.has_table_privilege(r.oid,'huetix_m0.manual_rub_issue_installation_v1',
               'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
             AND NOT pg_catalog.has_any_column_privilege(r.oid,'huetix_m0.manual_rub_issue_installation_v1','INSERT,UPDATE,REFERENCES')
             AND NOT pg_catalog.has_table_privilege(r.oid,'huetix_m0.manual_rub_issue_head_v1',
               'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
             AND NOT pg_catalog.has_any_column_privilege(r.oid,'huetix_m0.manual_rub_issue_head_v1','INSERT,UPDATE,REFERENCES')
             AND NOT pg_catalog.has_table_privilege(r.oid,'huetix_m0.manual_rub_issue_revision_v1',
               'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
             AND NOT pg_catalog.has_any_column_privilege(r.oid,'huetix_m0.manual_rub_issue_revision_v1','INSERT,UPDATE,REFERENCES')
             AND NOT pg_catalog.has_table_privilege(r.oid,'huetix_m0.fixed_fiat_callback_versions',
               'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
             AND NOT pg_catalog.has_any_column_privilege(r.oid,'huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,REFERENCES')
             AND NOT pg_catalog.has_column_privilege(r.oid,'huetix_m0.orders','fixed_fiat_terms_v1','INSERT,UPDATE,REFERENCES')
             AND NOT pg_catalog.has_column_privilege(r.oid,'huetix_m0.orders','fixed_fiat_callback_version','INSERT,UPDATE,REFERENCES')
       ) THEN RETURN false; END IF;

    IF NOT ((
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
    ) IS TRUE) THEN RETURN false; END IF;
    orig:=p_terms#>>'{original_money,decimal}';
    minor_text:=p_terms#>>'{original_money,minor}';
    issued_text:=p_terms->>'issued_at';
    started_text:=p_terms#>>'{quote_evidence,effective_at}';
    received_text:=p_terms#>>'{quote_evidence,received_at}';
    ends_text:=p_terms#>>'{quote_evidence,evidence_valid_until}';
    fresh_text:=p_terms->>'source_fresh_until';
    IF NOT ((orig COLLATE pg_catalog."C" ~ '^(0|[1-9][0-9]{0,28})[.][0-9]{2}$'
        AND minor_text COLLATE pg_catalog."C" ~ '^[1-9][0-9]{0,30}$'
        AND minor_text COLLATE pg_catalog."C"=pg_catalog.ltrim(pg_catalog.replace(orig,'.',''),'0')
        AND issued_text COLLATE pg_catalog."C" ~ iso AND started_text COLLATE pg_catalog."C" ~ iso
        AND received_text COLLATE pg_catalog."C" ~ iso AND ends_text COLLATE pg_catalog."C" ~ iso
        AND fresh_text COLLATE pg_catalog."C" ~ iso) IS TRUE) THEN RETURN false; END IF;
    BEGIN
        issued:=issued_text::timestamptz;
        created:=pg_catalog.date_trunc('second',issued);
        expires:=created+interval '1200 seconds';
    EXCEPTION WHEN invalid_datetime_format OR datetime_field_overflow THEN
        RETURN false;
    END;
    minor:=minor_text::numeric;
    IF issued<pg_catalog.transaction_timestamp() OR expires>='10000-01-01T00:00:00Z'::timestamptz THEN RETURN false; END IF;

    -- Preserve stock row ordering (project->recipient). Never lock the
    -- cursor here: scanner cursor->inbox and settler inbox->recipient could
    -- deadlock. The ordinary final INSERT snapshot checks cursor readiness.
    SELECT p.current_address INTO addr FROM huetix_m0.projects p WHERE p.id=p_project FOR UPDATE OF p;
    IF NOT FOUND OR addr IS DISTINCT FROM p_recipient THEN RETURN false; END IF;
    SELECT r.start_height INTO locked_height FROM huetix_m0.recipients r
      WHERE r.project_id=p_project AND r.address=p_recipient FOR UPDATE OF r;
    IF NOT FOUND OR locked_height IS DISTINCT FROM p_height THEN RETURN false; END IF;
    SELECT r.* INTO rule FROM huetix_m0.manual_rub_issue_head_v1 h
      JOIN huetix_m0.manual_rub_issue_revision_v1 r USING(project_id,revision)
      WHERE h.project_id=p_project;
    IF NOT FOUND OR rule.recipient IS DISTINCT FROM p_recipient OR rule.callback_version<>p_callback
       OR NOT EXISTS (
          SELECT FROM huetix_m0.fixed_fiat_callback_versions b
          JOIN huetix_m0.callback_versions c USING(project_id,version)
          WHERE b.project_id=p_project AND b.version=p_callback AND b.profile='huetix-paid-v2'
       )
       OR issued<rule.starts_at OR issued>=rule.ends_at
       OR minor<rule.min_fiat_minor OR minor>rule.max_fiat_minor THEN RETURN false; END IF;
    SELECT i.revision,i.checkout_origin INTO bound_installation,bound_origin
      FROM huetix_m0.manual_rub_issue_installation_v1 i WHERE i.singleton FOR SHARE OF i;
    IF NOT FOUND OR bound_installation IS DISTINCT FROM rule.installation_revision THEN RETURN false; END IF;
    BEGIN
       IF started_text::timestamptz<>rule.starts_at OR received_text::timestamptz<>rule.recorded_at
          OR ends_text::timestamptz<>rule.ends_at OR fresh_text::timestamptz<>rule.ends_at THEN
          RETURN false;
       END IF;
    EXCEPTION WHEN invalid_datetime_format OR datetime_field_overflow THEN
       RETURN false;
    END;

    -- RUB minor units and USDT decimal-cent slots both have scale 2. The
    -- integer half-up quotient avoids numeric division precision loss.
    divisor:=pg_catalog.replace(rule.fiat_per_usdt,'.','')::numeric;
    numerator:=minor*('1'||pg_catalog.repeat('0',pg_catalog.length(pg_catalog.split_part(rule.fiat_per_usdt,'.',2))))::numeric;
    base_cents:=pg_catalog.div(numerator,divisor)
      +CASE WHEN 2*pg_catalog.mod(numerator,divisor)>=divisor THEN 1 ELSE 0 END;
    IF base_cents<1 OR (base_cents+rule.max_adjustment_cents)*quantum>raw_cap THEN RETURN false; END IF;

    -- The definer never deletes an expired reservation. The stock caller
    -- already does its normal cleanup under the same recipient lock; a
    -- direct call in a still-reserved slot is conservatively refused.
    LOCK TABLE huetix_m0.orders,huetix_m0.amount_reservations IN ROW EXCLUSIVE MODE;
    SELECT a.step INTO chosen FROM pg_catalog.generate_series(0,rule.max_adjustment_cents::integer) a(step)
      WHERE NOT EXISTS (SELECT FROM huetix_m0.amount_reservations r
        WHERE r.chain_id=56 AND r.token_contract=token AND r.recipient=p_recipient AND r.payable_raw=(base_cents+a.step)*quantum)
      AND NOT EXISTS (SELECT FROM huetix_m0.orders o
        WHERE o.chain_id=56 AND o.token_contract=token AND o.recipient=p_recipient
          AND o.payable_raw=(base_cents+a.step)*quantum AND o.expires_at>created)
      ORDER BY a.step LIMIT 1;
    IF NOT FOUND THEN RETURN false; END IF;
    raw:=(base_cents+chosen)*quantum;
    expected:=pg_catalog.jsonb_build_object(
      'schema','huetix-bsc-usdt-fixed-fiat-terms-v1',
      'original_money',pg_catalog.jsonb_build_object('schema','huetix-original-money-v1','currency','RUB','minor',minor_text,'decimal',orig,'scale',2),
      'pair',pair,
      'quote_evidence',pg_catalog.jsonb_build_object('mode','MANUAL','qualified_pair',pair,
        'evidence_id',rule.revision,'source','operator-manual','source_revision',rule.revision,
        'global_revision',rule.installation_revision,'project_revision',rule.revision,'manual_actor',rule.actor_id,
        'raw_fiat_per_asset',rule.fiat_per_usdt,'applied_fiat_per_asset',rule.fiat_per_usdt,
        'effective_at',started_text,'received_at',received_text,'evidence_valid_until',ends_text),
      'issued_at',issued_text,'source_fresh_until',fresh_text,
      'allocation',pg_catalog.jsonb_build_object('algorithm',alg,'policy_revision',rule.amount_revision,
        'base_asset',pg_catalog.trunc(base_cents*0.01,2)::text,
        'adjustment_asset',pg_catalog.trunc(chosen*0.01,2)::text,
        'payable_asset',pg_catalog.trunc((base_cents+chosen)*0.01,2)::text,
        'payable_raw',raw::text,'adjustment_cents',chosen));
    -- Exact canonical JSONB rendering preserves numeric versus string types,
    -- numeric integer spelling, required keys and all saved terms. The app
    -- also rejects duplicate keys on the pre-JSONB input representation.
    IF pg_catalog.convert_to(p_terms::text,'UTF8') IS DISTINCT FROM pg_catalog.convert_to(expected::text,'UTF8') THEN
        RETURN false;
    END IF;

    -- The wall clock and inherited durable cursor rule are checked in the
    -- same statement that inserts. No conflict-skipping is allowed for the
    -- reservation: its failure must roll back the new order together with it.
    BEGIN
        WITH sampled AS MATERIALIZED (SELECT pg_catalog.clock_timestamp() AS at), writing AS (
          INSERT INTO huetix_m0.orders(
            trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,payable_raw,
            price_usd,rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,
            quote_source_version,quote_observed_at,payment_url,start_height,callback_version,
            created_at,expires_at,status,fixed_fiat_terms_v1,fixed_fiat_callback_version
          )
          SELECT p_trade,p_project,p_external,rail,56,token,p_recipient,raw,NULL,NULL,
            pg_catalog.trunc(base_cents*0.01,2),pg_catalog.trunc(chosen*0.01,2),pg_catalog.trunc((base_cents+chosen)*0.01,2),alg,
            rule.revision,rule.starts_at,bound_origin||'/pay/checkout/'||p_trade,p_height,p_callback,
            created,expires,'waiting',expected,p_callback
          FROM sampled s
          WHERE issued<=s.at AND s.at>=rule.starts_at AND s.at<rule.ends_at AND s.at<expires
            AND EXISTS (SELECT FROM huetix_m0.recipients r JOIN huetix_m0.scan_cursors c ON c.recipient=r.address
              WHERE r.project_id=p_project AND r.address=p_recipient AND r.start_height=p_height AND c.checked AND NOT c.incident AND c.last_error IS NULL)
          ON CONFLICT DO NOTHING
          RETURNING trade_id,chain_id,token_contract,recipient,payable_raw,expires_at
        )
        INSERT INTO huetix_m0.amount_reservations(chain_id,token_contract,recipient,payable_raw,trade_id,expires_at)
          SELECT chain_id,token_contract,recipient,payable_raw,trade_id,expires_at FROM writing;
        GET DIAGNOSTICS n=ROW_COUNT;
        IF n NOT IN (0,1) THEN RAISE EXCEPTION 'manual RUB issue cardinality' USING ERRCODE='HTI03'; END IF;
        IF n=0 THEN RAISE EXCEPTION 'manual RUB issue not admitted' USING ERRCODE='HTI04'; END IF;
        -- FKs/index conflicts may have waited after the statement sample.
        -- Closing the inner subtransaction on expiry leaves neither row.
        final_at:=pg_catalog.clock_timestamp();
        IF final_at>=rule.ends_at OR final_at>=expires OR final_at<issued OR final_at<rule.starts_at THEN
            RAISE EXCEPTION 'manual RUB issue window elapsed' USING ERRCODE='HTI04';
        END IF;
    EXCEPTION WHEN SQLSTATE 'HTI04' THEN
        RETURN false;
    END;
    RETURN true;
END;
$issue$;
REVOKE ALL ON FUNCTION huetix_m0.issue_manual_rub_v1(text,text,text,text,bigint,bigint,jsonb) FROM PUBLIC;

-- Fail atomically on hostile or simply different default grants. There is
-- intentionally no ordinary runtime table read/write or EXECUTE activation.
DO $manual_rub_no_ambient_acl$
BEGIN
    IF EXISTS (
         SELECT FROM pg_catalog.pg_class c
         CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
         WHERE c.oid IN ('huetix_m0.manual_rub_issue_head_v1'::pg_catalog.regclass,
                         'huetix_m0.manual_rub_issue_revision_v1'::pg_catalog.regclass,
                         'huetix_m0.manual_rub_issue_installation_v1'::pg_catalog.regclass)
           AND a.grantee<>c.relowner
       ) OR EXISTS (
         SELECT FROM pg_catalog.pg_proc p
         CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
         WHERE p.oid IN ('huetix_m0.manual_rub_issue_rule_guard_v1()'::pg_catalog.regprocedure,
                         'huetix_m0.issue_manual_rub_v1(text,text,text,text,bigint,bigint,jsonb)'::pg_catalog.regprocedure)
           AND a.grantee<>p.proowner
       ) THEN
         RAISE EXCEPTION 'manual RUB issue unexpected default grants' USING ERRCODE='HTI02';
    END IF;
END;
$manual_rub_no_ambient_acl$;
