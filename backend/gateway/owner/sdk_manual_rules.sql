-- The gateway delegates rule publication through
-- two bounded routines. The runtime cannot modify protected tables directly.
CREATE FUNCTION huetix_coss.manual_fiat_rule(p_owner text,p_project text,p_fiat text)
RETURNS TABLE(rate text,expires_at timestamptz,signing_version bigint,active boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $query$
 SELECT r.fiat_per_asset,r.expires_at,r.callback_version,
   p.current_address=r.recipient
     AND statement_timestamp()>=r.starts_at AND statement_timestamp()<r.expires_at
 FROM huetix_m0.manual_fiat_rule_head_v2 h
 JOIN huetix_m0.manual_fiat_rule_revision_v2 r USING(project_id,fiat,project_revision)
 JOIN huetix_m0.projects p ON p.id=r.project_id
 WHERE (p.id,p.owner_username,h.fiat)=(p_project,p_owner,p_fiat)
   AND session_user='huetix_runtime'
$query$;

CREATE FUNCTION huetix_coss.publish_manual_fiat_rule(
 p_owner text,p_project text,p_fiat text,p_origin text,p_revision text,p_rate text,p_hours integer,p_signing bigint
) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $publish$
DECLARE
 stamp timestamptz;
 recipient text;
 signing bigint;
 applied_profile text;
 scale integer;
BEGIN
 IF session_user<>'huetix_runtime' OR p_hours IS NULL OR p_hours NOT BETWEEN 0 AND 24 THEN RETURN false; END IF;
 scale:=huetix_m0.manual_fiat_minor_scale_v2(p_fiat);
 IF scale IS NULL THEN RETURN false; END IF;
 SELECT p.current_address,p.callback_version INTO recipient,signing
 FROM huetix_m0.projects p WHERE (p.id,p.owner_username)=(p_project,p_owner) FOR UPDATE OF p;
 IF NOT FOUND THEN RETURN false; END IF;
 IF p_hours=0 THEN
   DELETE FROM huetix_m0.manual_fiat_rule_head_v2 WHERE project_id=p_project AND fiat=p_fiat;
   RETURN true;
 END IF;
 IF recipient IS NULL OR signing IS NULL OR signing IS DISTINCT FROM p_signing OR NOT EXISTS(SELECT FROM huetix_m0.callback_versions c
   WHERE (c.project_id,c.version)=(p_project,signing) AND c.destination ~ '^https://') THEN RETURN false; END IF;
 IF p_rate IS NULL OR p_rate COLLATE "C" !~ '^(0|[1-9][0-9]{0,28})([.][0-9]{1,18})?$' THEN RETURN false; END IF;
 IF p_rate::numeric<=0 THEN RETURN false; END IF;
 stamp:=clock_timestamp();
 INSERT INTO huetix_m0.manual_fiat_installation_v2(singleton,revision,checkout_origin)
 VALUES(true,'coss-manual-v2',p_origin) ON CONFLICT (singleton) DO NOTHING;
 IF NOT EXISTS(SELECT FROM huetix_m0.manual_fiat_installation_v2
   WHERE singleton AND revision='coss-manual-v2' AND checkout_origin=p_origin)
 THEN RETURN false; END IF;
 INSERT INTO huetix_m0.fixed_fiat_callback_versions(project_id,version,profile)
 VALUES(p_project,signing,'huetix-paid-v3') ON CONFLICT (project_id,version) DO NOTHING;
 SELECT c.profile INTO applied_profile FROM huetix_m0.fixed_fiat_callback_versions c
 WHERE (c.project_id,c.version)=(p_project,signing);
 IF applied_profile IS DISTINCT FROM 'huetix-paid-v3' THEN RETURN false; END IF;
 INSERT INTO huetix_m0.manual_fiat_rule_revision_v2(
   project_id,fiat,minor_scale,project_revision,global_revision,policy_revision,actor_id,
   recipient,callback_version,fiat_per_asset,recorded_at,starts_at,expires_at,
   min_fiat_minor,max_fiat_minor,min_fiat_per_asset,max_fiat_per_asset,max_adjustment_cents
 ) VALUES(p_project,p_fiat,scale,p_revision,'coss-manual-v2','coss-manual-v2','coss-owner',
   recipient,signing,p_rate,stamp,stamp,stamp+make_interval(hours=>p_hours),
   -- Half-up first reaches one USDT cent at exactly 0.005 USDT.
   greatest(1,ceil(p_rate::numeric * ('1'||repeat('0',scale))::numeric * 0.005))::text,
   repeat('9',29+scale),p_rate,p_rate,4);
 INSERT INTO huetix_m0.manual_fiat_rule_head_v2(project_id,fiat,project_revision)
 VALUES(p_project,p_fiat,p_revision)
 ON CONFLICT (project_id,fiat) DO UPDATE SET project_revision=excluded.project_revision;
 RETURN true;
END
$publish$;

REVOKE ALL ON FUNCTION huetix_coss.manual_fiat_rule(text,text,text),
 huetix_coss.publish_manual_fiat_rule(text,text,text,text,text,text,integer,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION huetix_coss.manual_fiat_rule(text,text,text),
 huetix_coss.publish_manual_fiat_rule(text,text,text,text,text,text,integer,bigint),
 huetix_m0.read_manual_fiat_rule_v2(text,text,text),
 huetix_m0.issue_manual_fiat_v2(text,text,text,text,bigint,bigint,jsonb) TO huetix_runtime;
