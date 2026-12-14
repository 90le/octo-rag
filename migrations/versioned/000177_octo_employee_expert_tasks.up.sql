-- No question text or credentials. The sealed result includes evidence fingerprints.
CREATE TABLE octo_employee_expert_tasks (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    application BIGINT NOT NULL,
    actor VARCHAR(64) NOT NULL,
    idem VARCHAR(64) NOT NULL,
    fingerprint VARCHAR(64) NOT NULL,
    kind VARCHAR(8) NOT NULL CHECK (kind IN ('expert', 'team')),
    target VARCHAR(128) NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    day VARCHAR(10) NOT NULL,
    slot INTEGER NOT NULL CHECK (slot BETWEEN 1 AND 100),
    started BIGINT NOT NULL,
    status VARCHAR(16) NOT NULL CHECK (status IN ('running','failed','succeeded')),
    sealed TEXT NOT NULL DEFAULT '',
    UNIQUE (tenant_id, application, actor, idem),
    UNIQUE (tenant_id, application, actor, kind, target, day, slot)
);
