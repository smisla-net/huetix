CREATE TABLE huetix_notify.test_store_version (
    singleton boolean PRIMARY KEY CHECK (singleton),
    checksum text NOT NULL,
    runtime_role name NOT NULL
);
-- Shared by all projects and rotations of one physical Telegram bot.
CREATE TABLE huetix_notify.test_bot_admission (
    bot_id bigint PRIMARY KEY CHECK (bot_id>0),
    admitted_at timestamptz[] NOT NULL CHECK (cardinality(admitted_at)<=20)
);
CREATE TABLE huetix_notify.test_challenges (
    project_id text NOT NULL CHECK (project_id ~ '^prj_[0-9a-f]{32}$'),
    destination_id text NOT NULL CHECK (destination_id ~ '^[a-z][a-z0-9_-]{0,47}$'),
    actor text NOT NULL CHECK (octet_length(actor) BETWEEN 1 AND 256),
    attempt_id text NOT NULL CHECK (attempt_id ~ '^[0-9a-f]{32}$'),
    route_revision bigint NOT NULL CHECK (route_revision>0),
    bot_mode text NOT NULL CHECK (bot_mode IN ('global','project')),
    bot_id bigint NOT NULL CHECK (bot_id>0),
    bot_generation bigint NOT NULL CHECK (bot_generation>0),
    chat_id bigint NOT NULL CHECK (chat_id<>0 AND chat_id BETWEEN -4503599627370495 AND 4503599627370495),
    thread_id bigint NOT NULL CHECK (thread_id BETWEEN 0 AND 2147483647),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at=issued_at+interval '10 minutes'),
    admitted_at timestamptz NOT NULL,
    digest bytea CHECK (octet_length(digest)=32),
    state text NOT NULL CHECK (state IN ('pending','accepted','failed','ambiguous','consumed')),
    message_id bigint NOT NULL DEFAULT 0,
    CHECK ((state IN ('pending','accepted')) = (digest IS NOT NULL)),
    CHECK (CASE WHEN state='accepted' THEN message_id>0 ELSE message_id=0 END),
    PRIMARY KEY (project_id,destination_id),
    UNIQUE (attempt_id)
);
CREATE INDEX test_challenges_expiry ON huetix_notify.test_challenges (expires_at);
