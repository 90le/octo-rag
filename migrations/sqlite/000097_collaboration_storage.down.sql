-- Empty or unused upgrade only. Never drop payloads after split writes.
CREATE TEMP TABLE collaboration_down_guard (legacy INTEGER CHECK(legacy = 1));
INSERT INTO collaboration_down_guard SELECT 0 FROM agent_collaborations WHERE runtime_data <> '' LIMIT 1;
DROP TABLE collaboration_down_guard;
DROP INDEX idx_agent_collab_cleanup;
DROP INDEX idx_agent_collab_child;
DROP INDEX idx_agent_collab_parent;
DROP TABLE agent_collaboration_children;
DROP TABLE agent_collaboration_payloads;
ALTER TABLE agent_collaborations DROP COLUMN compacted;
ALTER TABLE agent_collaborations DROP COLUMN runtime_data;
ALTER TABLE agent_collaborations DROP COLUMN parent_message_id;
