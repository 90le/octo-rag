-- Additive. Named reviewed skill collections expand into explicit agent grants on apply.
CREATE TABLE octo_skill_collections (
    tenant_id BIGINT NOT NULL,
    id VARCHAR(36) NOT NULL,
    name VARCHAR(120) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    items_json TEXT NOT NULL,
    revision BIGINT NOT NULL DEFAULT 1,
    updated_at TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, id)
);
CREATE UNIQUE INDEX idx_octo_skill_collections_name ON octo_skill_collections (tenant_id, name);
