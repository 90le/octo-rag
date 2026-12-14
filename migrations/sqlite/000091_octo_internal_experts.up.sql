-- Additive internal directory only. Existing agents, shares and users stay unchanged.
CREATE TABLE octo_internal_experts (
    tenant_id BIGINT NOT NULL,
    id VARCHAR(36) NOT NULL,
    agent_id VARCHAR(36) NOT NULL,
    owner_id VARCHAR(36) NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    status VARCHAR(16) NOT NULL CHECK (status IN ('draft','published','paused')),
    definition TEXT NOT NULL,
    agent_version VARCHAR(64) NOT NULL,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, agent_id)
);
