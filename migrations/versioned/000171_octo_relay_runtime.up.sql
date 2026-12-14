-- No seeded targets or grants. Receipts contain identifiers only.
CREATE TABLE octo_relay_grants (
    tenant_id BIGINT NOT NULL,
    target_id VARCHAR(36) NOT NULL,
    revision BIGINT NOT NULL,
    grant_digest VARCHAR(64) NOT NULL,
    PRIMARY KEY (tenant_id, target_id, revision),
    FOREIGN KEY (tenant_id, target_id) REFERENCES octo_relay_targets(tenant_id, id)
);
CREATE TABLE octo_relay_claims (
    tenant_id BIGINT NOT NULL,
    kind VARCHAR(16) NOT NULL,
    request_key VARCHAR(64) NOT NULL,
    target_id VARCHAR(36) NOT NULL,
    revision BIGINT NOT NULL,
    child VARCHAR(128) NOT NULL,
    receipt VARCHAR(128) NOT NULL DEFAULT '',
    seq BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, kind, request_key)
);
CREATE INDEX octo_relay_question_seq ON octo_relay_claims(tenant_id, target_id, revision, child, receipt);
CREATE TABLE octo_relay_batches (
    tenant_id BIGINT NOT NULL,
    request_key VARCHAR(64) NOT NULL,
    plan_digest VARCHAR(64) NOT NULL,
    deadline BIGINT NOT NULL,
    state VARCHAR(16) NOT NULL,
    owner VARCHAR(36) NOT NULL,
    lease BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, request_key)
);
