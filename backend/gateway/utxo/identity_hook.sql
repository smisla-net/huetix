WITH scope AS (
 SELECT m.nspowner AS owner, r.oid AS actor, o.oid AS orders, n.oid AS ns, c.oid AS identities
 FROM pg_catalog.pg_namespace m
 JOIN pg_catalog.pg_class o ON o.relnamespace=m.oid AND o.relname='orders' AND o.relowner=m.nspowner
 JOIN pg_catalog.pg_namespace n ON n.nspname='huetix_utxo' AND n.nspowner=m.nspowner
 JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid AND c.relname='identities' AND c.relowner=n.nspowner
 JOIN pg_catalog.pg_roles r ON r.rolname=current_user AND r.oid<>m.nspowner
 WHERE m.nspname='huetix_m0' AND current_user=session_user
   AND __SUPPORTED_POSTGRESQL_RELEASE__
   AND pg_catalog.current_setting('session_replication_role')='origin'
   AND NOT pg_catalog.has_parameter_privilege(r.oid,'session_replication_role','SET')
   AND c.relkind='r' AND c.relpersistence='p' AND NOT c.relispartition
   AND NOT (c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits WHERE inhrelid=c.oid OR inhparent=c.oid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid=c.oid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_rewrite WHERE ev_class=c.oid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger WHERE tgrelid=c.oid AND NOT tgisinternal)
   AND (SELECT pg_catalog.count(*)=1 AND pg_catalog.bool_and(
         a.grantor=n.nspowner AND a.grantee=r.oid AND a.privilege_type='USAGE' AND NOT a.is_grantable)
        FROM pg_catalog.aclexplode(COALESCE(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
        WHERE a.grantee<>n.nspowner)
   AND (SELECT pg_catalog.count(*)=2 AND pg_catalog.bool_and(
         a.grantor=c.relowner AND a.grantee=r.oid AND a.privilege_type IN ('SELECT','INSERT') AND NOT a.is_grantable)
        FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
        WHERE a.grantee<>c.relowner)
), storage AS (
 SELECT s.*
 FROM scope s
 WHERE (SELECT pg_catalog.array_agg(a.attname::pg_catalog.text ORDER BY a.attnum)
         = ARRAY['trade_id','project_id','external_order_id','method']
        AND pg_catalog.bool_and(NOT a.attisdropped AND a.attnotnull AND NOT a.atthasdef
         AND a.atttypid='pg_catalog.text'::pg_catalog.regtype AND a.atttypmod=-1
         AND a.attcollation='pg_catalog."default"'::pg_catalog.regcollation
         AND a.attidentity='' AND a.attgenerated='' AND a.attacl IS NULL)
        FROM pg_catalog.pg_attribute a WHERE a.attrelid=s.identities AND a.attnum>0)
   AND (SELECT pg_catalog.count(*)=4 AND pg_catalog.bool_and(d.conenforced AND d.convalidated AND NOT d.condeferrable
          AND NOT d.condeferred AND d.conparentid=0 AND d.conislocal)
        FROM pg_catalog.pg_constraint d WHERE d.conrelid=s.identities AND d.contype<>'n')
   AND EXISTS (SELECT FROM pg_catalog.pg_constraint d WHERE d.conrelid=s.identities AND d.contype='c'
        AND pg_catalog.pg_get_constraintdef(d.oid,false)=
         'CHECK ((method = ANY (ARRAY[''existing''::text, ''bitcoin.btc''::text, ''litecoin.ltc''::text])))')
   AND (SELECT pg_catalog.count(DISTINCT (expected.kind,expected.keys))=3
        FROM (VALUES ('p','trade_id'), ('u','project_id, external_order_id'),
                     ('u','trade_id, project_id, external_order_id, method')) AS expected(kind,keys)
        JOIN pg_catalog.pg_constraint d ON d.conrelid=s.identities AND d.contype::pg_catalog.text=expected.kind
        JOIN pg_catalog.pg_index i ON i.indexrelid=d.conindid AND i.indrelid=s.identities
        JOIN pg_catalog.pg_class x ON x.oid=i.indexrelid
        WHERE i.indisunique AND i.indisvalid AND i.indisready AND i.indislive AND i.indimmediate
          AND i.indpred IS NULL AND i.indexprs IS NULL
          AND pg_catalog.pg_get_indexdef(x.oid,0,false)=pg_catalog.format(
           'CREATE UNIQUE INDEX %I ON huetix_utxo.identities USING btree (%s)',x.relname,expected.keys))
   AND (SELECT pg_catalog.count(*)=3 FROM pg_catalog.pg_index i WHERE i.indrelid=s.identities)
)
SELECT t.oid::pg_catalog.int8 AS oid
FROM storage s
JOIN pg_catalog.pg_trigger t ON t.tgrelid=s.orders AND t.tgname='utxo_identity_v1'
JOIN pg_catalog.pg_proc p ON p.oid=t.tgfoid AND p.pronamespace=s.ns AND p.proname='claim_v1'
JOIN pg_catalog.pg_language l ON l.oid=p.prolang AND l.lanname='plpgsql'
WHERE NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=5 AND t.tgconstraint=0 AND t.tgparentid=0
  AND t.tgconstrrelid=0 AND t.tgconstrindid=0 AND NOT t.tgdeferrable AND NOT t.tginitdeferred
  AND t.tgnargs=0 AND pg_catalog.octet_length(t.tgargs)=0 AND t.tgattr=''::pg_catalog.int2vector
  AND t.tgqual IS NULL AND t.tgoldtable IS NULL AND t.tgnewtable IS NULL
  AND pg_catalog.pg_get_triggerdef(t.oid,false)=
   'CREATE TRIGGER utxo_identity_v1 AFTER INSERT ON huetix_m0.orders FOR EACH ROW EXECUTE FUNCTION huetix_utxo.claim_v1()'
  AND p.proowner=s.owner AND p.prokind='f' AND NOT (p.prosecdef OR p.proleakproof OR p.proisstrict OR p.proretset)
  AND p.provolatile='v' AND p.proparallel='u' AND p.pronargs=0 AND p.provariadic=0
  AND p.proargdefaults IS NULL AND p.proallargtypes IS NULL AND p.proargnames IS NULL AND p.proargmodes IS NULL
  AND p.prorettype='pg_catalog.trigger'::pg_catalog.regtype AND p.prosupport=0
  AND p.proconfig=ARRAY['search_path=pg_catalog, pg_temp']::pg_catalog.text[]
  AND p.prosrc=$1::pg_catalog.text
  AND (SELECT pg_catalog.count(*)=1 AND pg_catalog.bool_and(
        a.grantor=s.owner AND a.grantee=s.owner AND a.privilege_type='EXECUTE' AND NOT a.is_grantable)
       FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger other WHERE other.tgfoid=p.oid AND other.oid<>t.oid)
