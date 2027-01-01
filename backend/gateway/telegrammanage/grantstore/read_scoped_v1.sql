-- Scoped SELECT step 2 only after read_admit_v1 returned true on the same
-- transaction. Execute with current stock owner authority already checked.
-- $1 verified project, $2 authenticated stock owner, $3 validated cursor.
-- Role/function administration must not run concurrently with this selected
-- capability. Object/ACL loss can still fail at parse or executor init; the
-- query does not guarantee a sentinel for these errors. No fallback.
WITH stock AS MATERIALIZED (
    SELECT 1
    WHERE current_user=session_user
      AND pg_catalog.current_setting('transaction_read_only')='on'
      AND pg_catalog.current_setting('transaction_isolation')='repeatable read'
      AND (SELECT count(*)=22 AND min(version)=1 AND max(version)=22
                  AND bool_and(runtime_role=current_user)
           FROM huetix_m0.schema_migrations)
),
target AS MATERIALIZED (
    SELECT p.id, p.owner_username
    FROM stock CROSS JOIN huetix_m0.projects AS p
    WHERE p.id=$1::text AND p.owner_username=$2::text AND p.owner_username<>''
      AND p.id COLLATE pg_catalog."C" ~ '^prj_[0-9a-f]{32}$'
      AND $3::bigint>=0 AND $3::bigint<4503599627370496
)
SELECT 'scoped'::text AS state, p.id AS project_id, g.telegram_user_id, g.revision, g.permission_mask
FROM target AS p
LEFT JOIN LATERAL huetix_telegram_manage.list_project_grants(p.id,p.owner_username,$3::bigint,51) g ON true
UNION ALL
SELECT CASE WHEN EXISTS (SELECT 1 FROM stock) THEN 'not_found' ELSE 'unavailable' END,
       NULL::text, NULL::bigint, NULL::bigint, NULL::smallint
WHERE NOT EXISTS (SELECT 1 FROM target)
ORDER BY telegram_user_id NULLS FIRST;
