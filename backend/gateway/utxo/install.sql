-- Optional Bitcoin and Litecoin extension. Run once as the existing migration owner, with
-- application writers stopped. Keep this schema and the hook on rollback.
BEGIN;
SET LOCAL search_path TO pg_catalog, pg_temp;
SET LOCAL lock_timeout='5s';
LOCK TABLE huetix_m0.orders IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
 IF (SELECT count(*) FROM huetix_m0.schema_migrations) <> 22
    OR NOT EXISTS (SELECT FROM huetix_m0.schema_migrations WHERE version=22 AND name='fixed-fiat-manual-common-v2')
    OR (SELECT nspowner::regrole::text FROM pg_namespace WHERE nspname='huetix_m0') IS DISTINCT FROM quote_ident(current_user)
 THEN RAISE EXCEPTION 'requires schema revision 22 and migration owner'; END IF;
END $$;
CREATE SCHEMA huetix_utxo;
REVOKE ALL ON SCHEMA huetix_utxo FROM PUBLIC;
CREATE TABLE huetix_utxo.identities (
 trade_id text PRIMARY KEY,
 project_id text NOT NULL,
 external_order_id text NOT NULL,
 method text NOT NULL CHECK(method IN ('existing','bitcoin.btc','litecoin.ltc')),
 UNIQUE(project_id,external_order_id),
 UNIQUE(trade_id,project_id,external_order_id,method)
);
INSERT INTO huetix_utxo.identities SELECT trade_id,project_id,external_order_id,'existing' FROM huetix_m0.orders;
CREATE FUNCTION huetix_utxo.claim_v1() RETURNS trigger LANGUAGE plpgsql
 SECURITY INVOKER SET search_path TO pg_catalog, pg_temp AS $claim$
BEGIN
 INSERT INTO huetix_utxo.identities VALUES (NEW.trade_id,NEW.project_id,NEW.external_order_id,'existing');
 RETURN NULL;
END
$claim$;
REVOKE ALL ON FUNCTION huetix_utxo.claim_v1() FROM PUBLIC;
CREATE TRIGGER utxo_identity_v1 AFTER INSERT ON huetix_m0.orders FOR EACH ROW EXECUTE FUNCTION huetix_utxo.claim_v1();

CREATE TABLE huetix_utxo.chains (
 method text PRIMARY KEY, network text NOT NULL UNIQUE, UNIQUE(method,network),
 CHECK ((method='bitcoin.btc' AND network IN ('bitcoin:main','bitcoin:regtest')) OR
        (method='litecoin.ltc' AND network IN ('litecoin:main','litecoin:regtest')))
);
-- Explicit operator selection per installation. No rows or issuance by default.
CREATE TABLE huetix_utxo.receivers (
 network text NOT NULL REFERENCES huetix_utxo.chains(network),
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 address text NOT NULL CHECK(address ~ '^[a-z0-9]{42,44}$'),
 script text NOT NULL CHECK(script ~ '^0014[0-9a-f]{40}$'),
 PRIMARY KEY(network,project_id), UNIQUE(network,script), UNIQUE(network,address),
 UNIQUE(network,project_id,address,script)
);
-- The runtime can only read this operator selection. New callback versions,
-- another address, a disabled project or an expired rate require fresh approval.
CREATE TABLE huetix_utxo.policy (
 network text NOT NULL, project_id text NOT NULL, address text NOT NULL, script text NOT NULL,
 callback_version bigint NOT NULL,
 minimum bigint NOT NULL CHECK(minimum>=294),
 maximum bigint NOT NULL CHECK(maximum BETWEEN minimum AND 8400000000000000),
 CHECK(network NOT LIKE 'bitcoin:%' OR maximum<=2100000000000000),
 depth integer NOT NULL CHECK(depth BETWEEN 2 AND 144),
 rate_usd numeric NOT NULL CHECK(rate_usd>0 AND rate_usd<=1000000000 AND scale(rate_usd)<=8),
 observed_at timestamptz NOT NULL, valid_until timestamptz NOT NULL,
 enabled boolean NOT NULL DEFAULT false,
 CHECK(valid_until > observed_at AND valid_until<=observed_at+interval '24 hours'),
 PRIMARY KEY(network,project_id),
 FOREIGN KEY(network,project_id,address,script) REFERENCES huetix_utxo.receivers(network,project_id,address,script),
 FOREIGN KEY(project_id,callback_version) REFERENCES huetix_m0.callback_versions(project_id,version)
);
-- A policy change and a new order must serialize on the same project row.
-- No UPDATE rights on rates or limits are granted to the web role.
CREATE FUNCTION huetix_utxo.lock_policy_project() RETURNS trigger LANGUAGE plpgsql
 SECURITY INVOKER SET search_path TO pg_catalog, pg_temp AS $$
