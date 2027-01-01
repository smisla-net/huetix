CREATE SCHEMA huetix_notify;
REVOKE ALL ON SCHEMA huetix_notify FROM PUBLIC;

CREATE TABLE huetix_notify.capture_version (
    singleton boolean PRIMARY KEY CHECK (singleton),
    checksum text NOT NULL, runtime_role name NOT NULL
);

-- Projection of the current verified settings, updated by the settings store in
-- the SAME transaction as its revision. No recipient addresses, credentials,
-- authority over payments, foreign keys into payment history or default route.
CREATE TABLE huetix_notify.project_bindings (
    project_id text NOT NULL,
    event_kind text NOT NULL CHECK (event_kind IN ('invoice.created','payment.confirmed')),
    slot smallint NOT NULL CHECK (slot BETWEEN 1 AND 16),
    destination_id text NOT NULL CHECK (destination_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (project_id,event_kind,slot),
    UNIQUE (project_id,event_kind,destination_id)
);

CREATE TABLE huetix_notify.project_intents (
    project_id text NOT NULL, event_ref text NOT NULL CHECK (event_ref ~ '^EV-[0-9a-f]{32}$'),
    destination_id text NOT NULL, revision bigint NOT NULL CHECK (revision > 0),
    event_kind text NOT NULL CHECK (event_kind IN ('invoice.created','payment.confirmed')),
    order_ref text NOT NULL CHECK (order_ref ~ '^HX-[0-9a-f]{32}$'),
    method text NOT NULL, amount_raw numeric NOT NULL CHECK (amount_raw > 0 AND amount_raw = trunc(amount_raw)),
    occurred_at timestamptz NOT NULL,
    PRIMARY KEY (project_id,event_ref,destination_id)
);
CREATE INDEX capture_intents_time ON huetix_notify.project_intents (occurred_at,project_id,event_ref,destination_id);

-- Trigger-only, frame the inputs with JSON array boundaries before hashing. Neither
-- trade_id (checkout handle) nor external order ID is exposed to consumers.
CREATE FUNCTION huetix_notify.capture_source() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $fn$
DECLARE
    kind text; p text; trade text; m text; policy text; raw numeric;
    at_time timestamptz; old_timeout text;
BEGIN
    -- Gate on actual trigger source, not a caller-supplied argument.
    IF TG_TABLE_SCHEMA <> 'huetix_m0' OR TG_OP <> 'INSERT' THEN RETURN NULL; END IF;
    IF TG_TABLE_NAME='orders' THEN
        IF NEW.status <> 'waiting' THEN RETURN NULL; END IF;
        kind := 'invoice.created';
    ELSIF TG_TABLE_NAME='payment_effects' THEN
        kind := 'payment.confirmed';
    ELSE
        RETURN NULL;
    END IF;
    p := NEW.project_id;
    trade := NEW.trade_id;
    -- An ordinary projection error affects notification coverage, not settlement.
    -- Statement cancellation, backend shutdown, etc. still belong to the outer
    -- financial transaction and must not be swallowed.
    BEGIN
        old_timeout := current_setting('lock_timeout');
        IF old_timeout::interval = interval '0' OR old_timeout::interval > interval '25 ms' THEN
            PERFORM set_config('lock_timeout','25ms',true);
        END IF;
        LOCK TABLE huetix_notify.project_bindings IN ACCESS SHARE MODE NOWAIT;
        IF EXISTS (SELECT 1 FROM huetix_notify.project_bindings WHERE project_id=p AND event_kind=kind) THEN
            IF kind='invoice.created' THEN
                m:=NEW.method; policy:=NEW.amount_policy; raw:=NEW.payable_raw; at_time:=NEW.created_at;
            ELSE
                SELECT o.method,o.amount_policy,o.payable_raw,clock_timestamp() INTO m,policy,raw,at_time
                FROM huetix_m0.orders o JOIN huetix_m0.callback_outbox cb
                  ON (cb.project_id,cb.trade_id)=(o.project_id,o.trade_id)
                WHERE o.trade_id=trade AND o.project_id=p AND o.status='paid' AND cb.event_id=NEW.event_id;
            END IF;
            IF (m,policy) IN (
                ('usdt.bep20','m0-usdt-cent-allocation-v1'),
                ('usdc.bep20','m0-usdc-cent-allocation-v1'),
                ('bsc.bnb','bsc-bnb-rounded-up-reserve-v1'),
                ('ton.gram','ton-invoice-exact-v1'), ('usdt.ton','ton-invoice-exact-v1'),
                ('tron.trx','tron-asset-cent-allocation-v1'), ('usdt.trc20','tron-asset-cent-allocation-v1'),
                ('usdt.erc20','ethereum-token-cent-allocation-v1'), ('usdc.erc20','ethereum-token-cent-allocation-v1'),
                ('ethereum.eth','ethereum-native-micro-allocation-v1')
            ) OR (kind='payment.confirmed' AND m='usdt.bep20' AND policy='legacy-half-up18') THEN
                LOCK TABLE huetix_notify.project_intents IN ROW EXCLUSIVE MODE NOWAIT;
                INSERT INTO huetix_notify.project_intents
                    (project_id,event_ref,destination_id,revision,event_kind,order_ref,method,amount_raw,occurred_at)
                SELECT p,'EV-'||left(encode(sha256(convert_to(json_build_array('huetix.event.v1',p,trade,kind)::text,'UTF8')),'hex'),32),
                    b.destination_id,b.revision,kind,
                    'HX-'||left(encode(sha256(convert_to(json_build_array('huetix.order.v1',p,trade)::text,'UTF8')),'hex'),32),
                    m,trunc(raw),at_time
                FROM huetix_notify.project_bindings b WHERE b.project_id=p AND b.event_kind=kind;
            END IF;
        END IF;
        PERFORM set_config('lock_timeout',old_timeout,true);
    EXCEPTION WHEN OTHERS THEN
        -- The savepoint reverts partial fan-out and the local timeout. No token,
        -- checkout reference, tenant data, exception text or raw payload in the message.
        RAISE LOG 'huetix_project_notification_capture_missed kind=% state=%', kind, SQLSTATE;
    END;
    RETURN NULL;
END;
$fn$;
REVOKE ALL ON FUNCTION huetix_notify.capture_source() FROM PUBLIC;
