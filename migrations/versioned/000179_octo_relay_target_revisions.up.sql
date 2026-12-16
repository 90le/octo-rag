-- Additive only. Existing grants, policies and runtime target revisions stay intact.
CREATE TABLE octo_relay_target_revisions (
    tenant_id BIGINT NOT NULL,
    target_id VARCHAR(36) NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    base_revision BIGINT NOT NULL CHECK (base_revision > 0 AND base_revision <= revision),
    state VARCHAR(16) NOT NULL CHECK (state IN ('candidate','activated','superseded','paused')),
    rule_json TEXT NOT NULL,
    PRIMARY KEY (tenant_id, target_id, revision),
    FOREIGN KEY (tenant_id, target_id) REFERENCES octo_relay_targets(tenant_id, id)
);
CREATE UNIQUE INDEX octo_relay_one_candidate ON octo_relay_target_revisions (tenant_id, target_id)
    WHERE state = 'candidate';

-- Bind an explicit independent consultation opt-in to the exact policy that was reviewed.
ALTER TABLE octo_expert_policies ADD COLUMN external_revision BIGINT;
