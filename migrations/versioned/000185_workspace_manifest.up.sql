-- Additive. Existing sessions and artifacts are intentionally not imported.
CREATE TABLE octo_workspace_heads (
    scope_key VARCHAR(64) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    identity_json TEXT NOT NULL,
    current_id VARCHAR(36) NOT NULL DEFAULT '',
    sequence_no BIGINT NOT NULL DEFAULT 0 CHECK (sequence_no >= 0)
);
CREATE INDEX idx_workspace_heads_tenant ON octo_workspace_heads(tenant_id, scope_key);

CREATE TABLE octo_workspace_revisions (
    id VARCHAR(36) PRIMARY KEY,
    scope_key VARCHAR(64) NOT NULL REFERENCES octo_workspace_heads(scope_key),
    sequence_no BIGINT NOT NULL CHECK (sequence_no > 0),
    operation_id VARCHAR(128) NOT NULL,
    payload_hash VARCHAR(64) NOT NULL,
    manifest_json TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    retired_at TIMESTAMP,
    UNIQUE (scope_key, operation_id),
    UNIQUE (scope_key, sequence_no),
    UNIQUE (scope_key, id)
);

-- Only live claims contribute to logical usage. Retiring a revision releases
-- its claims, never the underlying bytes or another owner's bindings.
CREATE TABLE octo_workspace_claims (
    scope_key VARCHAR(64) NOT NULL,
    revision_id VARCHAR(36) NOT NULL,
    file_id VARCHAR(128) NOT NULL,
    version_id VARCHAR(64) NOT NULL,
    resource_id VARCHAR(36) NOT NULL REFERENCES resources(id),
    location_hash VARCHAR(64) NOT NULL,
    byte_size BIGINT NOT NULL CHECK (byte_size >= 0),
    PRIMARY KEY (revision_id, file_id),
    FOREIGN KEY (scope_key, revision_id) REFERENCES octo_workspace_revisions(scope_key, id)
);
CREATE INDEX idx_workspace_claims_version ON octo_workspace_claims(scope_key, file_id, version_id);
CREATE INDEX idx_workspace_claims_resource ON octo_workspace_claims(resource_id);

-- A pointer to an existing artifact slot, never a second delivery ledger.
CREATE TABLE octo_workspace_deliveries (
    scope_key VARCHAR(64) NOT NULL,
    revision_id VARCHAR(36) NOT NULL,
    message_id VARCHAR(128) NOT NULL,
    artifact_index INTEGER NOT NULL CHECK (artifact_index >= 0),
    artifact_sha256 VARCHAR(64) NOT NULL,
    PRIMARY KEY (message_id, artifact_index),
    FOREIGN KEY (scope_key, revision_id) REFERENCES octo_workspace_revisions(scope_key, id)
);
CREATE INDEX idx_workspace_deliveries_revision ON octo_workspace_deliveries(scope_key, revision_id);
