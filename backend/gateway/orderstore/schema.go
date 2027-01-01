package orderstore

// SchemaSQL runs after projects, recipients and callback_versions are
// provisioned by the ordinary migration role.
const SchemaSQL = `
CREATE TABLE huetix_m0.orders (
    trade_id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES huetix_m0.projects(id),
    external_order_id text NOT NULL CHECK (octet_length(external_order_id) BETWEEN 1 AND 128),
    chain_id bigint NOT NULL CHECK (chain_id = 56),
    token_contract text NOT NULL CHECK (token_contract = '0x55d398326f99059ff775485246999027b3197955'),
    recipient text NOT NULL,
    payable_raw numeric NOT NULL CHECK (payable_raw > 0 AND payable_raw = trunc(payable_raw) AND
        payable_raw <= 115792089237316195423570985008687907853269984665640564039457584007913129639935),
    price_usd numeric NOT NULL CHECK (price_usd > 0),
    rate_usd_per_usdt numeric NOT NULL CHECK (rate_usd_per_usdt > 0),
    base_usdt numeric,
    adjustment_usdt numeric,
    payable_usdt numeric NOT NULL CHECK (payable_usdt * 1000000000000000000 = payable_raw),
    amount_policy text NOT NULL CHECK (amount_policy <> ''),
    quote_source_version text NOT NULL CHECK (quote_source_version <> ''),
    quote_observed_at timestamptz NOT NULL,
    payment_url text NOT NULL CHECK (payment_url <> ''),
    start_height bigint NOT NULL CHECK (start_height >= 0),
    callback_version bigint NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at),
    status text NOT NULL CHECK (status IN ('waiting', 'paid', 'expired', 'cancelled')),
    UNIQUE (project_id, external_order_id),
    FOREIGN KEY (project_id, recipient) REFERENCES huetix_m0.recipients(project_id, address),
    FOREIGN KEY (project_id, callback_version) REFERENCES huetix_m0.callback_versions(project_id, version),
    CHECK (amount_policy <> 'm0-usdt-cent-allocation-v1' OR (
        base_usdt IS NOT NULL AND adjustment_usdt IS NOT NULL
        AND base_usdt >= 0.01 AND base_usdt = trunc(base_usdt, 2)
        AND adjustment_usdt BETWEEN 0 AND 1 AND adjustment_usdt = trunc(adjustment_usdt, 2)
        AND payable_usdt = base_usdt + adjustment_usdt
        AND created_at = date_trunc('second', created_at)
        AND expires_at = created_at + interval '1200 seconds'
    ))
);
CREATE INDEX m0_orders_recipient_amount_window
    ON huetix_m0.orders (chain_id, token_contract, recipient, payable_raw, created_at, expires_at);

CREATE TABLE huetix_m0.amount_reservations (
    chain_id bigint NOT NULL,
    token_contract text NOT NULL,
    recipient text NOT NULL,
    payable_raw numeric NOT NULL,
    trade_id text NOT NULL UNIQUE REFERENCES huetix_m0.orders(trade_id),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (chain_id, token_contract, recipient, payable_raw)
);
`
