-- Inactive, separate checkout-support authority. Do not register these
-- objects in the financial migration ledger yet. A separate schema owner
-- installs this exact definition and grants a dedicated support runtime.
CREATE SCHEMA huetix_checkout_support;
REVOKE ALL ON SCHEMA huetix_checkout_support FROM PUBLIC;
COMMENT ON SCHEMA huetix_checkout_support IS 'huetix-checkout-support-storage-v2';

-- Missing row is OFF. Only the separately trusted support owner publishes a
-- revision. A transition retires every prior ticket for that project.
CREATE TABLE huetix_checkout_support.project_web_policy (
    project_id text COLLATE pg_catalog."C" PRIMARY KEY CHECK (project_id ~ '^prj_[0-9a-f]{32}$'),
    epoch pg_catalog.int8 NOT NULL CHECK (epoch>0),
    enabled pg_catalog.bool NOT NULL DEFAULT false
);

CREATE FUNCTION huetix_checkout_support.web_policy_epoch_fence_v1() RETURNS pg_catalog.trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,pg_temp AS $support_web_epoch$
BEGIN
    IF TG_OP='DELETE' THEN
        RAISE EXCEPTION USING ERRCODE='23514',MESSAGE='support web policy cannot be removed';
    END IF;
    IF TG_OP='INSERT' THEN
        IF NEW.epoch<>1 THEN
            RAISE EXCEPTION USING ERRCODE='23514',MESSAGE='invalid support web epoch';
        END IF;
    ELSIF NEW.project_id IS DISTINCT FROM OLD.project_id OR NEW.epoch<=OLD.epoch THEN
        RAISE EXCEPTION USING ERRCODE='23514',MESSAGE='invalid support web epoch';
    END IF;
    PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended(
        'huetix-support-web-policy-v1:'||NEW.project_id,5177219826130906401::pg_catalog.int8));
    RETURN NEW;
END;
$support_web_epoch$;
CREATE TRIGGER support_web_policy_epoch_fence BEFORE INSERT OR UPDATE OR DELETE
ON huetix_checkout_support.project_web_policy FOR EACH ROW
EXECUTE FUNCTION huetix_checkout_support.web_policy_epoch_fence_v1();
REVOKE ALL ON FUNCTION huetix_checkout_support.web_policy_epoch_fence_v1() FROM PUBLIC;

CREATE TABLE huetix_checkout_support.ticket (
    project_id text COLLATE pg_catalog."C" NOT NULL,
    trade_id text COLLATE pg_catalog."C" NOT NULL,
    ticket_id text COLLATE pg_catalog."C" NOT NULL,
    guest_digest bytea NOT NULL,
    web_epoch pg_catalog.int8 NOT NULL CHECK (web_epoch>0),
    opened_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (project_id,trade_id,ticket_id),
    UNIQUE (ticket_id),
    CHECK (project_id ~ '^prj_[0-9a-f]{32}$'),
    CHECK (trade_id ~ '^[A-Za-z0-9]{18}$'),
    CHECK (ticket_id ~ '^[A-Za-z0-9_-]{22}$'),
    CHECK (pg_catalog.octet_length(guest_digest)=32),
    CHECK (expires_at=opened_at+interval '604800 seconds')
);

CREATE INDEX support_ticket_open_by_checkout
    ON huetix_checkout_support.ticket(project_id,trade_id,expires_at);

CREATE INDEX support_ticket_retention
    ON huetix_checkout_support.ticket(expires_at,project_id,trade_id,ticket_id);

CREATE TABLE huetix_checkout_support.message (
    project_id text COLLATE pg_catalog."C" NOT NULL,
    trade_id text COLLATE pg_catalog."C" NOT NULL,
    ticket_id text COLLATE pg_catalog."C" NOT NULL,
    seq int4 NOT NULL CHECK (seq BETWEEN 1 AND 64),
    author text COLLATE pg_catalog."C" NOT NULL CHECK (author IN ('buyer','support')),
    request_key text COLLATE pg_catalog."C" NOT NULL CHECK (request_key ~ '^[A-Za-z0-9_-]{22}$'),
    body text NOT NULL CHECK (pg_catalog.octet_length(body) BETWEEN 1 AND 2000),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (project_id,trade_id,ticket_id,seq),
    UNIQUE (project_id,trade_id,ticket_id,author,request_key),
    FOREIGN KEY (project_id,trade_id,ticket_id)
       REFERENCES huetix_checkout_support.ticket(project_id,trade_id,ticket_id) ON DELETE CASCADE
);

REVOKE ALL ON TABLE huetix_checkout_support.project_web_policy,huetix_checkout_support.ticket,huetix_checkout_support.message FROM PUBLIC;
