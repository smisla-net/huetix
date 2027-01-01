package owner

// SchemaSQL is the owner/project fragment of the ordinary PostgreSQL migration.
// A null start_height enrols a recipient for scanner initialization. Retired
// recipients stay assigned and observable for the lifetime of the installation.
const SchemaSQL = `
CREATE SCHEMA IF NOT EXISTS huetix_m0;

CREATE TABLE IF NOT EXISTS huetix_m0.projects (
    id text PRIMARY KEY CHECK (id ~ '^prj_[0-9a-f]{32}$'),
    owner_username text NOT NULL,
    name text NOT NULL,
    current_address text,
    callback_version bigint,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS huetix_m0.recipients (
    address text PRIMARY KEY CHECK (
        address ~ '^0x[0-9a-f]{40}$' AND address <> '0x0000000000000000000000000000000000000000'
    ),
    project_id text NOT NULL REFERENCES huetix_m0.projects(id),
    start_height bigint CHECK (start_height >= 0),
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (project_id, address)
);

CREATE TABLE IF NOT EXISTS huetix_m0.callback_versions (
    project_id text NOT NULL REFERENCES huetix_m0.projects(id),
    version bigint NOT NULL CHECK (version > 0),
    destination text NOT NULL CHECK (destination LIKE 'https://%'),
    signing_key text NOT NULL CHECK (length(signing_key) BETWEEN 16 AND 256),
    PRIMARY KEY (project_id, version)
);

CREATE TABLE IF NOT EXISTS huetix_m0.merchant_credentials (
    id text PRIMARY KEY CHECK (id ~ '^key_[0-9a-f]{32}$'),
    project_id text NOT NULL REFERENCES huetix_m0.projects(id),
    label text NOT NULL,
    can_create boolean NOT NULL,
    can_read boolean NOT NULL,
    CHECK (can_create OR can_read),
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conrelid = 'huetix_m0.projects'::regclass
        AND conname = 'simple_m0_project_current_recipient'
    ) THEN
        ALTER TABLE huetix_m0.projects ADD CONSTRAINT simple_m0_project_current_recipient
            FOREIGN KEY (id, current_address) REFERENCES huetix_m0.recipients(project_id, address);
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conrelid = 'huetix_m0.projects'::regclass
        AND conname = 'simple_m0_project_current_callback'
    ) THEN
        ALTER TABLE huetix_m0.projects ADD CONSTRAINT simple_m0_project_current_callback
            FOREIGN KEY (id, callback_version) REFERENCES huetix_m0.callback_versions(project_id, version);
    END IF;
END
$$;
`
