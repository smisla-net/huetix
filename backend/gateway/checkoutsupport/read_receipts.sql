-- Optional, support-only extension to web storage v2. One immutable row per
-- visible incoming message. The reader is the opposite of message.author.
-- No text, visitor/operator identifiers or user-supplied times are stored.
CREATE TABLE huetix_checkout_support.read_receipt (
    project_id text COLLATE pg_catalog."C" NOT NULL,
    trade_id text COLLATE pg_catalog."C" NOT NULL,
    ticket_id text COLLATE pg_catalog."C" NOT NULL,
    seq pg_catalog.int4 NOT NULL CHECK (seq BETWEEN 1 AND 64),
    read_at pg_catalog.timestamptz NOT NULL,
    PRIMARY KEY (project_id,trade_id,ticket_id,seq),
    FOREIGN KEY (project_id,trade_id,ticket_id,seq)
        REFERENCES huetix_checkout_support.message(project_id,trade_id,ticket_id,seq)
        ON DELETE CASCADE
);
REVOKE ALL ON TABLE huetix_checkout_support.read_receipt FROM PUBLIC;
COMMENT ON TABLE huetix_checkout_support.read_receipt IS 'huetix-checkout-support-read-receipt-v1';
