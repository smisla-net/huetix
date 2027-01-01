package notificationcapture

// These CTEs attest the two actual SECURITY DEFINER storage targets, not
// just the installation receipt. They run in the same snapshot as the
// trigger, function, and core catalog proof. The optional delivery table may
// reference intents through the original built-in RI checks only.
const captureStorageInstalledCTEs = `
storage_tables AS (
 SELECT c.* FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace AND n.nspname='huetix_notify'
 WHERE c.relname IN ('project_bindings','project_intents')
), storage_expected_cols(relname,attnum,attname,typ) AS (VALUES
 ('project_bindings',1,'project_id','pg_catalog.text'),
 ('project_bindings',2,'event_kind','pg_catalog.text'),
 ('project_bindings',3,'slot','pg_catalog.int2'),
 ('project_bindings',4,'destination_id','pg_catalog.text'),
 ('project_bindings',5,'revision','pg_catalog.int8'),
 ('project_intents',1,'project_id','pg_catalog.text'),
 ('project_intents',2,'event_ref','pg_catalog.text'),
 ('project_intents',3,'destination_id','pg_catalog.text'),
 ('project_intents',4,'revision','pg_catalog.int8'),
 ('project_intents',5,'event_kind','pg_catalog.text'),
 ('project_intents',6,'order_ref','pg_catalog.text'),
 ('project_intents',7,'method','pg_catalog.text'),
 ('project_intents',8,'amount_raw','pg_catalog.numeric'),
 ('project_intents',9,'occurred_at','pg_catalog.timestamptz')
), storage_cols AS (
 SELECT c.relname,a.*,t.typcollation
 FROM storage_tables c JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attnum>0
 JOIN pg_catalog.pg_type t ON t.oid=a.atttypid
), storage_checks AS (
 SELECT t.relname,c.conname,c.convalidated,c.conenforced,c.conislocal,c.coninhcount,c.conparentid,
        CASE WHEN tokenized.original=deparsed.raw
          AND pg_catalog.strpos(deparsed.raw,pg_catalog.chr(92))=0 THEN tokenized.normalized END AS expr
 FROM storage_tables t JOIN pg_catalog.pg_constraint c ON c.conrelid=t.oid AND c.contype='c'
 CROSS JOIN LATERAL (SELECT pg_catalog.pg_get_expr(c.conbin,c.conrelid,false) AS raw) deparsed
 -- Allow formatting variance only outside quoted literals/identifiers.
 -- A lexer gap or a backslash-escaped spelling does not qualify.
 CROSS JOIN LATERAL (
   SELECT pg_catalog.string_agg(q.parts[1],'' ORDER BY q.ord) AS original,
          pg_catalog.string_agg(CASE
            WHEN pg_catalog.left(q.parts[1],1) IN (pg_catalog.chr(39),pg_catalog.chr(34)) THEN q.parts[1]
            ELSE pg_catalog.regexp_replace(q.parts[1],'[[:space:]()]','','g') END,'' ORDER BY q.ord) AS normalized
   FROM pg_catalog.regexp_matches(deparsed.raw,$capture_tokens$('(?:[^']|'')*'|"(?:[^"]|"")*"|[^'"]+)$capture_tokens$,'g')
     WITH ORDINALITY AS q(parts,ord)
 ) tokenized
), storage_indexes AS (
 SELECT t.relname,i.indrelid,i.indexrelid,c.relname AS name,i.indisunique,i.indisprimary,i.indisvalid,
        i.indisready,i.indislive,i.indimmediate,i.indnullsnotdistinct,i.indpred,i.indexprs,i.indnatts,i.indnkeyatts,
        a.amname,
        (SELECT pg_catalog.array_agg(k.attnum ORDER BY k.ord)
         FROM pg_catalog.unnest(i.indkey::pg_catalog.int2[]) WITH ORDINALITY k(attnum,ord)) AS positions,
        (SELECT count(*)=i.indnatts AND bool_and(o.opcdefault AND o.opcintype=at.atttypid AND o.opcmethod=c.relam
                AND ns.nspname='pg_catalog' AND o.opcname IN ('text_ops','int2_ops','timestamptz_ops')
                AND coll.oid=at.attcollation)
         FROM pg_catalog.unnest(i.indkey::pg_catalog.int2[]) WITH ORDINALITY k(attnum,ord)
         JOIN pg_catalog.unnest(i.indclass::pg_catalog.oid[]) WITH ORDINALITY q(opc,ord) ON q.ord=k.ord
         JOIN pg_catalog.unnest(i.indcollation::pg_catalog.oid[]) WITH ORDINALITY coll(oid,ord) ON coll.ord=k.ord
         JOIN pg_catalog.pg_attribute at ON at.attrelid=i.indrelid AND at.attnum=k.attnum
         JOIN pg_catalog.pg_opclass o ON o.oid=q.opc JOIN pg_catalog.pg_namespace ns ON ns.oid=o.opcnamespace) AS standard_ops
 FROM storage_tables t JOIN pg_catalog.pg_index i ON i.indrelid=t.oid
 JOIN pg_catalog.pg_class c ON c.oid=i.indexrelid JOIN pg_catalog.pg_am a ON a.oid=c.relam
)
`

