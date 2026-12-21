-- Synthetic fixture for a disposable database after the old application stops.
BEGIN;
INSERT INTO knowledge_bases(id, name, tenant_id, creator_id, embedding_model_id, summary_model_id)
VALUES ('legacy-kb', 'Stock fixture', :'tenant', :'owner', '', '');
INSERT INTO knowledges(id, tenant_id, knowledge_base_id, type, title, source, parse_status)
VALUES ('legacy-doc', :'tenant', 'legacy-kb', 'file', 'Guide', 'old-fixture.md', 'completed');
INSERT INTO chunks(id, tenant_id, knowledge_base_id, knowledge_id, content, chunk_index, start_at, end_at)
VALUES ('legacy-chunk', :'tenant', 'legacy-kb', 'legacy-doc', 'old-chunk', 0, 0, 9);
INSERT INTO messages(id, request_id, session_id, role, content, is_completed, knowledge_references)
VALUES ('old-message', 'old-request', :'session', 'assistant', 'old-answer', true,
        '[{"chunk_id":"legacy-chunk","knowledge_id":"legacy-doc","knowledge_base_id":"legacy-kb"}]');
INSERT INTO agent_collaborations(id, tenant_id, user_id, session_id, status, version, data, updated_at)
VALUES ('history', :'tenant', :'owner', :'session', 'completed', 3, json_build_object(
  'Scope', json_build_object('TenantID', :'tenant'::bigint, 'UserID', :'owner', 'SessionID', :'session', 'ID', 'history'),
  'Status', 'completed', 'ParentMessageID', 'old-message',
  'Members', '[{"member_id":"member","session_id":"child","config_snapshot":"{}",
    "runs":[{"run_id":"run","status":"succeeded","result":{"answer":"old-answer","evidence":"legacy-chunk"}}]}]'::json
)::text, now() - interval '2 hours');
COMMIT;
