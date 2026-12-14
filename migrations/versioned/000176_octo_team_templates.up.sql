-- Team snapshots contain references only. No teams or authorizations are seeded.
CREATE TABLE octo_team_templates (
    tenant_id BIGINT NOT NULL,
    id VARCHAR(36) NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    owner_id VARCHAR(36) NOT NULL,
    lead_agent_id VARCHAR(64) NOT NULL,
    name VARCHAR(60) NOT NULL,
    shared BOOLEAN NOT NULL DEFAULT FALSE,
    is_current BOOLEAN NOT NULL DEFAULT TRUE,
    definition TEXT NOT NULL,
    PRIMARY KEY (tenant_id, id, revision)
);
CREATE UNIQUE INDEX octo_team_current_id ON octo_team_templates(tenant_id, id) WHERE is_current;
CREATE UNIQUE INDEX octo_team_current_name ON octo_team_templates(tenant_id, owner_id, lead_agent_id, name) WHERE is_current;
