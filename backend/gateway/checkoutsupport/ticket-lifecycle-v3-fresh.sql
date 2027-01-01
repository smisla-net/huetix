-- Appended only to fresh support storage inside the native installer's same
-- transaction. The base schema and the final v3 marker are never visible as
-- two stages. Not an in-place migration or standalone operator script.
DO $fresh$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_namespace n
         WHERE n.nspname='huetix_checkout_support'
           AND n.nspowner=current_user::pg_catalog.regrole
           AND pg_catalog.obj_description(n.oid,'pg_namespace')='huetix-checkout-support-storage-v2')
       OR EXISTS (SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
                    WHERE n.nspname='huetix_checkout_support' AND c.relname IN ('ticket_lifecycle','read_receipt'))
       OR EXISTS (SELECT FROM huetix_checkout_support.project_web_policy)
       OR EXISTS (SELECT FROM huetix_checkout_support.ticket)
       OR EXISTS (SELECT FROM huetix_checkout_support.message) THEN
        RAISE EXCEPTION 'expected newly created, empty support schema';
    END IF;
END;
$fresh$;

-- No defaults exist even during install: the tables have just been created.
ALTER TABLE huetix_checkout_support.ticket
    ADD COLUMN lifecycle_profile pg_catalog.int4 NOT NULL CHECK (lifecycle_profile=3);
ALTER TABLE huetix_checkout_support.message
    ADD COLUMN lifecycle_revision pg_catalog.int4 NOT NULL
      CHECK (lifecycle_revision BETWEEN 0 AND 2147483646 AND lifecycle_revision%2=0);

-- Revision zero (no event) is open; odd is closed and even is reopened.
-- last_seq binds the action to an existing message; events carry no text,
-- credential, delivery, staff identity, receipt, or payment state.
CREATE TABLE huetix_checkout_support.ticket_lifecycle (
    project_id text COLLATE pg_catalog."C" NOT NULL,
    trade_id text COLLATE pg_catalog."C" NOT NULL,
    ticket_id text COLLATE pg_catalog."C" NOT NULL,
    revision pg_catalog.int4 NOT NULL CHECK (revision BETWEEN 1 AND 2147483646),
    last_seq pg_catalog.int4 NOT NULL CHECK (last_seq BETWEEN 1 AND 63),
    PRIMARY KEY (project_id,trade_id,ticket_id,revision),
    FOREIGN KEY (project_id,trade_id,ticket_id,last_seq)
       REFERENCES huetix_checkout_support.message(project_id,trade_id,ticket_id,seq) ON DELETE CASCADE
);
COMMENT ON TABLE huetix_checkout_support.ticket_lifecycle IS 'huetix-ticket-lifecycle-v1';
REVOKE ALL ON TABLE huetix_checkout_support.ticket_lifecycle FROM PUBLIC;

COMMENT ON SCHEMA huetix_checkout_support IS 'huetix-checkout-support-storage-v3';
