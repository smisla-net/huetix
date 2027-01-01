      AND pg_catalog.current_setting('transaction_read_only') = 'on'
      AND pg_catalog.current_setting('transaction_isolation') = 'repeatable read'
      AND EXISTS (
          SELECT 1 FROM pg_catalog.pg_proc w
          WHERE w.pronamespace=n.oid AND w.proname='set_project_grant'
            AND w.oid=pg_catalog.to_regprocedure(
                'huetix_telegram_manage.set_project_grant(pg_catalog.text,pg_catalog.text,pg_catalog.int8,pg_catalog.int8,pg_catalog.int2)')
            AND w.proowner=d.oid
      )
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_proc w
          WHERE w.pronamespace=n.oid AND w.proname='set_project_grant'
            AND pg_catalog.has_function_privilege(u.oid,w.oid,'EXECUTE')
      )
);
