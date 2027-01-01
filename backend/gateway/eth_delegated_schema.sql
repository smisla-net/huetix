-- Schema 17: inactive, independent EIP-7702 native evidence lane.
-- No historic order is tagged, and no applied migration is edited.
CREATE TABLE huetix_m0.eth_delegated_enrollment (
 enrollment_id text PRIMARY KEY CHECK (enrollment_id ~ '^[a-zA-Z0-9_-]{1,96}$'),
 project_id text NOT NULL,
 recipient_hex text NOT NULL,
 pinned_code text NOT NULL CHECK (pinned_code ~ '^0xef0100[0-9a-f]{40}$' AND pinned_code<>'0xef0100'||repeat('0',40)),
 profile text NOT NULL DEFAULT 'ethereum-mainnet-native-7702-net-v1' CHECK (profile='ethereum-mainnet-native-7702-net-v1'),
 UNIQUE(enrollment_id,project_id,recipient_hex),
 FOREIGN KEY(project_id,recipient_hex) REFERENCES huetix_m0.eth_recipients(project_id,recipient_hex)
);
CREATE TABLE huetix_m0.eth_delegated_watch (
 enrollment_id text PRIMARY KEY REFERENCES huetix_m0.eth_delegated_enrollment,
 start_height bigint NOT NULL CHECK(start_height>0),
 cursor_height bigint NOT NULL CHECK(cursor_height>=start_height),
 cursor_hash text NOT NULL CHECK (cursor_hash ~ '^0x[0-9a-f]{64}$' AND cursor_hash<>'0x'||repeat('0',64)),
 cursor_time bigint NOT NULL CHECK(cursor_time>0),
 attempted_at timestamptz, checked_at timestamptz,
 held boolean NOT NULL DEFAULT false
);
CREATE FUNCTION huetix_m0.guard_eth_delegated_watch() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF NEW.start_height<>OLD.start_height OR NEW.cursor_height<OLD.cursor_height
    OR (NEW.cursor_height=OLD.cursor_height AND (NEW.cursor_hash,NEW.cursor_time)<>(OLD.cursor_hash,OLD.cursor_time))
    OR (NEW.cursor_height>OLD.cursor_height AND NEW.cursor_time<=OLD.cursor_time) THEN
  RAISE EXCEPTION 'delegated discovery anchor regression' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $f$;
CREATE TRIGGER guard_eth_delegated_watch BEFORE UPDATE ON huetix_m0.eth_delegated_watch
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.guard_eth_delegated_watch();

ALTER TABLE huetix_m0.orders
 ADD COLUMN eth_delegated_enrollment_id text,
 ADD CHECK (eth_delegated_enrollment_id IS NULL OR method='ethereum.eth'),
 ADD UNIQUE(trade_id,project_id,method,eth_recipient_hex,payable_raw,eth_delegated_enrollment_id),
 ADD FOREIGN KEY(eth_delegated_enrollment_id,project_id,eth_recipient_hex)
   REFERENCES huetix_m0.eth_delegated_enrollment(enrollment_id,project_id,recipient_hex);
-- An unmarked order keeps the original method/address watch requirement.
-- The nullable FK component is generated, never supplied by a writer; only
-- marked native orders bypass it, and those require an exact sidecar whose
-- enrollment has a dedicated discovery watch.
ALTER TABLE huetix_m0.orders
 DROP CONSTRAINT orders_method_eth_recipient_hex_fkey,
 ADD COLUMN eth_legacy_watch_method text GENERATED ALWAYS AS
   (CASE WHEN eth_delegated_enrollment_id IS NULL AND eth_recipient_hex IS NOT NULL THEN method END) STORED,
 ADD CONSTRAINT eth_order_legacy_watch_fk FOREIGN KEY(eth_legacy_watch_method,eth_recipient_hex)
   REFERENCES huetix_m0.eth_scan_watch(method,recipient_hex);
