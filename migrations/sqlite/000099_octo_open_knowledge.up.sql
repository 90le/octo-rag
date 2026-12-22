-- Enterprise distribution is opt-in. Existing channels retain their previous scope.
CREATE TABLE octo_open_knowledge_policies (
    tenant_id BIGINT PRIMARY KEY,
    revision VARCHAR(36) NOT NULL,
    snapshot TEXT NOT NULL
);
ALTER TABLE octo_connections ADD COLUMN open_knowledge_revision VARCHAR(36) NOT NULL DEFAULT '';
CREATE TABLE octo_open_knowledge_files (
    tenant_id BIGINT NOT NULL,
    policy_revision VARCHAR(36) NOT NULL,
    knowledge_base_id VARCHAR(36) NOT NULL,
    knowledge_id VARCHAR(36) NOT NULL,
    name TEXT NOT NULL,
    sha256 VARCHAR(64) NOT NULL,
    revision VARCHAR(64) NOT NULL,
    resource_id VARCHAR(36) NOT NULL,
    PRIMARY KEY (tenant_id, knowledge_id)
);
