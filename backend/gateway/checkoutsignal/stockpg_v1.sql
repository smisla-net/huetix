-- Explicit optional one-project observation store. This is never a stock
-- migration, and the checkout runtime itself cannot install it.
DO $install$
BEGIN
  IF current_user <> 'huetix_checkout_first_owner' OR current_user <> session_user
     OR current_setting('transaction_isolation') <> 'read committed'
     OR to_regnamespace('huetix_checkout_first_v1') IS NOT NULL
     OR (SELECT count(*) <> 3 FROM pg_catalog.pg_roles
         WHERE rolname IN ('huetix_checkout_first_owner','huetix_checkout_first_writer','huetix_checkout_first_reader')
         AND rolcanlogin AND NOT rolsuper AND NOT rolbypassrls AND NOT rolreplication
         AND NOT rolcreaterole AND NOT rolcreatedb)
  THEN RAISE EXCEPTION 'checkout observation setup refused'; END IF;
END
$install$;

CREATE SCHEMA huetix_checkout_first_v1;
REVOKE ALL ON SCHEMA huetix_checkout_first_v1 FROM PUBLIC;
CREATE TABLE huetix_checkout_first_v1.scope (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    project_id text COLLATE "C" NOT NULL CHECK (project_id ~ '^prj_[0-9a-f]{32}$'),
    writer_oid oid NOT NULL,
    reader_oid oid NOT NULL,
    CHECK (writer_oid <> reader_oid)
);
CREATE TABLE huetix_checkout_first_v1.first_signal (
    project_id text COLLATE "C" NOT NULL,
    trade_id text COLLATE "C" NOT NULL CHECK (trade_id ~ '^[A-Za-z0-9]{18}$'),
    first_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, trade_id)
);

CREATE FUNCTION huetix_checkout_first_v1.record_first(
    trade text, installation_epoch bigint, project_epoch bigint, deadline timestamptz
) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $record$
DECLARE
    fixed_project text;
    current_policy record;
    inserted boolean;
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed'
       OR session_user <> 'huetix_checkout_first_writer'
       OR trade IS NULL OR trade !~ '^[A-Za-z0-9]{18}$'
       OR installation_epoch IS NULL OR installation_epoch <= 0 OR installation_epoch >= 9223372036854775807
       OR project_epoch IS NULL OR project_epoch <= 0 OR project_epoch >= 9223372036854775807
       OR deadline IS NULL OR deadline <= clock_timestamp() OR deadline > clock_timestamp() + interval '60 seconds'
    THEN RETURN false; END IF;
    SELECT s.project_id INTO fixed_project FROM huetix_checkout_first_v1.scope s
    WHERE s.singleton AND s.writer_oid=to_regrole(session_user::text)::oid;
    IF NOT FOUND THEN RETURN false; END IF;
    -- The stock policy definer retains both try-shared analytics-only gates
    -- in this same transaction and verifies this exact login/OID/project.
    SELECT * INTO current_policy FROM huetix_checkout_policy_v1.scoped_snapshot(fixed_project);
    IF NOT FOUND OR NOT current_policy.install_enabled OR NOT current_policy.project_enabled
       OR current_policy.install_epoch <> installation_epoch OR current_policy.project_epoch <> project_epoch
    THEN RETURN false; END IF;
    WITH stamp AS MATERIALIZED (SELECT clock_timestamp() AS at)
    INSERT INTO huetix_checkout_first_v1.first_signal(project_id,trade_id,first_at)
    SELECT o.project_id,o.trade_id,t.at FROM huetix_m0.orders o CROSS JOIN stamp t
    WHERE o.project_id=fixed_project AND o.trade_id=trade
      AND o.method='usdt.bep20' AND o.chain_id=56 AND o.token_contract='0x55d398326f99059ff775485246999027b3197955'
      AND o.status='waiting' AND o.created_at<=t.at AND t.at<deadline AND deadline<=o.expires_at
      AND o.start_height>0 AND o.recipient ~ '^0x[0-9a-f]{40}$' AND o.recipient<>'0x0000000000000000000000000000000000000000'
      AND o.amount_policy='m0-usdt-cent-allocation-v1'
      AND o.price_usd>0 AND o.price_usd<'Infinity'::numeric AND o.payment_url<>''
      AND o.payable_raw>0 AND o.payable_raw<'Infinity'::numeric AND trunc(o.payable_raw)=o.payable_raw
      AND o.payable_usdt*1000000000000000000=o.payable_raw
    ON CONFLICT (project_id,trade_id) DO NOTHING RETURNING true INTO inserted;
    RETURN COALESCE(inserted,false);
