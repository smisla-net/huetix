-- Optional, not part of Migrations(). Run only inside its reviewed install
-- transaction as the dedicated NOLOGIN owner of the pre-created private schema.
SET LOCAL search_path = pg_catalog, pg_temp;
DO $guard$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_catalog.pg_namespace n
        JOIN pg_catalog.pg_roles r ON r.oid = n.nspowner
        JOIN pg_catalog.pg_namespace core ON core.nspname = 'huetix_m0'
        JOIN pg_catalog.pg_class p ON p.relnamespace = core.oid AND p.relname = 'projects'
        WHERE n.nspname = 'huetix_telegram_manage'
          AND p.relkind = 'r' AND p.relpersistence = 'p' AND NOT p.relispartition
          AND p.relowner <> r.oid
          AND 2 = (
              SELECT count(*) FROM pg_catalog.pg_attribute a
              WHERE a.attrelid = p.oid AND a.attnum > 0 AND NOT a.attisdropped AND a.attnotnull
                AND a.attname IN ('id', 'owner_username')
                AND a.atttypid = 'pg_catalog.text'::pg_catalog.regtype
          )
          AND EXISTS (
              SELECT 1 FROM pg_catalog.pg_constraint k
              JOIN pg_catalog.pg_attribute a ON a.attrelid = p.oid AND a.attname = 'id'
              WHERE k.conrelid = p.oid AND k.contype = 'p' AND k.convalidated
                AND k.conkey = ARRAY[a.attnum]
          )
          AND r.rolname = current_user AND NOT r.rolcanlogin
          AND NOT (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
          AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member = r.oid)
          AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.relnamespace = n.oid)
          AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc f WHERE f.pronamespace = n.oid)
          AND NOT EXISTS (
              SELECT 1 FROM pg_catalog.aclexplode(COALESCE(n.nspacl, pg_catalog.acldefault('n', n.nspowner))) AS a
              WHERE a.grantee <> n.nspowner
          )
          AND NOT EXISTS (
              SELECT 1 FROM pg_catalog.pg_default_acl d
              CROSS JOIN LATERAL pg_catalog.aclexplode(d.defaclacl) AS a
              WHERE d.defaclrole = r.oid AND d.defaclnamespace IN (0, n.oid)
                AND d.defaclobjtype IN ('r', 'f') AND a.grantee <> r.oid AND a.grantee <> 0
          )
          AND NOT pg_catalog.has_database_privilege(current_user, current_database(), 'CREATE')
          AND pg_catalog.has_schema_privilege(r.oid, core.oid, 'USAGE')
          AND pg_catalog.has_column_privilege(r.oid, p.oid, 'id', 'SELECT')
          AND pg_catalog.has_column_privilege(r.oid, p.oid, 'owner_username', 'SELECT')
          AND NOT pg_catalog.has_table_privilege(r.oid, p.oid, 'SELECT,DELETE,TRUNCATE,TRIGGER')
          AND NOT pg_catalog.has_any_column_privilege(r.oid, p.oid, 'INSERT,UPDATE,REFERENCES')
          AND NOT EXISTS (
              SELECT 1 FROM pg_catalog.pg_attribute a
              WHERE a.attrelid = p.oid AND a.attnum > 0 AND NOT a.attisdropped
                AND a.attname NOT IN ('id', 'owner_username')
                AND pg_catalog.has_column_privilege(r.oid, p.oid, a.attnum, 'SELECT')
          )
    ) THEN
        RAISE EXCEPTION 'Telegram grant schema owner or core project privileges not qualified';
    END IF;
END;
$guard$;

REVOKE ALL ON SCHEMA huetix_telegram_manage FROM PUBLIC;

CREATE TABLE huetix_telegram_manage.project_grants (
    project_id text NOT NULL CHECK (project_id ~ '^prj_[0-9a-f]{32}$'),
    telegram_user_id bigint NOT NULL CHECK (telegram_user_id > 0 AND telegram_user_id < 4503599627370496),
    revision bigint NOT NULL CHECK (revision > 0),
    permission_mask smallint NOT NULL CHECK (permission_mask BETWEEN 0 AND 7),
    PRIMARY KEY (project_id, telegram_user_id)
);

CREATE TABLE huetix_telegram_manage.project_grant_audit (
    project_id text NOT NULL,
    telegram_user_id bigint NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    old_mask smallint NOT NULL CHECK (old_mask BETWEEN 0 AND 7),
    new_mask smallint NOT NULL CHECK (new_mask BETWEEN 0 AND 7 AND new_mask <> old_mask),
    owner_username text NOT NULL CHECK (owner_username <> ''),
    changed_at timestamptz NOT NULL DEFAULT pg_catalog.transaction_timestamp(),
    PRIMARY KEY (project_id, telegram_user_id, revision),
    FOREIGN KEY (project_id, telegram_user_id)
        REFERENCES huetix_telegram_manage.project_grants(project_id, telegram_user_id)
);

