CREATE TABLE huetix_telegram_bot.dialog_session (
    bot_id bigint NOT NULL,
    user_id bigint NOT NULL,
    epoch bigint NOT NULL,
    selected_project text NOT NULL DEFAULT '',
    selected_revision bigint NOT NULL DEFAULT 0,
    prompt text NOT NULL DEFAULT '',
    PRIMARY KEY (bot_id, user_id)
);

CREATE TABLE huetix_telegram_bot.dialog_button (
    bot_id bigint NOT NULL,
    user_id bigint NOT NULL,
    epoch bigint NOT NULL,
    handle text NOT NULL,
    intent jsonb NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (bot_id, user_id, handle)
);

CREATE TABLE huetix_telegram_bot.dialog_last_link (
    bot_id bigint NOT NULL,
    user_id bigint NOT NULL,
    project_id text NOT NULL,
    epoch bigint NOT NULL,
    grant_revision bigint NOT NULL,
    intent_id text NOT NULL,
    amount_usd text NOT NULL,
    PRIMARY KEY (bot_id, user_id, project_id)
);
