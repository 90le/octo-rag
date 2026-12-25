-- Additive. Unified durable references for zero-delegation and team Octo
-- tasks, plus the short-transaction control acceptance ledger. Legacy images
-- ignore these tables and keep their existing inbox/in-memory control paths.
CREATE TABLE IF NOT EXISTS octo_task_refs (
    tenant_id INTEGER NOT NULL,
    channel_id TEXT NOT NULL,
    bot_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL,
    platform TEXT NOT NULL DEFAULT 'octo',
    agent_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    channel_session_id TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL DEFAULT '',
    scope_id TEXT NOT NULL DEFAULT '',
    owner_user_id TEXT NOT NULL DEFAULT '',
    owner_digest TEXT NOT NULL DEFAULT '',
    identity_generation TEXT NOT NULL DEFAULT '',
    chat_type TEXT NOT NULL DEFAULT '',
    chat_id TEXT NOT NULL DEFAULT '',
    group_id TEXT NOT NULL DEFAULT '',
    subarea_id TEXT NOT NULL DEFAULT '',
    source_message_id TEXT NOT NULL,
    assistant_message_id TEXT NOT NULL DEFAULT '',
    progress_message_id TEXT NOT NULL DEFAULT '',
    execution_kind TEXT NOT NULL DEFAULT 'single',
    collaboration_group_id TEXT NOT NULL DEFAULT '',
    fixed_team_id TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'queued',
    control_version INTEGER NOT NULL DEFAULT 0,
    applied_control_version INTEGER NOT NULL DEFAULT 0,
    plan_revision INTEGER NOT NULL DEFAULT 0,
    admin_stop_allowed BOOLEAN NOT NULL DEFAULT 0,
    stop_requested_at DATETIME,
    lease_owner TEXT NOT NULL DEFAULT '',
    lease_token INTEGER NOT NULL DEFAULT 0,
    lease_expires_at DATETIME,
    execution_started_at DATETIME,
    heartbeat_at DATETIME,
    stage TEXT NOT NULL DEFAULT '',
    blocked_reason TEXT NOT NULL DEFAULT '',
    delivery_state TEXT NOT NULL DEFAULT '',
    received_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    accepted_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    quiescent_at DATETIME,
    isolation_released_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, channel_id, bot_id, task_id)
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
CREATE INDEX IF NOT EXISTS octo_task_refs_recovery
    ON octo_task_refs(tenant_id, channel_id, state, lease_expires_at, updated_at);

CREATE TABLE IF NOT EXISTS octo_task_controls (
    tenant_id INTEGER NOT NULL,
    channel_id TEXT NOT NULL,
    bot_id TEXT NOT NULL DEFAULT '',
    request_message_id TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    platform TEXT NOT NULL DEFAULT 'octo',
    agent_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    channel_session_id TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL DEFAULT '',
    scope_id TEXT NOT NULL DEFAULT '',
    actor_user_id TEXT NOT NULL DEFAULT '',
    actor_digest TEXT NOT NULL DEFAULT '',
    identity_generation TEXT NOT NULL DEFAULT '',
    chat_type TEXT NOT NULL DEFAULT '',
    chat_id TEXT NOT NULL DEFAULT '',
    group_id TEXT NOT NULL DEFAULT '',
    subarea_id TEXT NOT NULL DEFAULT '',
    source_kind TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    target_version INTEGER NOT NULL DEFAULT 0,
    runtime_version INTEGER NOT NULL DEFAULT 0,
    result_version INTEGER NOT NULL DEFAULT 0,
    sequence INTEGER NOT NULL DEFAULT 0,
    content TEXT NOT NULL DEFAULT '',
    runtime_payload TEXT NOT NULL DEFAULT '',
    member_task_id TEXT NOT NULL DEFAULT '',
    member_run_id TEXT NOT NULL DEFAULT '',
    native_revision BOOLEAN NOT NULL DEFAULT 0,
    original_request_id TEXT NOT NULL DEFAULT '',
    request_digest TEXT NOT NULL,
    state TEXT NOT NULL,
    outcome TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    received_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    accepted_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    applied_at DATETIME,
    stop_at DATETIME,
    quiescent_at DATETIME,
    isolation_released_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, channel_id, bot_id, request_message_id)
);

CREATE INDEX IF NOT EXISTS octo_task_controls_task
    ON octo_task_controls(tenant_id, channel_id, task_id, accepted_at);
CREATE INDEX IF NOT EXISTS octo_task_controls_actor
    ON octo_task_controls(tenant_id, channel_id, bot_id, actor_user_id, created_at);
CREATE INDEX IF NOT EXISTS octo_task_controls_pending
    ON octo_task_controls(tenant_id, channel_id, bot_id, state, accepted_at);
CREATE INDEX IF NOT EXISTS octo_task_controls_pending_apply
    ON octo_task_controls(tenant_id, channel_id, bot_id, task_id, state, sequence);
