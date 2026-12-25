-- Additive. Unified durable references for zero-delegation and team Octo
-- tasks, plus the short-transaction control acceptance ledger. Legacy images
-- ignore these tables and keep their existing inbox/in-memory control paths.
CREATE TABLE IF NOT EXISTS octo_task_refs (
    tenant_id BIGINT NOT NULL,
    channel_id VARCHAR(36) NOT NULL,
    task_id VARCHAR(32) NOT NULL,
    platform VARCHAR(20) NOT NULL DEFAULT 'octo',
    bot_id VARCHAR(128) NOT NULL DEFAULT '',
    agent_id VARCHAR(64) NOT NULL DEFAULT '',
    session_id VARCHAR(128) NOT NULL DEFAULT '',
    channel_session_id VARCHAR(64) NOT NULL DEFAULT '',
    account_id VARCHAR(128) NOT NULL DEFAULT '',
    scope_id VARCHAR(255) NOT NULL DEFAULT '',
    owner_user_id VARCHAR(255) NOT NULL DEFAULT '',
    owner_digest VARCHAR(64) NOT NULL DEFAULT '',
    identity_generation VARCHAR(128) NOT NULL DEFAULT '',
    chat_type VARCHAR(16) NOT NULL DEFAULT '',
    chat_id VARCHAR(255) NOT NULL DEFAULT '',
    group_id VARCHAR(128) NOT NULL DEFAULT '',
    subarea_id VARCHAR(128) NOT NULL DEFAULT '',
    source_message_id VARCHAR(255) NOT NULL,
    assistant_message_id VARCHAR(128) NOT NULL DEFAULT '',
    progress_message_id VARCHAR(128) NOT NULL DEFAULT '',
    execution_kind VARCHAR(16) NOT NULL DEFAULT 'single',
    collaboration_group_id VARCHAR(64) NOT NULL DEFAULT '',
    fixed_team_id VARCHAR(64) NOT NULL DEFAULT '',
    state VARCHAR(24) NOT NULL DEFAULT 'queued',
    control_version BIGINT NOT NULL DEFAULT 0,
    admin_stop_allowed BOOLEAN NOT NULL DEFAULT FALSE,
    stop_requested_at TIMESTAMPTZ,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    accepted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    quiescent_at TIMESTAMPTZ,
    isolation_released_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, channel_id, task_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS octo_task_refs_source_unique
    ON octo_task_refs(tenant_id, channel_id, bot_id, source_message_id);
CREATE INDEX IF NOT EXISTS octo_task_refs_owner_candidates
    ON octo_task_refs(tenant_id, channel_id, bot_id, agent_id, account_id, scope_id,
                      chat_type, chat_id, group_id, subarea_id, owner_user_id, state, updated_at);
CREATE INDEX IF NOT EXISTS octo_task_refs_room_candidates
    ON octo_task_refs(tenant_id, channel_id, bot_id, agent_id, account_id, scope_id,
                      chat_type, chat_id, group_id, subarea_id, state, admin_stop_allowed, updated_at);
CREATE INDEX IF NOT EXISTS octo_task_refs_source_lookup
    ON octo_task_refs(tenant_id, channel_id, source_message_id);
CREATE INDEX IF NOT EXISTS octo_task_refs_progress_lookup
    ON octo_task_refs(tenant_id, channel_id, progress_message_id);

CREATE TABLE IF NOT EXISTS octo_task_controls (
    tenant_id BIGINT NOT NULL,
    channel_id VARCHAR(36) NOT NULL,
    bot_id VARCHAR(128) NOT NULL DEFAULT '',
    request_message_id VARCHAR(255) NOT NULL,
    task_id VARCHAR(32) NOT NULL DEFAULT '',
    platform VARCHAR(20) NOT NULL DEFAULT 'octo',
    agent_id VARCHAR(64) NOT NULL DEFAULT '',
    session_id VARCHAR(128) NOT NULL DEFAULT '',
    channel_session_id VARCHAR(64) NOT NULL DEFAULT '',
    account_id VARCHAR(128) NOT NULL DEFAULT '',
    scope_id VARCHAR(255) NOT NULL DEFAULT '',
    actor_user_id VARCHAR(255) NOT NULL DEFAULT '',
    actor_digest VARCHAR(64) NOT NULL DEFAULT '',
    identity_generation VARCHAR(128) NOT NULL DEFAULT '',
    chat_type VARCHAR(16) NOT NULL DEFAULT '',
    chat_id VARCHAR(255) NOT NULL DEFAULT '',
    group_id VARCHAR(128) NOT NULL DEFAULT '',
    subarea_id VARCHAR(128) NOT NULL DEFAULT '',
    source_kind VARCHAR(24) NOT NULL DEFAULT '',
    action VARCHAR(24) NOT NULL,
    target_version BIGINT NOT NULL DEFAULT 0,
    result_version BIGINT NOT NULL DEFAULT 0,
    request_digest VARCHAR(64) NOT NULL,
    state VARCHAR(24) NOT NULL,
    outcome VARCHAR(32) NOT NULL DEFAULT '',
    error_code VARCHAR(64) NOT NULL DEFAULT '',
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    accepted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    quiescent_at TIMESTAMPTZ,
    isolation_released_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, channel_id, bot_id, request_message_id)
);

CREATE INDEX IF NOT EXISTS octo_task_controls_task
    ON octo_task_controls(tenant_id, channel_id, task_id, accepted_at);
CREATE INDEX IF NOT EXISTS octo_task_controls_actor
    ON octo_task_controls(tenant_id, channel_id, bot_id, actor_user_id, created_at);
CREATE INDEX IF NOT EXISTS octo_task_controls_pending
    ON octo_task_controls(tenant_id, channel_id, bot_id, state, accepted_at);
