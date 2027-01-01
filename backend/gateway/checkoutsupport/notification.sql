-- Additive only. In an existing web-only database run this as the support
-- schema owner in the same transaction as the restricted runtime GRANT.
-- The route fingerprint is opaque. No bot credentials or message bodies.
CREATE TABLE huetix_checkout_support.notification (
    ticket_id text COLLATE pg_catalog."C" NOT NULL
        REFERENCES huetix_checkout_support.ticket(ticket_id) ON DELETE CASCADE,
    seq int4 NOT NULL CHECK (seq BETWEEN 1 AND 64),
    route_key bytea NOT NULL CHECK (pg_catalog.octet_length(route_key)=32),
    state text NOT NULL CHECK (state IN ('sending','editing','sent','answered','retry','failed','unknown')),
    message_id bigint NOT NULL DEFAULT 0 CHECK (message_id >= 0),
    attempt int4 NOT NULL CHECK (attempt BETWEEN 1 AND 5),
    next_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    PRIMARY KEY (ticket_id,seq,route_key),
    CHECK (state NOT IN ('sent','answered','editing') OR message_id > 0),
    CHECK (state <> 'sending' OR message_id = 0)
);
REVOKE ALL ON TABLE huetix_checkout_support.notification FROM PUBLIC;
