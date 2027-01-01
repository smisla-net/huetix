package bnbstore

import "github.com/smisla-net/huetix/backend/gateway/database"

// Migration adds native BNB observation storage. The gateway selects it
// before the BNB settlement and issuance migrations.
func Migration() database.Step {
	return database.Step{Name: "bsc-native-bnb-observation", DDL: schemaSQL, Grants: grantsSQL}
}

const schemaSQL = `
CREATE TABLE huetix_m0.bnb_scan_state (
    singleton boolean PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    initial_height bigint NOT NULL CHECK (initial_height > 0),
    initial_hash text NOT NULL CHECK (initial_hash ~ '^0x[0-9a-f]{64}$'),
    initial_time bigint NOT NULL CHECK (initial_time > 0),
    height bigint NOT NULL CHECK (height >= initial_height),
    block_hash text NOT NULL CHECK (block_hash ~ '^0x[0-9a-f]{64}$'),
    block_time bigint NOT NULL CHECK (block_time >= initial_time),
    watch_generation bigint NOT NULL DEFAULT 0 CHECK (watch_generation BETWEEN 0 AND 128),
    last_generation bigint,
    last_digest bytea,
    held_hash text CHECK (held_hash IS NULL OR (held_hash ~ '^0x[0-9a-f]{64}$' AND held_hash <> block_hash)),
    probe_ticket text CHECK (probe_ticket ~ '^[0-9a-f]{32}$'),
    probe_checking boolean NOT NULL DEFAULT FALSE,
    hold_scoped boolean NOT NULL DEFAULT FALSE,
    accepted_height bigint,
    accepted_hash text,
    accepted_time bigint,
    CHECK (
      (accepted_height IS NULL AND accepted_hash IS NULL AND accepted_time IS NULL)
      OR (accepted_height IS NOT NULL AND accepted_height>0 AND accepted_hash IS NOT NULL
          AND accepted_hash~'^0x[0-9a-f]{64}$' AND accepted_time IS NOT NULL AND accepted_time>0
          AND probe_ticket IS NOT NULL AND NOT probe_checking AND held_hash IS NULL)
    ),
    CHECK (NOT probe_checking OR (probe_ticket IS NOT NULL AND held_hash IS NULL)),
    CHECK (NOT hold_scoped OR held_hash IS NOT NULL),
    CHECK (
        (height = initial_height AND block_hash = initial_hash AND block_time = initial_time
            AND last_generation IS NULL AND last_digest IS NULL)
        OR
        (height > initial_height AND last_generation IS NOT NULL AND last_digest IS NOT NULL
            AND last_generation BETWEEN 1 AND watch_generation AND octet_length(last_digest) = 32)
    )
);

CREATE TABLE huetix_m0.bnb_watch (
    recipient text COLLATE "C" PRIMARY KEY CHECK (
        recipient ~ '^0x[0-9a-f]{40}$' AND recipient !~ '^0x0{36}'
    ),
    project_id text NOT NULL,
    start_height bigint NOT NULL CHECK (start_height > 1),
    start_parent_hash text NOT NULL CHECK (start_parent_hash ~ '^0x[0-9a-f]{64}$'),
    UNIQUE (project_id, recipient),
    FOREIGN KEY (project_id, recipient) REFERENCES huetix_m0.recipients(project_id, address)
);

-- Separate from readiness: each registered watch starts open and can be
-- permanently fenced without deleting observations or rewriting outcomes.
CREATE TABLE huetix_m0.bnb_settlement_fences (
    project_id text NOT NULL,
    recipient text NOT NULL,
    held_at timestamptz,
    PRIMARY KEY (project_id,recipient),
    FOREIGN KEY (project_id,recipient) REFERENCES huetix_m0.bnb_watch(project_id,recipient)
);

CREATE FUNCTION huetix_m0.reject_native_bnb_hold_mutation() RETURNS trigger
LANGUAGE plpgsql AS $bnb$ BEGIN
    RAISE EXCEPTION 'native BNB hold requires independently reviewed recovery' USING ERRCODE='23514';
END $bnb$;
CREATE TRIGGER immutable_bnb_frontier_hold BEFORE UPDATE OF held_hash ON huetix_m0.bnb_scan_state
    FOR EACH ROW WHEN (OLD.held_hash IS NOT NULL AND OLD.held_hash IS DISTINCT FROM NEW.held_hash)
    EXECUTE FUNCTION huetix_m0.reject_native_bnb_hold_mutation();
CREATE TRIGGER immutable_bnb_scoped_hold BEFORE UPDATE OF hold_scoped ON huetix_m0.bnb_scan_state
    FOR EACH ROW WHEN (OLD.hold_scoped AND NOT NEW.hold_scoped)
    EXECUTE FUNCTION huetix_m0.reject_native_bnb_hold_mutation();
CREATE TRIGGER immutable_bnb_pending_hold BEFORE UPDATE OF held_at ON huetix_m0.bnb_settlement_fences
    FOR EACH ROW WHEN (OLD.held_at IS NOT NULL AND OLD.held_at IS DISTINCT FROM NEW.held_at)
    EXECUTE FUNCTION huetix_m0.reject_native_bnb_hold_mutation();

CREATE TABLE huetix_m0.bnb_observations (
    chain_id bigint NOT NULL CHECK (chain_id = 56),
    method text NOT NULL CHECK (method = 'bsc.bnb'),
    tx_hash text NOT NULL CHECK (
        tx_hash ~ '^0x[0-9a-f]{64}$' AND tx_hash !~ '^0x0{64}$'
    ),
    block_height bigint NOT NULL CHECK (block_height > 1),
    block_hash text NOT NULL CHECK (block_hash ~ '^0x[0-9a-f]{64}$'),
    block_time bigint NOT NULL CHECK (block_time > 0),
    tx_index bigint NOT NULL CHECK (tx_index BETWEEN 0 AND 16383),
    sender text NOT NULL CHECK (sender ~ '^0x[0-9a-f]{40}$' AND sender !~ '^0x0{40}$'),
    recipient text COLLATE "C" NOT NULL CHECK (recipient <> sender),
    project_id text NOT NULL,
    raw_wei numeric NOT NULL CHECK (
        raw_wei > 0 AND raw_wei <= 115792089237316195423570985008687907853269984665640564039457584007913129639935
            AND raw_wei = trunc(raw_wei)
    ),
    PRIMARY KEY (chain_id, method, tx_hash),
    UNIQUE (block_height, tx_index),
    FOREIGN KEY (project_id, recipient) REFERENCES huetix_m0.bnb_watch(project_id, recipient)
);

CREATE INDEX bnb_observation_project_recipient_height
    ON huetix_m0.bnb_observations(project_id, recipient, block_height, tx_index);
`

const grantsSQL = `
GRANT SELECT, INSERT ON huetix_m0.bnb_scan_state, huetix_m0.bnb_watch, huetix_m0.bnb_observations TO {{runtime}};
GRANT SELECT ON huetix_m0.bnb_settlement_fences TO {{runtime}};
GRANT INSERT (project_id,recipient), UPDATE (held_at) ON huetix_m0.bnb_settlement_fences TO {{runtime}};
GRANT UPDATE (height,block_hash,block_time,watch_generation,last_generation,last_digest,held_hash,probe_ticket,probe_checking,hold_scoped,accepted_height,accepted_hash,accepted_time)
    ON huetix_m0.bnb_scan_state TO {{runtime}};
`
