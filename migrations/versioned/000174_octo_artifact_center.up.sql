-- Additive metadata only. Do not rewrite, expire or delete pre-existing files.
CREATE TABLE octo_artifact_favorites (
    tenant_id BIGINT NOT NULL,
    user_id VARCHAR(128) NOT NULL,
    session_id VARCHAR(36) NOT NULL,
    message_id VARCHAR(36) NOT NULL,
    position INTEGER NOT NULL CHECK (position >= 0),
    content_hash VARCHAR(128) NOT NULL,
    PRIMARY KEY (tenant_id, user_id, session_id, message_id, position, content_hash)
);

CREATE TABLE octo_artifact_retention (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    starts_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO octo_artifact_retention (id) VALUES (1);
