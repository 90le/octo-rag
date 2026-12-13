-- Additive only. No users, grants or relay targets are seeded.
CREATE TABLE octo_relay_targets (
    tenant_id BIGINT NOT NULL,
    id VARCHAR(36) NOT NULL,
    account_id VARCHAR(128) NOT NULL,
    group_id VARCHAR(128) NOT NULL,
    bot_uid VARCHAR(128) NOT NULL,
    connection_revision VARCHAR(64) NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, account_id, group_id, bot_uid),
    FOREIGN KEY (tenant_id, account_id) REFERENCES octo_connections(tenant_id, account_id)
);

CREATE TABLE octo_relay_threads (
    tenant_id BIGINT NOT NULL,
    id VARCHAR(36) NOT NULL,
    target_id VARCHAR(36) NOT NULL,
    target_revision BIGINT NOT NULL,
    channel_id VARCHAR(128) NOT NULL,
    scope_id VARCHAR(128) NOT NULL,
    session_id VARCHAR(128) NOT NULL,
    user_id VARCHAR(128) NOT NULL,
    generation BIGINT NOT NULL CHECK (generation > 0),
    group_id VARCHAR(128) NOT NULL,
    subarea_id VARCHAR(128) NOT NULL,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, target_id) REFERENCES octo_relay_targets(tenant_id, id),
    UNIQUE (group_id, subarea_id),
    UNIQUE (tenant_id, target_id, target_revision, channel_id, scope_id, session_id, user_id, generation)
);

CREATE TABLE octo_relay_turns (
    tenant_id BIGINT NOT NULL,
    id VARCHAR(36) NOT NULL,
    thread_id VARCHAR(36) NOT NULL,
    request_key VARCHAR(64) NOT NULL,
    original_id VARCHAR(128) NOT NULL,
    deadline BIGINT NOT NULL,
    cursor_seq BIGINT NOT NULL DEFAULT 0,
    state VARCHAR(24) NOT NULL CHECK (state IN ('pending','asking','waiting','ready','delivering','delivered','cancelled','unknown')),
    question_id VARCHAR(128) NOT NULL DEFAULT '',
    answer_ref VARCHAR(128) NOT NULL DEFAULT '',
    receipt_id VARCHAR(128) NOT NULL DEFAULT '',
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, thread_id) REFERENCES octo_relay_threads(tenant_id, id),
    UNIQUE (tenant_id, request_key)
);
CREATE UNIQUE INDEX octo_relay_turn_inflight ON octo_relay_turns(tenant_id, thread_id)
    WHERE state NOT IN ('delivered','cancelled');
