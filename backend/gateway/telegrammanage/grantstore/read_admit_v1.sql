-- Catalog-only step 1, on the already authorized owner's transaction.
-- Closed installation only on the expected schema. This query never calls the
-- optional function or reads project/payment data. A false result is not
-- permission to execute step 2. Both steps are on the same connection and
-- REPEATABLE READ READ ONLY snapshot, with a local pg_catalog/pg_temp path.
SELECT EXISTS (
    SELECT 1
    FROM pg_catalog.pg_namespace n
    JOIN pg_catalog.pg_roles d ON d.oid = n.nspowner
    JOIN pg_catalog.pg_roles u ON u.rolname = current_user
    JOIN pg_catalog.pg_class core
      ON core.oid = pg_catalog.to_regclass('huetix_m0.projects')
    JOIN pg_catalog.pg_proc f
      ON f.oid = pg_catalog.to_regprocedure(
          'huetix_telegram_manage.list_project_grants(pg_catalog.text,pg_catalog.text,pg_catalog.int8,pg_catalog.int4)')
    JOIN pg_catalog.pg_language l ON l.oid = f.prolang
    WHERE n.nspname = 'huetix_telegram_manage'
      AND current_user = session_user AND u.rolcanlogin AND NOT d.rolcanlogin
      AND NOT (u.rolsuper OR u.rolcreaterole OR u.rolcreatedb OR u.rolreplication OR u.rolbypassrls)
      AND NOT (d.rolsuper OR d.rolcreaterole OR d.rolcreatedb OR d.rolreplication OR d.rolbypassrls)
      AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member IN (d.oid,u.oid))
      AND NOT pg_catalog.has_database_privilege(d.oid,pg_catalog.current_database(),'CREATE')
      AND NOT pg_catalog.has_database_privilege(u.oid,pg_catalog.current_database(),'CREATE')
      AND u.oid <> d.oid AND core.relowner NOT IN (u.oid,d.oid)
      AND core.relkind = 'r' AND core.relpersistence = 'p' AND NOT core.relispartition
      AND NOT (core.relrowsecurity OR core.relforcerowsecurity)
      AND pg_catalog.has_schema_privilege(d.oid,core.relnamespace,'USAGE')
      AND pg_catalog.has_column_privilege(d.oid,core.oid,'id'::text,'SELECT')
      AND pg_catalog.has_column_privilege(d.oid,core.oid,'owner_username'::text,'SELECT')
      AND NOT pg_catalog.has_column_privilege(d.oid,core.oid,'id'::text,'SELECT WITH GRANT OPTION')
      AND NOT pg_catalog.has_column_privilege(d.oid,core.oid,'owner_username'::text,'SELECT WITH GRANT OPTION')
      AND NOT pg_catalog.has_schema_privilege(d.oid,core.relnamespace,'CREATE,USAGE WITH GRANT OPTION')
      AND NOT pg_catalog.has_table_privilege(d.oid,core.oid,'SELECT,DELETE,TRUNCATE,TRIGGER,MAINTAIN')
      AND NOT pg_catalog.has_any_column_privilege(d.oid,core.oid,'INSERT,UPDATE,REFERENCES')
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_attribute a
          WHERE a.attrelid=core.oid AND a.attnum>0 AND NOT a.attisdropped
            AND a.attname NOT IN ('id','owner_username')
            AND pg_catalog.has_column_privilege(d.oid,core.oid,a.attnum,'SELECT')
      )
      AND pg_catalog.has_schema_privilege(u.oid,n.oid,'USAGE')
      AND NOT pg_catalog.has_schema_privilege(u.oid,n.oid,'CREATE,USAGE WITH GRANT OPTION')
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.aclexplode(
              COALESCE(n.nspacl,pg_catalog.acldefault('n',d.oid))) a
          WHERE a.grantee<>d.oid
            AND NOT (a.grantee=u.oid AND a.grantor=d.oid
                     AND a.privilege_type='USAGE' AND NOT a.is_grantable)
      )
      AND 2 = (
          SELECT count(*) FROM pg_catalog.pg_class c
          WHERE c.relnamespace=n.oid AND c.relname IN ('project_grants','project_grant_audit')
            AND c.relkind='r' AND c.relpersistence='p' AND NOT c.relispartition AND c.relowner=d.oid
            AND (c.relname <> 'project_grants' OR NOT (c.relrowsecurity OR c.relforcerowsecurity))
            AND NOT pg_catalog.has_table_privilege(u.oid,c.oid,'DELETE,TRUNCATE,TRIGGER,MAINTAIN')
            AND NOT pg_catalog.has_any_column_privilege(u.oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')
      )
      AND f.pronamespace=n.oid AND f.proowner=d.oid AND f.prosecdef AND f.prokind='f'
      AND f.proname='list_project_grants' AND l.lanname='sql' AND NOT f.proisstrict
      AND f.provolatile='s' AND f.proretset AND f.prorettype='pg_catalog.record'::pg_catalog.regtype
      AND f.pronargs=4 AND f.pronargdefaults=0 AND f.provariadic=0
      AND f.prosupport=0::pg_catalog.oid
      AND f.proargnames=ARRAY['p_project','p_owner','p_after','p_limit','telegram_user_id','revision','permission_mask']
      AND f.proargmodes=ARRAY['i','i','i','i','t','t','t']::pg_catalog."char"[]
      AND f.proallargtypes=ARRAY['pg_catalog.text'::regtype::oid,'pg_catalog.text'::regtype::oid,
         'pg_catalog.int8'::regtype::oid,'pg_catalog.int4'::regtype::oid,
         'pg_catalog.int8'::regtype::oid,'pg_catalog.int8'::regtype::oid,'pg_catalog.int2'::regtype::oid]
      AND f.proconfig=ARRAY['search_path=pg_catalog, pg_temp']::text[]
      AND f.prosrc COLLATE pg_catalog."C" = $exact_list$
    SELECT g.telegram_user_id, g.revision, g.permission_mask
    FROM huetix_m0.projects AS p
    JOIN huetix_telegram_manage.project_grants AS g ON g.project_id = p.id
    WHERE p.id = p_project AND p.owner_username = p_owner AND p_owner <> ''
      AND p_after >= 0 AND p_after < 4503599627370496 AND g.telegram_user_id > p_after
    ORDER BY g.telegram_user_id
    LIMIT CASE WHEN p_limit BETWEEN 1 AND 100 THEN p_limit ELSE 0 END;
$exact_list$
      AND pg_catalog.has_function_privilege(u.oid,f.oid,'EXECUTE')
      AND NOT pg_catalog.has_function_privilege(u.oid,f.oid,'EXECUTE WITH GRANT OPTION')
      AND EXISTS (
          SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a
          WHERE a.grantee=u.oid AND a.grantor=d.oid
            AND a.privilege_type='EXECUTE' AND NOT a.is_grantable
      )
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.aclexplode(COALESCE(f.proacl,pg_catalog.acldefault('f',d.oid))) a
          WHERE a.grantee NOT IN (d.oid,u.oid)
      )
