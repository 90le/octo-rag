-- Additive restrictions only. Existing relay targets and grants are unchanged.
CREATE TABLE octo_expert_policies (
    tenant_id BIGINT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('agent', 'scope')),
    owner_id TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('inherit', 'selected', 'disabled')),
    target_ids TEXT NOT NULL CHECK (json_typeof(target_ids::json) = 'array'),
    strategy TEXT NOT NULL CHECK (strategy IN ('inherit', 'auto', 'local_first', 'joint', 'explicit', 'local_only')),
    revision BIGINT NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, kind, owner_id),
    CHECK (kind = 'agent' OR strategy = 'inherit')
);
