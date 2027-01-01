      AND CASE WHEN $1::boolean THEN
              pg_catalog.current_setting('transaction_read_only')='off'
              AND pg_catalog.current_setting('transaction_isolation')='read committed'
          ELSE
              pg_catalog.current_setting('transaction_read_only')='on'
              AND pg_catalog.current_setting('transaction_isolation')='repeatable read'
          END
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_class c
          WHERE c.relnamespace=n.oid AND c.relname IN ('project_grants','project_grant_audit')
            AND (c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules OR EXISTS (
                SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid=c.oid AND NOT t.tgisinternal))
      )
      AND EXISTS (
          SELECT 1
          FROM pg_catalog.pg_proc w
          JOIN pg_catalog.pg_language wl ON wl.oid=w.prolang
          WHERE w.oid=pg_catalog.to_regprocedure(
                'huetix_telegram_manage.set_project_grant(pg_catalog.text,pg_catalog.text,pg_catalog.int8,pg_catalog.int8,pg_catalog.int2)')
            AND w.pronamespace=n.oid AND w.proowner=d.oid AND w.prosecdef AND w.prokind='f'
            AND wl.lanname='plpgsql' AND NOT w.proisstrict AND w.provolatile='v'
            AND w.proretset AND w.prorettype='pg_catalog.record'::pg_catalog.regtype
            AND w.pronargs=5 AND w.pronargdefaults=0 AND w.provariadic=0
            AND w.prosupport=0::pg_catalog.oid
            AND w.proargnames=ARRAY['p_project','p_owner','p_user','p_expected','p_mask','outcome','revision','permission_mask']
            AND w.proargmodes=ARRAY['i','i','i','i','i','t','t','t']::pg_catalog."char"[]
            AND w.proallargtypes=ARRAY['pg_catalog.text'::regtype::oid,'pg_catalog.text'::regtype::oid,
                   'pg_catalog.int8'::regtype::oid,'pg_catalog.int8'::regtype::oid,'pg_catalog.int2'::regtype::oid,
                   'pg_catalog.text'::regtype::oid,'pg_catalog.int8'::regtype::oid,'pg_catalog.int2'::regtype::oid]
            AND w.proconfig=ARRAY['search_path=pg_catalog, pg_temp']::text[]
            AND w.prosrc COLLATE pg_catalog."C" = $2::text
            AND pg_catalog.has_function_privilege(u.oid,w.oid,'EXECUTE')
            AND NOT pg_catalog.has_function_privilege(u.oid,w.oid,'EXECUTE WITH GRANT OPTION')
            AND EXISTS (
                SELECT 1 FROM pg_catalog.aclexplode(w.proacl) a
                WHERE a.grantee=u.oid AND a.grantor=d.oid
                  AND a.privilege_type='EXECUTE' AND NOT a.is_grantable
            )
            AND NOT EXISTS (
                SELECT 1 FROM pg_catalog.aclexplode(w.proacl) a WHERE a.grantee NOT IN (d.oid,u.oid)
            )
      )
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_proc extra
          WHERE extra.pronamespace=n.oid AND extra.oid NOT IN (f.oid,pg_catalog.to_regprocedure(
                'huetix_telegram_manage.set_project_grant(pg_catalog.text,pg_catalog.text,pg_catalog.int8,pg_catalog.int8,pg_catalog.int2)'))
            AND pg_catalog.has_function_privilege(u.oid,extra.oid,'EXECUTE')
      )
);
