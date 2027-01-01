-- Run once, in the merchant's private database, one per Huetix installation.
BEGIN;
CREATE TABLE store_orders (
    project text NOT NULL,
    shop_order text NOT NULL,
    origin text NOT NULL,
    endpoint text NOT NULL,
    ref text NOT NULL UNIQUE,
    fiat text NOT NULL,
    money text NOT NULL,
    trade text,
    version text,
    saved bytea,
    PRIMARY KEY (project, shop_order),
    UNIQUE (project, trade),
    UNIQUE (project, trade, ref, version, fiat),
    CHECK ((trade IS NULL) = (saved IS NULL) AND (trade IS NULL) = (version IS NULL))
);

-- This immutable entry IS the merchant credit. No separate balance write.
CREATE TABLE store_credits (
    project text NOT NULL,
    trade text NOT NULL,
    ref text NOT NULL UNIQUE,
    version text NOT NULL,
    fiat text NOT NULL,
    minor text NOT NULL CHECK (minor ~ '^[1-9][0-9]*$'),
    event text NOT NULL UNIQUE,
    wire_sha256 text NOT NULL,
    credited_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project, trade),
    FOREIGN KEY (project, trade, ref, version, fiat)
        REFERENCES store_orders (project, trade, ref, version, fiat)
);
COMMIT;
