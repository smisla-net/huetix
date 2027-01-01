DO $install_policy_projection$
BEGIN
  IF current_user<>session_user OR NOT EXISTS (
    SELECT FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles r ON r.oid=n.nspowner
    WHERE n.nspname='huetix_m0' AND r.rolname=current_user AND r.rolcanlogin
      AND NOT (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
      AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members a WHERE r.oid IN(a.roleid,a.member))
  ) OR NOT EXISTS (
    SELECT FROM huetix_m0.schema_migrations m WHERE m.version=22 AND m.name='fixed-fiat-manual-common-v2'
      AND m.checksum='57db21e2a2e971d632151a401f5d06f6f7764b490563e2a12265f53baaace977'
  ) THEN
    RAISE EXCEPTION 'fixed fiat projection prerequisites not verified' USING ERRCODE='HFP01';
  END IF;

  -- p_owner and p_checkout_origin must come from the normal authenticated
  -- service's owner session and configuration, never browser/request claims.
  -- Matching owner/project here reinforces scope, not a substitute for HTTP
  -- authorization or a way to authenticate holders of SQL runtime credentials.
  -- Eligible readers always get one row for a valid pair and owned project;
  -- invalid/foreign scope gets zero rows, never a distinguishable policy status.
  CREATE FUNCTION huetix_m0.read_manual_fiat_owner_policy_v1(
    p_project pg_catalog.text,p_owner pg_catalog.text,p_fiat pg_catalog.text,p_checkout_origin pg_catalog.text
  ) RETURNS TABLE(
    state pg_catalog.text,fiat pg_catalog.text,minor_units pg_catalog.int2,
    fiat_per_usdt pg_catalog.text,recorded_at pg_catalog.timestamptz,
    starts_at pg_catalog.timestamptz,expires_at pg_catalog.timestamptz,
    min_fiat_minor pg_catalog.text,max_fiat_minor pg_catalog.text,
    min_fiat_per_usdt pg_catalog.text,max_fiat_per_usdt pg_catalog.text,
    max_adjustment_cents pg_catalog.int2
  )
  LANGUAGE sql STABLE SECURITY DEFINER
  SET search_path=pg_catalog,pg_temp SET TimeZone='UTC' SET DateStyle='ISO, YMD'
  AS $policy_projection$
    WITH scoped AS (
      SELECT p.id,p.current_address,huetix_m0.manual_fiat_minor_scale_v2($3)::pg_catalog.int2 AS scale
      FROM huetix_m0.projects p
      WHERE p.id COLLATE pg_catalog."C"=$1 AND p.owner_username COLLATE pg_catalog."C"=$2
        AND $1 COLLATE pg_catalog."C" ~ '^prj_[0-9a-f]{32}$'
        AND pg_catalog.octet_length($2) BETWEEN 1 AND 512
        AND pg_catalog.octet_length($3)=3 AND $3 COLLATE pg_catalog."C" ~ '^[A-Z]{3}$'
        AND pg_catalog.octet_length($4) BETWEEN 9 AND 480 AND pg_catalog.left($4,8)='https://'
        AND pg_catalog.current_setting('transaction_read_only')='on'
        AND pg_catalog.current_setting('transaction_isolation')='repeatable read'
        AND current_user<>session_user
        AND EXISTS (
          SELECT FROM huetix_m0.schema_migrations l
          JOIN pg_catalog.pg_roles r ON r.rolname=l.runtime_role
          JOIN pg_catalog.pg_namespace n ON n.nspname='huetix_m0'
          JOIN pg_catalog.pg_roles o ON o.oid=n.nspowner AND o.rolname=current_user
          -- Exact prerequisite V22 entry, not max(version)=22: a future
          -- reviewed append may retain it. This is not an admission pin for
          -- a future application catalog or permission to serve on it.
          WHERE l.version=22 AND l.name='fixed-fiat-manual-common-v2'
            AND l.checksum='57db21e2a2e971d632151a401f5d06f6f7764b490563e2a12265f53baaace977'
            AND r.rolname=session_user AND r.rolcanlogin
            AND NOT (r.rolinherit OR r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members a WHERE r.oid IN(a.roleid,a.member))
            AND o.rolcanlogin AND NOT (o.rolsuper OR o.rolcreaterole OR o.rolcreatedb OR o.rolreplication OR o.rolbypassrls)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members a WHERE o.oid IN(a.roleid,a.member))
            AND NOT pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE,USAGE WITH GRANT OPTION')
            AND NOT EXISTS (
              SELECT FROM pg_catalog.pg_class c WHERE c.relnamespace=n.oid
                AND c.relname IN ('manual_fiat_installation_v2','manual_fiat_rule_revision_v2','manual_fiat_rule_head_v2')
                AND (pg_catalog.has_table_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
                  OR pg_catalog.has_any_column_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
        )
    )
    SELECT (CASE
             WHEN h.project_revision IS NULL THEN 'missing'
             WHEN r.project_revision IS NULL OR r.minor_scale IS DISTINCT FROM s.scale
               OR r.recipient IS DISTINCT FROM s.current_address
               OR i.revision IS DISTINCT FROM r.global_revision
               OR i.checkout_origin IS DISTINCT FROM $4 COLLATE pg_catalog."C"
               OR c.profile IS DISTINCT FROM 'huetix-paid-v3'
               OR v.version IS NULL THEN 'inactive'
             WHEN pg_catalog.transaction_timestamp()<r.starts_at THEN 'scheduled'
             WHEN pg_catalog.transaction_timestamp()>=r.expires_at THEN 'expired'
             ELSE 'active'
           END)::pg_catalog.text,
         $3,s.scale,r.fiat_per_asset,r.recorded_at,r.starts_at,r.expires_at,
         r.min_fiat_minor,r.max_fiat_minor,r.min_fiat_per_asset,r.max_fiat_per_asset,r.max_adjustment_cents
    FROM scoped s
    LEFT JOIN huetix_m0.manual_fiat_rule_head_v2 h ON h.project_id=s.id AND h.fiat=$3
    LEFT JOIN huetix_m0.manual_fiat_rule_revision_v2 r USING(project_id,fiat,project_revision)
    LEFT JOIN huetix_m0.manual_fiat_installation_v2 i ON i.singleton
    LEFT JOIN huetix_m0.fixed_fiat_callback_versions c ON c.project_id=r.project_id AND c.version=r.callback_version
    LEFT JOIN huetix_m0.callback_versions v ON v.project_id=r.project_id AND v.version=r.callback_version
    WHERE s.scale IS NOT NULL
  $policy_projection$;

  REVOKE ALL ON FUNCTION huetix_m0.read_manual_fiat_owner_policy_v1(
    pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text) FROM PUBLIC;

  -- Default privileges can be installation-specific: reject any grant beyond
  -- the owning definer. Nothing in this candidate arms a runtime capability.
  IF NOT EXISTS (
    SELECT FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
    WHERE p.oid=pg_catalog.to_regprocedure('huetix_m0.read_manual_fiat_owner_policy_v1(text,text,text,text)')
      AND p.proowner=n.nspowner AND p.prosecdef AND p.provolatile='s'
      AND NOT EXISTS (
        SELECT FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
        WHERE a.grantee<>p.proowner)
  ) THEN
    RAISE EXCEPTION 'fixed fiat projection unexpected owner or ACL' USING ERRCODE='HFP02';
  END IF;
END;
$install_policy_projection$;
