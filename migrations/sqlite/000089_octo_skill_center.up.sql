-- Additive. Preserve the existing catalog, installations, sessions and images.
CREATE TABLE octo_skill_versions (
    tenant_id BIGINT NOT NULL,
    catalog_id VARCHAR(36) NOT NULL,
    bundle_sha256 VARCHAR(64) NOT NULL,
    bundle_ref TEXT NOT NULL,
    execution VARCHAR(16) NOT NULL,
    version VARCHAR(64) NOT NULL,
    description TEXT NOT NULL,
    instructions TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, catalog_id, bundle_sha256)
);
CREATE TABLE octo_skill_grants (
    tenant_id BIGINT NOT NULL,
    agent_id VARCHAR(36) NOT NULL,
    catalog_id VARCHAR(36) NOT NULL,
    bundle_sha256 VARCHAR(64) NOT NULL,
    execution VARCHAR(16) NOT NULL,
    name VARCHAR(255) NOT NULL,
    updated_at TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, agent_id, catalog_id)
);
CREATE INDEX idx_octo_skill_grants_consumers ON octo_skill_grants (tenant_id, catalog_id);