CREATE TABLE huetix_m0.eth_delegated_order (
 trade_id text PRIMARY KEY,
 project_id text NOT NULL, recipient_hex text NOT NULL, raw numeric NOT NULL,
 enrollment_id text NOT NULL REFERENCES huetix_m0.eth_delegated_watch,
 method text GENERATED ALWAYS AS ('ethereum.eth'::text) STORED,
 UNIQUE(trade_id,project_id,recipient_hex,raw,enrollment_id),
 UNIQUE(enrollment_id,trade_id),
 FOREIGN KEY(trade_id,project_id,method,recipient_hex,raw,enrollment_id)
  REFERENCES huetix_m0.orders(trade_id,project_id,method,eth_recipient_hex,payable_raw,eth_delegated_enrollment_id)
);
CREATE INDEX eth_delegated_order_watch ON huetix_m0.eth_delegated_order (enrollment_id,raw,trade_id);
ALTER TABLE huetix_m0.orders ADD CONSTRAINT eth_delegated_order_fk FOREIGN KEY(eth_delegated_enrollment_id,trade_id)
 REFERENCES huetix_m0.eth_delegated_order(enrollment_id,trade_id) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE huetix_m0.eth_delegated_fact (
 tx_id text PRIMARY KEY CHECK (tx_id ~ '^0x[0-9a-f]{64}$' AND tx_id<>'0x'||repeat('0',64)),
 enrollment_id text NOT NULL,
 trade_id text NOT NULL, project_id text NOT NULL,
 sender text NOT NULL CHECK(sender ~ '^0x[0-9a-f]{40}$' AND sender<>'0x'||repeat('0',40)),
 recipient_hex text NOT NULL CHECK(recipient_hex<>sender),
 raw numeric NOT NULL CHECK(raw>0 AND raw=trunc(raw) AND raw<=115792089237316195423570985008687907853269984665640564039457584007913129639935),
 block_number bigint NOT NULL CHECK(block_number>0), block_time bigint NOT NULL CHECK(block_time>0),
 block_hash text NOT NULL CHECK(block_hash ~ '^0x[0-9a-f]{64}$' AND block_hash<>'0x'||repeat('0',64)),
 tx_index bigint NOT NULL CHECK(tx_index>=0),
 tx_type bigint NOT NULL CHECK(tx_type BETWEEN 0 AND 2), gas_limit bigint NOT NULL CHECK(gas_limit BETWEEN 21000 AND 100000),
 finalized_height bigint NOT NULL CHECK(finalized_height>=block_number),
 finalized_hash text NOT NULL CHECK(finalized_hash ~ '^0x[0-9a-f]{64}$' AND finalized_hash<>'0x'||repeat('0',64)),
 finalized_time bigint NOT NULL CHECK(finalized_time>=block_time),
 CHECK ((finalized_height=block_number AND (finalized_hash,finalized_time)=(block_hash,block_time))
     OR (finalized_height>block_number AND finalized_time>block_time)),
 UNIQUE(tx_id,trade_id,project_id,recipient_hex,raw),
 FOREIGN KEY(trade_id,project_id,recipient_hex,raw,enrollment_id)
  REFERENCES huetix_m0.eth_delegated_order(trade_id,project_id,recipient_hex,raw,enrollment_id)
);
CREATE INDEX eth_delegated_fact_order ON huetix_m0.eth_delegated_fact (trade_id,block_number,tx_index);
CREATE FUNCTION huetix_m0.guard_eth_delegated_fact() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM huetix_m0.orders o JOIN huetix_m0.eth_delegated_watch w
     ON w.enrollment_id=o.eth_delegated_enrollment_id
     WHERE (o.trade_id,o.project_id,o.eth_delegated_enrollment_id)=(NEW.trade_id,NEW.project_id,NEW.enrollment_id)
     AND NEW.block_number>greatest(o.eth_start_height,w.start_height)
     AND extract(epoch FROM o.created_at)<=NEW.block_time AND NEW.block_time<extract(epoch FROM o.expires_at)) THEN
  RAISE EXCEPTION 'delegated candidate outside immutable inclusion terms' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $f$;
CREATE TRIGGER guard_eth_delegated_fact BEFORE INSERT ON huetix_m0.eth_delegated_fact
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.guard_eth_delegated_fact();

CREATE TABLE huetix_m0.eth_delegated_job (
 tx_id text PRIMARY KEY REFERENCES huetix_m0.eth_delegated_fact,
 state text NOT NULL DEFAULT 'due' CHECK(state IN ('due','leased','positive','negative')),
 due_at timestamptz NOT NULL DEFAULT clock_timestamp() CHECK(isfinite(due_at)),
 attempts bigint NOT NULL DEFAULT 0 CHECK(attempts>=0),
 lease_epoch bigint NOT NULL DEFAULT 0 CHECK(lease_epoch=attempts),
 lease_until timestamptz CHECK(isfinite(lease_until)),
 last_error text NOT NULL DEFAULT '' CHECK(last_error ~ '^[a-z0-9_]{0,64}$'),
 CHECK ((state='leased')=(lease_until IS NOT NULL)),
 CHECK (state<>'negative' OR last_error IN ('reverted','outside_profile','fee_recipient')),
 CHECK (state<>'positive' OR last_error='')
);
ALTER TABLE huetix_m0.eth_delegated_fact ADD FOREIGN KEY(tx_id)
 REFERENCES huetix_m0.eth_delegated_job(tx_id) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX eth_delegated_job_due ON huetix_m0.eth_delegated_job (due_at,tx_id) WHERE state='due';
