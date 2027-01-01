-- Optional owner-provisioned schema. Never part of the stock migration ledger.
-- Apply this file once in one transaction after ordinary projects exist.
-- Setting and reader roles have no writable financial privileges.
DO $check$
BEGIN
 IF current_user<>'huetix_checkout_policy_owner' OR current_user<>session_user
    OR pg_catalog.to_regclass('huetix_m0.projects') IS NULL
    OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
    OR NOT pg_catalog.pg_try_advisory_xact_lock(1213547347,0)
    OR NOT EXISTS(SELECT FROM pg_catalog.pg_namespace n WHERE n.nspname='huetix_checkout_policy_v1'
       AND pg_catalog.pg_get_userbyid(n.nspowner)=current_user
       AND NOT EXISTS(SELECT FROM pg_catalog.aclexplode(COALESCE(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) acl
           WHERE acl.grantee<>n.nspowner)
       -- Unassigned predefined NOLOGIN roles may have implicit USAGE.
       -- Count any usable capability, including a group with SET-only members.
       AND NOT EXISTS(SELECT FROM pg_catalog.pg_roles r WHERE r.oid<>n.nspowner AND NOT r.rolsuper
           AND (r.rolcanlogin OR EXISTS(SELECT FROM pg_catalog.pg_auth_members m WHERE m.roleid=r.oid))
           AND pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE,USAGE'))
       AND NOT EXISTS(SELECT FROM pg_catalog.pg_depend d
           WHERE d.refclassid='pg_catalog.pg_namespace'::pg_catalog.regclass AND d.refobjid=n.oid)
       AND NOT EXISTS(SELECT FROM pg_catalog.pg_default_acl a WHERE a.defaclnamespace=n.oid
            OR (a.defaclnamespace=0 AND a.defaclrole=n.nspowner)))
    OR pg_catalog.has_schema_privilege('huetix_m0','CREATE')
    OR NOT pg_catalog.has_column_privilege('huetix_m0.projects','id','SELECT')
    OR pg_catalog.has_table_privilege('huetix_m0.projects','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_any_column_privilege('huetix_m0.projects','INSERT,UPDATE,REFERENCES')
    OR NOT (SELECT pg_catalog.count(*)=3 AND pg_catalog.bool_and(NOT
       (r.rolsuper OR r.rolinherit OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
       AND r.rolcanlogin=(r.rolname<>'huetix_checkout_policy_read')
       AND NOT EXISTS(SELECT FROM pg_catalog.pg_auth_members m
           WHERE r.oid=m.member OR (r.oid=m.roleid AND r.rolname<>'huetix_checkout_policy_read')))
       FROM pg_catalog.pg_roles r WHERE r.rolname IN
       ('huetix_checkout_policy_owner','huetix_checkout_policy_operator','huetix_checkout_policy_read'))
 THEN RAISE EXCEPTION 'checkout policy setup refused'; END IF;
END
$check$;

REVOKE ALL ON SCHEMA huetix_checkout_policy_v1 FROM PUBLIC;
CREATE TABLE huetix_checkout_policy_v1.installation (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 enabled boolean NOT NULL DEFAULT false,
 epoch bigint NOT NULL DEFAULT 1 CHECK(epoch>0 AND (epoch<9223372036854775807 OR NOT enabled))
);
INSERT INTO huetix_checkout_policy_v1.installation DEFAULT VALUES;
CREATE TABLE huetix_checkout_policy_v1.project (
 project_id text COLLATE "C" PRIMARY KEY CHECK(project_id~'^prj_[0-9a-f]{32}$'),
 slot integer GENERATED ALWAYS AS IDENTITY (MINVALUE 1 MAXVALUE 2147483647 NO CYCLE) UNIQUE,
 enabled boolean NOT NULL DEFAULT false,
 epoch bigint NOT NULL DEFAULT 1 CHECK(epoch>0 AND (epoch<9223372036854775807 OR NOT enabled))
);
-- Assigned only by the setup owner. An OID or a login name alone is
-- insufficient. The binding is never populated from a user API or request.
CREATE TABLE huetix_checkout_policy_v1.reader (
 role_id oid PRIMARY KEY,
 login name NOT NULL UNIQUE,
 project_id text COLLATE "C" NOT NULL REFERENCES huetix_checkout_policy_v1.project(project_id)
);

-- Reuse the existing fixture contract's two-int gate namespace: 0 is
-- installation, positive slots belong to one immutable project. Role owner
-- maintenance/backups are out of band (unknown continuity requires OFF and
-- key rotation). Sessions created by this slice cannot alter schema or rows.
CREATE FUNCTION huetix_checkout_policy_v1.provision_scope(p text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $setup$
BEGIN
 IF session_user<>'huetix_checkout_policy_operator'
    OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
    OR p IS NULL OR p!~'^prj_[0-9a-f]{32}$'
    OR NOT pg_catalog.pg_try_advisory_xact_lock(1213547347,0)
    OR NOT EXISTS(SELECT FROM huetix_m0.projects a WHERE a.id=p)
 THEN RETURN false; END IF;
 IF NOT EXISTS(SELECT FROM huetix_checkout_policy_v1.project q WHERE q.project_id=p) THEN
   INSERT INTO huetix_checkout_policy_v1.project(project_id) VALUES(p);
 END IF;
 RETURN true;
END
$setup$;

CREATE FUNCTION huetix_checkout_policy_v1.set_install(expected bigint, requested boolean)
 RETURNS TABLE(enabled boolean,epoch bigint)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $install$
DECLARE s huetix_checkout_policy_v1.installation%ROWTYPE;
BEGIN
 IF session_user<>'huetix_checkout_policy_operator'
    OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
    OR expected IS NULL OR expected<=0 OR requested IS NULL
    OR NOT pg_catalog.pg_try_advisory_xact_lock(1213547347,0)
 THEN RETURN; END IF;
 SELECT i.* INTO s FROM huetix_checkout_policy_v1.installation i WHERE i.singleton;
 IF NOT FOUND OR s.epoch<>expected THEN RETURN; END IF;
 IF s.enabled=requested THEN RETURN QUERY SELECT s.enabled,s.epoch; RETURN; END IF;
 IF s.epoch=9223372036854775807 OR (requested AND s.epoch=9223372036854775806) THEN RETURN; END IF;
 RETURN QUERY UPDATE huetix_checkout_policy_v1.installation i SET enabled=requested,epoch=i.epoch+1
   WHERE i.singleton AND i.epoch=expected RETURNING i.enabled,i.epoch;
END
$install$;

CREATE FUNCTION huetix_checkout_policy_v1.set_project(p text,expected bigint,requested boolean)
 RETURNS TABLE(enabled boolean,epoch bigint)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $project$
DECLARE
 gate integer;
 s huetix_checkout_policy_v1.project%ROWTYPE;
BEGIN
 IF session_user<>'huetix_checkout_policy_operator'
    OR pg_catalog.current_setting('transaction_isolation')<>'read committed'
    OR p IS NULL OR p!~'^prj_[0-9a-f]{32}$'
    OR expected IS NULL OR expected<=0 OR requested IS NULL
    OR NOT pg_catalog.pg_try_advisory_xact_lock_shared(1213547347,0)
 THEN RETURN; END IF;
 SELECT q.slot INTO gate FROM huetix_checkout_policy_v1.project q WHERE q.project_id=p;
 IF NOT FOUND OR NOT pg_catalog.pg_try_advisory_xact_lock(1213547347,gate) THEN RETURN; END IF;
 SELECT q.* INTO s FROM huetix_checkout_policy_v1.project q WHERE q.project_id=p;
 IF NOT FOUND OR s.epoch<>expected THEN RETURN; END IF;
 IF s.enabled=requested THEN RETURN QUERY SELECT s.enabled,s.epoch; RETURN; END IF;
 IF s.epoch=9223372036854775807 OR (requested AND s.epoch=9223372036854775806) THEN RETURN; END IF;
 RETURN QUERY UPDATE huetix_checkout_policy_v1.project q SET enabled=requested,epoch=q.epoch+1
   WHERE q.project_id=p AND q.epoch=expected RETURNING q.enabled,q.epoch;
END
$project$;

CREATE FUNCTION huetix_checkout_policy_v1.scoped_snapshot(p text)
 RETURNS TABLE(install_enabled boolean,install_epoch bigint, project_enabled boolean,project_epoch bigint)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $snapshot$
DECLARE gate integer;
BEGIN
 IF pg_catalog.current_setting('transaction_isolation')<>'read committed'
    OR p IS NULL OR p!~'^prj_[0-9a-f]{32}$'
    OR NOT pg_catalog.pg_has_role(session_user,'huetix_checkout_policy_read','USAGE')
 THEN RETURN; END IF;
 SELECT q.slot INTO gate FROM huetix_checkout_policy_v1.project q
 JOIN huetix_checkout_policy_v1.reader b ON b.project_id=q.project_id
 WHERE q.project_id=p AND b.login=session_user AND b.role_id=pg_catalog.to_regrole(session_user::text)::oid;
 IF NOT FOUND OR NOT pg_catalog.pg_try_advisory_xact_lock_shared(1213547347,0)
    OR NOT pg_catalog.pg_try_advisory_xact_lock_shared(1213547347,gate)
 THEN RETURN; END IF;
 RETURN QUERY SELECT i.enabled,i.epoch,q.enabled,q.epoch
 FROM huetix_checkout_policy_v1.installation i CROSS JOIN huetix_checkout_policy_v1.project q
 JOIN huetix_checkout_policy_v1.reader b ON b.project_id=q.project_id
 WHERE i.singleton AND q.project_id=p AND q.slot=gate AND b.login=session_user
   AND b.role_id=pg_catalog.to_regrole(session_user::text)::oid;
END
$snapshot$;

REVOKE ALL ON ALL TABLES IN SCHEMA huetix_checkout_policy_v1 FROM PUBLIC,huetix_checkout_policy_operator,huetix_checkout_policy_read;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA huetix_checkout_policy_v1 FROM PUBLIC,huetix_checkout_policy_operator,huetix_checkout_policy_read;
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA huetix_checkout_policy_v1 FROM PUBLIC,huetix_checkout_policy_operator,huetix_checkout_policy_read;
GRANT USAGE ON SCHEMA huetix_checkout_policy_v1 TO huetix_checkout_policy_operator,huetix_checkout_policy_read;
GRANT EXECUTE ON FUNCTION huetix_checkout_policy_v1.provision_scope(text),
 huetix_checkout_policy_v1.set_install(bigint,boolean),huetix_checkout_policy_v1.set_project(text,bigint,boolean)
 TO huetix_checkout_policy_operator;
GRANT EXECUTE ON FUNCTION huetix_checkout_policy_v1.scoped_snapshot(text) TO huetix_checkout_policy_read;