END
$record$;

CREATE FUNCTION huetix_checkout_first_v1.observed_lower_bound(
    project text, start_at timestamptz, end_at timestamptz, cutoff timestamptz
) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $observed$
DECLARE
    result bigint;
    current_policy record;
BEGIN
    IF session_user <> 'huetix_checkout_first_reader' OR project IS NULL
       OR start_at IS NULL OR end_at IS NULL OR cutoff IS NULL OR NOT isfinite(start_at)
       OR NOT isfinite(end_at) OR NOT isfinite(cutoff)
       OR end_at<=start_at OR end_at-start_at>interval '31 days' OR cutoff>statement_timestamp()
       OR NOT EXISTS(SELECT 1 FROM huetix_checkout_first_v1.scope s WHERE s.singleton
           AND s.reader_oid=to_regrole(session_user::text)::oid AND s.project_id=project)
    THEN RETURN NULL; END IF;
    SELECT * INTO current_policy FROM huetix_checkout_policy_v1.scoped_snapshot(project);
    IF NOT FOUND OR NOT current_policy.install_enabled OR NOT current_policy.project_enabled
    THEN RETURN NULL; END IF;
    SELECT count(*) INTO result FROM huetix_m0.orders o
      JOIN huetix_checkout_first_v1.first_signal s ON (s.project_id,s.trade_id)=(o.project_id,o.trade_id)
    WHERE o.project_id=project AND o.created_at>=start_at AND o.created_at<end_at AND o.created_at<=cutoff
      AND s.first_at>=o.created_at AND s.first_at<o.expires_at AND s.first_at<=cutoff
      AND o.method='usdt.bep20' AND o.chain_id=56 AND o.token_contract='0x55d398326f99059ff775485246999027b3197955'
      AND o.amount_policy='m0-usdt-cent-allocation-v1' AND o.payable_raw>0 AND o.payable_raw<'Infinity'::numeric
      AND trunc(o.payable_raw)=o.payable_raw AND o.expires_at>o.created_at AND o.payment_url<>'';
    RETURN nullif(result,0);
END
$observed$;

REVOKE ALL ON ALL TABLES IN SCHEMA huetix_checkout_first_v1
  FROM PUBLIC,huetix_checkout_first_writer,huetix_checkout_first_reader;
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA huetix_checkout_first_v1
  FROM PUBLIC,huetix_checkout_first_writer,huetix_checkout_first_reader;
-- Explicit setup cannot inherit default grants to other audiences.
DO $acl$
BEGIN
  IF EXISTS(
    SELECT FROM pg_catalog.pg_namespace n
    CROSS JOIN LATERAL pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
    WHERE n.nspname='huetix_checkout_first_v1' AND a.grantee<>n.nspowner
  ) OR EXISTS(
    SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
    CROSS JOIN LATERAL pg_catalog.aclexplode(coalesce(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
    WHERE n.nspname='huetix_checkout_first_v1' AND c.relkind='r' AND a.grantee<>c.relowner
  ) OR EXISTS(
    SELECT FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
    CROSS JOIN LATERAL pg_catalog.aclexplode(coalesce(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
    WHERE n.nspname='huetix_checkout_first_v1' AND a.grantee<>p.proowner
  ) THEN RAISE EXCEPTION 'checkout observation setup refused'; END IF;
END
$acl$;

GRANT USAGE ON SCHEMA huetix_checkout_first_v1 TO huetix_checkout_first_writer,huetix_checkout_first_reader;
GRANT EXECUTE ON FUNCTION huetix_checkout_first_v1.record_first(text,bigint,bigint,timestamptz)
  TO huetix_checkout_first_writer;
GRANT EXECUTE ON FUNCTION huetix_checkout_first_v1.observed_lower_bound(text,timestamptz,timestamptz,timestamptz)
  TO huetix_checkout_first_reader;
