-- Additive. Existing claims remain authoritative until the first tenant reconciliation.
CREATE TABLE octo_workspace_usage (
    tenant_id INTEGER NOT NULL,
    bucket TEXT NOT NULL,
    used_bytes INTEGER NOT NULL CHECK (typeof(used_bytes) = 'integer' AND used_bytes >= 0),
    PRIMARY KEY (tenant_id, bucket)
);

-- A write lease must belong to the tenant that owns the project.
CREATE UNIQUE INDEX idx_workspace_heads_scope_tenant ON octo_workspace_heads(scope_key, tenant_id);
CREATE TABLE octo_workspace_writes (
    scope_key VARCHAR(64) NOT NULL,
    operation_id VARCHAR(128) NOT NULL,
    tenant_id INTEGER NOT NULL,
    session_key VARCHAR(64) NOT NULL,
    subject_key VARCHAR(64) NOT NULL,
    lease_id VARCHAR(64) NOT NULL,
    request_hash VARCHAR(64) NOT NULL,
    reserved_bytes INTEGER NOT NULL CHECK (typeof(reserved_bytes) = 'integer' AND reserved_bytes >= 0),
    state TEXT NOT NULL CHECK (state IN ('active', 'aborted', 'committed')),
    expires_at DATETIME NOT NULL,
    staged_json TEXT NOT NULL,
    PRIMARY KEY (scope_key, operation_id),
    FOREIGN KEY (scope_key, tenant_id) REFERENCES octo_workspace_heads(scope_key, tenant_id)
);
CREATE INDEX idx_workspace_writes_tenant_state_expiry ON octo_workspace_writes(tenant_id, state, expires_at);
CREATE INDEX idx_workspace_writes_state_expiry ON octo_workspace_writes(state, expires_at);
