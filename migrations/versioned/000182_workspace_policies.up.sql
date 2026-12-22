-- Additive only. Existing workspaces remain opted out when no row exists.
CREATE TABLE workspace_policies (
    tenant_id BIGINT PRIMARY KEY,
    revision BIGINT NOT NULL CHECK (revision > 0),
    settings TEXT NOT NULL,
    updated_by VARCHAR(255) NOT NULL,
    reason VARCHAR(512) NOT NULL,
    updated_at TIMESTAMP NOT NULL
);