BEGIN
 IF TG_OP='UPDATE' AND (NEW.network,NEW.project_id) IS DISTINCT FROM (OLD.network,OLD.project_id)
 THEN RAISE EXCEPTION 'cannot reassign receiving policy'; END IF;
 IF TG_OP='DELETE' THEN
  PERFORM 1 FROM huetix_m0.projects WHERE id=OLD.project_id FOR UPDATE;
  RETURN OLD;
 END IF;
 PERFORM 1 FROM huetix_m0.projects WHERE id=NEW.project_id FOR UPDATE;
 RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION huetix_utxo.lock_policy_project() FROM PUBLIC;
CREATE TRIGGER policy_project_v1 BEFORE INSERT OR UPDATE OR DELETE ON huetix_utxo.policy
 FOR EACH ROW EXECUTE FUNCTION huetix_utxo.lock_policy_project();
CREATE TABLE huetix_utxo.cursor (
 network text PRIMARY KEY REFERENCES huetix_utxo.chains(network),
 height bigint NOT NULL CHECK(height>=0), hash text NOT NULL CHECK(hash ~ '^[0-9a-f]{64}$'),
 checked_at timestamptz, incident boolean NOT NULL DEFAULT false
);
CREATE TABLE huetix_utxo.blocks (
 network text NOT NULL REFERENCES huetix_utxo.chains(network),
 height bigint NOT NULL CHECK(height>=0), hash text NOT NULL CHECK(hash ~ '^[0-9a-f]{64}$'),
 block_time timestamptz NOT NULL,
 PRIMARY KEY(network,height), UNIQUE(network,height,hash)
);
CREATE TABLE huetix_utxo.invoices (
 trade_id text PRIMARY KEY CHECK(trade_id ~ '^[a-zA-Z0-9]{18}$'),
 project_id text NOT NULL, external_order_id text NOT NULL,
 network text NOT NULL, method text NOT NULL,
 address text NOT NULL, script text NOT NULL, callback_version bigint NOT NULL,
 price_usd numeric NOT NULL CHECK(price_usd>0 AND price_usd<1e29 AND scale(price_usd)<=2),
 rate_usd numeric NOT NULL CHECK(rate_usd>0 AND rate_usd<=1000000000 AND scale(rate_usd)<=8),
 observed_at timestamptz NOT NULL,
 atoms bigint NOT NULL CHECK(atoms BETWEEN 294 AND 8400000000000000),
 CHECK(method<>'bitcoin.btc' OR atoms<=2100000000000000),
 base_atoms bigint NOT NULL CHECK(base_atoms>0 AND atoms BETWEEN base_atoms AND base_atoms+99),
 depth integer NOT NULL CHECK(depth BETWEEN 2 AND 144),
 after_height bigint NOT NULL CHECK(after_height>=0),
 last_eligible_height bigint GENERATED ALWAYS AS (after_height + CASE WHEN method='bitcoin.btc' THEN 6 ELSE 24 END) STORED,
 created_at timestamptz NOT NULL, expires_at timestamptz NOT NULL,
 CHECK (observed_at<=created_at AND expires_at=created_at+interval '1 hour'),
 UNIQUE(network,script,atoms), UNIQUE(trade_id,project_id), UNIQUE(trade_id,network,script,atoms),
 FOREIGN KEY(method,network) REFERENCES huetix_utxo.chains(method,network),
 FOREIGN KEY(network,project_id,address,script) REFERENCES huetix_utxo.receivers(network,project_id,address,script),
 FOREIGN KEY(project_id,callback_version) REFERENCES huetix_m0.callback_versions(project_id,version),
 FOREIGN KEY(trade_id,project_id,external_order_id,method)
  REFERENCES huetix_utxo.identities(trade_id,project_id,external_order_id,method)
);
CREATE INDEX invoice_history ON huetix_utxo.invoices(project_id,created_at DESC,trade_id DESC);
CREATE TABLE huetix_utxo.orphaned (
 trade_id text PRIMARY KEY REFERENCES huetix_utxo.invoices(trade_id)
);
CREATE TABLE huetix_utxo.observations (
 network text NOT NULL, txid text NOT NULL CHECK(txid ~ '^[0-9a-f]{64}$'),
 vout bigint NOT NULL CHECK(vout BETWEEN 0 AND 4294967295),
 height bigint NOT NULL, hash text NOT NULL, trade_id text NOT NULL,
 script text NOT NULL, atoms bigint NOT NULL, block_time timestamptz NOT NULL,
 PRIMARY KEY(network,txid,vout),
 UNIQUE(network,txid,vout,trade_id),
 FOREIGN KEY(network,height,hash) REFERENCES huetix_utxo.blocks(network,height,hash) ON DELETE CASCADE,
 FOREIGN KEY(trade_id,network,script,atoms) REFERENCES huetix_utxo.invoices(trade_id,network,script,atoms)
);
CREATE INDEX observed_trade ON huetix_utxo.observations(trade_id,height);
CREATE INDEX observed_height ON huetix_utxo.observations(network,height);
-- One immutable payment fact plus the original signed bytes. A finalized
-- observation cannot be cascaded away on a later branch change.
CREATE TABLE huetix_utxo.callback_outbox (
 event_id text PRIMARY KEY, network text NOT NULL, txid text NOT NULL, vout bigint NOT NULL,
 trade_id text NOT NULL UNIQUE, project_id text NOT NULL, destination text NOT NULL,
 key_ref text NOT NULL, key_version text NOT NULL, signed_body bytea NOT NULL,
 paid_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK(event_id=network||':'||txid||':'||vout::text AND octet_length(signed_body) BETWEEN 1 AND 4096),
 FOREIGN KEY(network,txid,vout,trade_id) REFERENCES huetix_utxo.observations(network,txid,vout,trade_id),
 FOREIGN KEY(trade_id,project_id) REFERENCES huetix_utxo.invoices(trade_id,project_id)
);
CREATE TABLE huetix_utxo.callback_delivery (
 event_id text PRIMARY KEY REFERENCES huetix_utxo.callback_outbox(event_id),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','sending','retry','delivered')),
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0),
 due_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 lease_token text, lease_until timestamptz,
 last_error text CHECK(last_error IN ('http_rejected','transport_error','destination_denied')),
 delivered_at timestamptz,
 CHECK ((state='sending')=(lease_token IS NOT NULL) AND (state='sending')=(lease_until IS NOT NULL)),
 CHECK ((state='delivered')=(delivered_at IS NOT NULL))
);
CREATE INDEX callback_due ON huetix_utxo.callback_delivery(due_at,event_id) WHERE state IN ('pending','retry');
DO $$
DECLARE actor name;
BEGIN
 SELECT runtime_role INTO STRICT actor FROM huetix_m0.schema_migrations WHERE version=22;
 IF actor=current_user OR EXISTS(SELECT FROM huetix_m0.schema_migrations WHERE runtime_role<>actor)
 THEN RAISE EXCEPTION 'wrong runtime'; END IF;
 EXECUTE format('GRANT USAGE ON SCHEMA huetix_utxo TO %I',actor);
 EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA huetix_utxo TO %I',actor);
 EXECUTE format('GRANT INSERT ON huetix_utxo.orphaned,huetix_utxo.identities,huetix_utxo.receivers,huetix_utxo.cursor,huetix_utxo.blocks,huetix_utxo.invoices,huetix_utxo.observations,huetix_utxo.callback_outbox,huetix_utxo.callback_delivery TO %I',actor);
 EXECUTE format('GRANT UPDATE(height,hash,checked_at,incident) ON huetix_utxo.cursor TO %I',actor);
 EXECUTE format('GRANT DELETE ON huetix_utxo.blocks TO %I',actor);
 EXECUTE format('GRANT UPDATE(state,attempts,due_at,lease_token,lease_until,last_error,delivered_at) ON huetix_utxo.callback_delivery TO %I',actor);
END $$;
COMMIT;
