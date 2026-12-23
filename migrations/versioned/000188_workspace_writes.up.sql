-- Additive. Existing claims remain authoritative until the first tenant reconciliation.
CREATE TABLE octo_workspace_usage (
    tenant_id BIGINT NOT NULL,
    bucket TEXT NOT NULL,
    used_bytes BIGINT NOT NULL CHECK (used_bytes >= 0),
    PRIMARY KEY (tenant_id, bucket)
);

-- A write lease must belong to the tenant that owns the project.
CREATE UNIQUE INDEX idx_workspace_heads_scope_tenant ON octo_workspace_heads(scope_key, tenant_id);
CREATE TABLE octo_workspace_writes (
    scope_key VARCHAR(64) NOT NULL,
    operation_id VARCHAR(128) NOT NULL,
    tenant_id BIGINT NOT NULL,
    session_key VARCHAR(64) NOT NULL,
    subject_key VARCHAR(64) NOT NULL,
    lease_id VARCHAR(64) NOT NULL,
    request_hash VARCHAR(64) NOT NULL,
    store_key VARCHAR(64) NOT NULL CHECK (length(store_key) = 64),
    reserved_bytes BIGINT NOT NULL CHECK (reserved_bytes >= 0),
    landed_bytes BIGINT NOT NULL DEFAULT 0 CHECK (landed_bytes >= 0 AND landed_bytes <= reserved_bytes),
    state TEXT NOT NULL CHECK (state IN ('active', 'aborted', 'committed')),
    expires_at TIMESTAMPTZ NOT NULL,
    staged_json TEXT NOT NULL,
    PRIMARY KEY (scope_key, operation_id),
    FOREIGN KEY (scope_key, tenant_id) REFERENCES octo_workspace_heads(scope_key, tenant_id)
);
CREATE INDEX idx_workspace_writes_tenant_state_expiry ON octo_workspace_writes(tenant_id, state, expires_at);
CREATE INDEX idx_workspace_writes_state_expiry ON octo_workspace_writes(state, expires_at);
CREATE INDEX idx_workspace_writes_store_state_expiry ON octo_workspace_writes(store_key, state, expires_at);