REVOKE ALL ON huetix_telegram_manage.project_grants, huetix_telegram_manage.project_grant_audit FROM PUBLIC;

CREATE FUNCTION huetix_telegram_manage.list_project_grants(
    p_project text, p_owner text, p_after bigint, p_limit integer
) RETURNS TABLE (telegram_user_id bigint, revision bigint, permission_mask smallint)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $list$
    SELECT g.telegram_user_id, g.revision, g.permission_mask
    FROM huetix_m0.projects AS p
    JOIN huetix_telegram_manage.project_grants AS g ON g.project_id = p.id
    WHERE p.id = p_project AND p.owner_username = p_owner AND p_owner <> ''
      AND p_after >= 0 AND p_after < 4503599627370496 AND g.telegram_user_id > p_after
    ORDER BY g.telegram_user_id
    LIMIT CASE WHEN p_limit BETWEEN 1 AND 100 THEN p_limit ELSE 0 END;
$list$;

-- Caller has checked owner session/CSRF and owns the core project row lock in
-- the same transaction. The definer rechecks the exact stock owner and scope.
-- Expected revision 0 means absent; wanted mask 0 means revoke.
CREATE FUNCTION huetix_telegram_manage.set_project_grant(
    p_project text, p_owner text, p_user bigint, p_expected bigint, p_mask smallint
) RETURNS TABLE (outcome text, revision bigint, permission_mask smallint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $write$
DECLARE
    before_revision bigint;
    before_mask smallint;
    next_revision bigint;
BEGIN
    IF p_owner IS NULL OR p_owner = '' OR p_project IS NULL
       OR p_user IS NULL OR p_user <= 0 OR p_user >= 4503599627370496
       OR p_expected IS NULL OR p_expected < 0 OR p_mask IS NULL OR p_mask NOT BETWEEN 0 AND 7 THEN
        RETURN QUERY SELECT 'invalid'::text, NULL::bigint, NULL::smallint;
        RETURN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM huetix_m0.projects AS p WHERE p.id = p_project AND p.owner_username = p_owner) THEN
        RETURN QUERY SELECT 'not_found'::text, NULL::bigint, NULL::smallint;
        RETURN;
    END IF;

    SELECT g.revision, g.permission_mask INTO before_revision, before_mask
    FROM huetix_telegram_manage.project_grants AS g
    WHERE g.project_id = p_project AND g.telegram_user_id = p_user
    FOR UPDATE;
    IF NOT FOUND THEN
        before_revision := 0;
        before_mask := 0;
    END IF;
    IF p_expected <> before_revision THEN
        RETURN QUERY SELECT 'conflict'::text, before_revision, before_mask;
        RETURN;
    END IF;
    IF p_mask = before_mask THEN
        RETURN QUERY SELECT 'unchanged'::text, before_revision, before_mask;
        RETURN;
    END IF;
    IF before_revision = 9223372036854775807 THEN
        RETURN QUERY SELECT 'exhausted'::text, before_revision, before_mask;
        RETURN;
    END IF;

    next_revision := before_revision + 1;
    IF before_revision = 0 THEN
        INSERT INTO huetix_telegram_manage.project_grants (project_id,telegram_user_id,revision,permission_mask)
        VALUES (p_project,p_user,next_revision,p_mask)
        ON CONFLICT ON CONSTRAINT project_grants_pkey DO NOTHING;
        IF NOT FOUND THEN
            RETURN QUERY SELECT 'conflict'::text, NULL::bigint, NULL::smallint;
            RETURN;
        END IF;
    ELSE
        UPDATE huetix_telegram_manage.project_grants AS g
        SET revision = next_revision, permission_mask = p_mask
        WHERE g.project_id = p_project AND g.telegram_user_id = p_user;
    END IF;
    INSERT INTO huetix_telegram_manage.project_grant_audit
        (project_id,telegram_user_id,revision,old_mask,new_mask,owner_username)
    VALUES (p_project,p_user,next_revision,before_mask,p_mask,p_owner);

    RETURN QUERY SELECT 'changed'::text, next_revision, p_mask;
END;
$write$;

REVOKE ALL ON FUNCTION huetix_telegram_manage.list_project_grants(text,text,bigint,integer) FROM PUBLIC;
REVOKE ALL ON FUNCTION huetix_telegram_manage.set_project_grant(text,text,bigint,bigint,smallint) FROM PUBLIC;