CREATE INDEX eth_delegated_job_reclaim ON huetix_m0.eth_delegated_job (lease_until,tx_id) WHERE state='leased';
CREATE FUNCTION huetix_m0.guard_eth_delegated_job() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.state='due' AND NEW.lease_epoch=0 THEN RETURN NEW; END IF;
 ELSIF TG_OP='UPDATE' AND NEW.tx_id=OLD.tx_id THEN
  IF ((OLD.state='due' AND OLD.due_at<=clock_timestamp())
      OR (OLD.state='leased' AND OLD.lease_until<=clock_timestamp()))
     AND NEW.state='leased' AND NEW.lease_epoch=OLD.lease_epoch+1 AND NEW.lease_until>clock_timestamp() THEN
   RETURN NEW;
  END IF;
  IF OLD.state='leased' AND OLD.lease_until>clock_timestamp()
     AND NEW.state IN ('due','positive','negative') AND NEW.lease_epoch=OLD.lease_epoch THEN
   RETURN NEW;
  END IF;
 END IF;
 RAISE EXCEPTION 'invalid delegated proof lease transition' USING ERRCODE='23514';
END $f$;
CREATE TRIGGER guard_eth_delegated_job BEFORE INSERT OR UPDATE OR DELETE ON huetix_m0.eth_delegated_job
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.guard_eth_delegated_job();

CREATE TABLE huetix_m0.eth_delegated_positive (
 tx_id text PRIMARY KEY REFERENCES huetix_m0.eth_delegated_job,
 trade_id text NOT NULL, project_id text NOT NULL, recipient_hex text NOT NULL, raw numeric NOT NULL,
 pinned_code text NOT NULL,
 pre_wei numeric NOT NULL CHECK(pre_wei>=0 AND pre_wei=trunc(pre_wei)),
 post_wei numeric NOT NULL CHECK(post_wei=trunc(post_wei) AND post_wei<=115792089237316195423570985008687907853269984665640564039457584007913129639935),
 gas_used bigint NOT NULL CHECK(gas_used>=21000),
 source_generation text NOT NULL CHECK(source_generation ~ '^[a-zA-Z0-9_-]{1,128}$'),
 proved_at timestamptz NOT NULL DEFAULT clock_timestamp() CHECK(isfinite(proved_at)),
 CHECK (post_wei>pre_wei AND post_wei-pre_wei=raw),
 UNIQUE(tx_id,trade_id,project_id),
 FOREIGN KEY(tx_id,trade_id,project_id,recipient_hex,raw)
  REFERENCES huetix_m0.eth_delegated_fact(tx_id,trade_id,project_id,recipient_hex,raw)
);
CREATE FUNCTION huetix_m0.guard_eth_delegated_positive() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_fact f JOIN huetix_m0.eth_delegated_enrollment e USING(enrollment_id)
   WHERE f.tx_id=NEW.tx_id AND e.pinned_code=NEW.pinned_code AND NEW.gas_used<=f.gas_limit) THEN
   RAISE EXCEPTION 'delegated proof code or gas mismatch' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $f$;
CREATE TRIGGER guard_eth_delegated_positive BEFORE INSERT ON huetix_m0.eth_delegated_positive
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.guard_eth_delegated_positive();
CREATE FUNCTION huetix_m0.check_eth_delegated_job_proof() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_job j WHERE j.tx_id=NEW.tx_id AND
   ((j.state='positive')=EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_positive p WHERE p.tx_id=j.tx_id))) THEN
  RAISE EXCEPTION 'delegated job and immutable positive proof disagree' USING ERRCODE='23514';
 END IF;
 RETURN NULL;
