-- The old aggregate remains readable until its first fenced write. Backfill
-- lookup keys now so historical approvals never need a scan of every group.
ALTER TABLE agent_collaborations ADD COLUMN parent_message_id TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_collaborations ADD COLUMN runtime_data TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_collaborations ADD COLUMN compacted BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE agent_collaboration_payloads (
    group_id VARCHAR(36) PRIMARY KEY REFERENCES agent_collaborations(id) ON DELETE CASCADE,
    body TEXT NOT NULL
);
CREATE TABLE agent_collaboration_children (
    group_id VARCHAR(36) NOT NULL REFERENCES agent_collaborations(id) ON DELETE CASCADE,
    child_session_id TEXT NOT NULL,
    PRIMARY KEY (group_id, child_session_id)
);

UPDATE agent_collaborations
   SET parent_message_id = COALESCE(data::json ->> 'ParentMessageID', '');
INSERT INTO agent_collaboration_children(group_id, child_session_id)
SELECT DISTINCT c.id, m.value ->> 'session_id'
FROM agent_collaborations c
CROSS JOIN LATERAL json_array_elements(
    CASE WHEN json_typeof(c.data::json -> 'Members') = 'array'
         THEN c.data::json -> 'Members' ELSE '[]'::json END
) m
WHERE COALESCE(m.value ->> 'session_id', '') <> '';

CREATE INDEX idx_agent_collab_parent ON agent_collaborations(tenant_id, user_id, session_id, parent_message_id);
CREATE INDEX idx_agent_collab_child ON agent_collaboration_children(child_session_id, group_id);
CREATE INDEX idx_agent_collab_cleanup ON agent_collaborations(status, compacted, updated_at, id);
