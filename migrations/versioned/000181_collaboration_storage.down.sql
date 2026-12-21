-- Empty or unused upgrade only. Never drop payloads after split writes.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM agent_collaborations WHERE runtime_data <> '') THEN
        RAISE EXCEPTION 'split collaboration data requires a pre-upgrade restore point';
    END IF;
END $$;
DROP INDEX idx_agent_collab_cleanup;
DROP INDEX idx_agent_collab_child;
DROP INDEX idx_agent_collab_parent;
DROP TABLE agent_collaboration_children;
DROP TABLE agent_collaboration_payloads;
ALTER TABLE agent_collaborations DROP COLUMN compacted;
ALTER TABLE agent_collaborations DROP COLUMN runtime_data;
ALTER TABLE agent_collaborations DROP COLUMN parent_message_id;