END $f$;
CREATE CONSTRAINT TRIGGER check_eth_delegated_job_proof AFTER INSERT OR UPDATE ON huetix_m0.eth_delegated_job
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION huetix_m0.check_eth_delegated_job_proof();
CREATE CONSTRAINT TRIGGER check_eth_delegated_proof_job AFTER INSERT ON huetix_m0.eth_delegated_positive
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION huetix_m0.check_eth_delegated_job_proof();

ALTER TABLE huetix_m0.payment_effects ADD COLUMN eth_delegated_tx_id text UNIQUE,
 ADD FOREIGN KEY(eth_delegated_tx_id,trade_id,project_id) REFERENCES huetix_m0.eth_delegated_positive(tx_id,trade_id,project_id),
 ALTER COLUMN eth_typed SET EXPRESSION AS (eth_tx_id IS NOT NULL OR eth_native_tx_id IS NOT NULL OR eth_delegated_tx_id IS NOT NULL);
DO $delegated$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO STRICT old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.payment_effects'::regclass AND conname='m0_effect_rail_shape_eth_native' AND contype='c' AND convalidated;
 ALTER TABLE huetix_m0.payment_effects DROP CONSTRAINT m0_effect_rail_shape_eth_native;
 EXECUTE format('ALTER TABLE huetix_m0.payment_effects ADD CONSTRAINT m0_effect_rail_shape_eth_delegated CHECK (
   (eth_delegated_tx_id IS NULL AND (%s))
   OR (eth_delegated_tx_id IS NOT NULL
    AND chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
    AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL
    AND bnb_tx_hash IS NULL AND bnb_recipient IS NULL AND bnb_raw_wei IS NULL
    AND tron_network IS NULL AND tron_tx_id IS NULL AND tron_method IS NULL AND tron_event_kind IS NULL
    AND tron_event_index IS NULL AND tron_recipient_hex IS NULL AND tron_raw IS NULL
    AND eth_tx_id IS NULL AND eth_network IS NULL AND eth_event_kind IS NULL AND eth_event_index IS NULL
    AND eth_method IS NULL AND eth_recipient_hex IS NULL AND eth_raw IS NULL
    AND eth_native_tx_id IS NULL AND eth_native_recipient IS NULL AND eth_native_raw IS NULL
    AND event_id=%L||eth_delegated_tx_id||%L)
 )',old_check,'ethereum-mainnet:',':native_transfer');
END $delegated$;
CREATE FUNCTION huetix_m0.guard_eth_delegated_effect() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF NEW.eth_delegated_tx_id IS NULL AND EXISTS
  (SELECT 1 FROM huetix_m0.orders o WHERE (o.trade_id,o.project_id)=(NEW.trade_id,NEW.project_id) AND o.eth_delegated_enrollment_id IS NOT NULL) THEN
  RAISE EXCEPTION 'ordinary effect cannot settle delegated ETH order' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $f$;
CREATE TRIGGER guard_eth_delegated_effect BEFORE INSERT ON huetix_m0.payment_effects
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.guard_eth_delegated_effect();

CREATE TABLE huetix_m0.eth_delegated_disposition (
 tx_id text PRIMARY KEY, project_id text NOT NULL, trade_id text NOT NULL,
 disposition text NOT NULL CHECK(disposition IN ('booked','already_paid','cancelled')),
 paid_event_id text UNIQUE,
 FOREIGN KEY(tx_id,trade_id,project_id) REFERENCES huetix_m0.eth_delegated_positive(tx_id,trade_id,project_id),
 FOREIGN KEY(paid_event_id,project_id,trade_id) REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
 CHECK ((disposition='booked' AND paid_event_id IS NOT NULL AND paid_event_id='ethereum-mainnet:'||tx_id||':native_transfer')
     OR (disposition<>'booked' AND paid_event_id IS NULL))
);

CREATE TRIGGER protect_eth_delegated_enrollment BEFORE UPDATE OR DELETE ON huetix_m0.eth_delegated_enrollment
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
CREATE TRIGGER protect_eth_delegated_order BEFORE UPDATE OR DELETE ON huetix_m0.eth_delegated_order
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
CREATE TRIGGER protect_eth_delegated_fact BEFORE UPDATE OR DELETE ON huetix_m0.eth_delegated_fact
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
CREATE TRIGGER protect_eth_delegated_positive BEFORE UPDATE OR DELETE ON huetix_m0.eth_delegated_positive
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
CREATE TRIGGER protect_eth_delegated_disposition BEFORE UPDATE OR DELETE ON huetix_m0.eth_delegated_disposition
 FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