const captureStorageInstalledGuard = `
   AND (SELECT count(*)=2 AND bool_and(c.relowner=t.owner AND c.relkind='r' AND c.relpersistence='p'
        AND NOT(c.relispartition OR c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules)) FROM storage_tables c)
   AND (SELECT count(*)=14 AND bool_and(e.attname IS NOT NULL AND a.attname IS NOT NULL
        AND NOT a.attisdropped AND a.attnotnull AND NOT a.atthasdef AND a.attidentity='' AND a.attgenerated=''
        AND a.attislocal AND a.attinhcount=0 AND a.atttypmod=-1 AND a.attcollation=a.typcollation
        AND a.atttypid=e.typ::pg_catalog.regtype AND COALESCE(pg_catalog.cardinality(a.attacl),0)=0)
       FROM storage_expected_cols e FULL JOIN storage_cols a
       ON (e.relname,e.attnum,e.attname)=(a.relname,a.attnum,a.attname))
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits inh JOIN storage_tables c ON c.oid IN (inh.inhrelid,inh.inhparent))
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_rewrite w JOIN storage_tables c ON c.oid=w.ev_class)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint k JOIN storage_tables c ON c.oid=k.conrelid
       WHERE NOT k.convalidated OR NOT k.conenforced OR NOT k.conislocal OR k.coninhcount<>0 OR k.conparentid<>0
          OR k.contype NOT IN ('n','c','p','u'))
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger g JOIN storage_tables c ON c.oid=g.tgrelid
       WHERE NOT (g.tgisinternal AND g.tgenabled='O' AND (g.tgtype & 4)=0 AND c.relname='project_intents'
         AND EXISTS (SELECT FROM pg_catalog.pg_constraint k JOIN pg_catalog.pg_class d ON d.oid=k.conrelid
            JOIN pg_catalog.pg_namespace ns ON ns.oid=d.relnamespace
            JOIN pg_catalog.pg_proc f ON f.oid=g.tgfoid JOIN pg_catalog.pg_namespace fs ON fs.oid=f.pronamespace
            WHERE k.oid=g.tgconstraint AND k.contype='f' AND k.confrelid=c.oid AND k.convalidated AND k.conenforced
              AND d.relname='project_delivery' AND d.relkind='r' AND d.relowner=t.owner AND ns.nspname='huetix_notify'
              AND k.conkey=ARRAY[1,2,3]::pg_catalog.int2[] AND k.confkey=ARRAY[1,2,3]::pg_catalog.int2[]
              AND fs.nspname='pg_catalog' AND f.proname IN ('RI_FKey_noaction_del','RI_FKey_noaction_upd'))))
   AND (SELECT count(*)=5 AND bool_and(a.grantor=t.owner AND a.grantee=r.oid AND NOT a.is_grantable
        AND (a.privilege_type='SELECT' OR (c.relname='project_bindings' AND a.privilege_type IN ('INSERT','UPDATE','DELETE'))))
        FROM storage_tables c CROSS JOIN LATERAL pg_catalog.aclexplode(
          COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee<>t.owner)
   AND (SELECT bool_and(pg_catalog.has_table_privilege(r.oid,c.oid,'SELECT')
        AND pg_catalog.has_table_privilege(t.owner,c.oid,'SELECT') AND pg_catalog.has_table_privilege(t.owner,c.oid,'INSERT')
        AND NOT pg_catalog.has_table_privilege(r.oid,c.oid,'TRUNCATE,REFERENCES,TRIGGER,MAINTAIN,SELECT WITH GRANT OPTION')
        AND CASE WHEN c.relname='project_bindings' THEN
              pg_catalog.has_table_privilege(r.oid,c.oid,'INSERT') AND pg_catalog.has_table_privilege(r.oid,c.oid,'UPDATE')
              AND pg_catalog.has_table_privilege(r.oid,c.oid,'DELETE')
              AND NOT pg_catalog.has_table_privilege(r.oid,c.oid,'INSERT WITH GRANT OPTION,UPDATE WITH GRANT OPTION,DELETE WITH GRANT OPTION')
          ELSE NOT pg_catalog.has_table_privilege(r.oid,c.oid,'INSERT,UPDATE,DELETE')
               AND NOT pg_catalog.has_any_column_privilege(r.oid,c.oid,'INSERT,UPDATE,REFERENCES') END) FROM storage_tables c)
   AND (SELECT count(*)=9 AND bool_and(convalidated AND conenforced AND conislocal AND coninhcount=0 AND conparentid=0
        AND expr IS NOT NULL AND CASE relname::pg_catalog.text||'.'||conname::pg_catalog.text
          WHEN 'project_bindings.project_bindings_event_kind_check' THEN
              expr='event_kind=ANYARRAY[''invoice.created''::text,''payment.confirmed''::text]'
          WHEN 'project_bindings.project_bindings_slot_check' THEN expr='slot>=1ANDslot<=16'
          WHEN 'project_bindings.project_bindings_destination_id_check' THEN expr='destination_id~''^[a-z0-9][a-z0-9_-]{0,63}$''::text'
          WHEN 'project_bindings.project_bindings_revision_check' THEN expr IN ('revision>0','revision>0::bigint','revision>''0''::bigint')
          WHEN 'project_intents.project_intents_event_ref_check' THEN expr='event_ref~''^EV-[0-9a-f]{32}$''::text'
          WHEN 'project_intents.project_intents_event_kind_check' THEN
              expr='event_kind=ANYARRAY[''invoice.created''::text,''payment.confirmed''::text]'
          WHEN 'project_intents.project_intents_order_ref_check' THEN expr='order_ref~''^HX-[0-9a-f]{32}$''::text'
          WHEN 'project_intents.project_intents_revision_check' THEN expr IN ('revision>0','revision>0::bigint','revision>''0''::bigint')
          WHEN 'project_intents.project_intents_amount_raw_check' THEN expr IN (
             'amount_raw>0ANDamount_raw=truncamount_raw','amount_raw>0::numericANDamount_raw=truncamount_raw',
             'amount_raw>''0''::numericANDamount_raw=truncamount_raw')
          ELSE false END) FROM storage_checks)
   AND (SELECT count(*)=4 AND bool_and(indisvalid AND indisready AND indislive AND (NOT indisunique OR indimmediate)
          AND NOT indnullsnotdistinct AND indpred IS NULL AND indexprs IS NULL AND indnatts=indnkeyatts
          AND amname='btree' AND standard_ops IS TRUE AND CASE relname::pg_catalog.text||'.'||name::pg_catalog.text
            WHEN 'project_bindings.project_bindings_pkey' THEN indisunique AND indisprimary AND positions=ARRAY[1,2,3]::pg_catalog.int2[]
            WHEN 'project_bindings.project_bindings_project_id_event_kind_destination_id_key' THEN
                indisunique AND NOT indisprimary AND positions=ARRAY[1,2,4]::pg_catalog.int2[]
            WHEN 'project_intents.project_intents_pkey' THEN indisunique AND indisprimary AND positions=ARRAY[1,2,3]::pg_catalog.int2[]
            WHEN 'project_intents.capture_intents_time' THEN NOT indisunique AND NOT indisprimary AND positions=ARRAY[9,1,2,3]::pg_catalog.int2[]
            ELSE false END) FROM storage_indexes)
   AND (SELECT count(*)=3 AND bool_and(k.conindid=i.indexrelid AND NOT k.condeferrable AND NOT k.condeferred
          AND k.conkey=i.positions AND ((k.contype='p' AND i.indisprimary)
            OR (k.contype='u' AND i.indisunique AND NOT i.indisprimary)))
        FROM storage_tables c JOIN pg_catalog.pg_constraint k ON k.conrelid=c.oid AND k.contype IN ('p','u')
        JOIN storage_indexes i ON i.indrelid=c.oid AND i.indexrelid=k.conindid)
`
