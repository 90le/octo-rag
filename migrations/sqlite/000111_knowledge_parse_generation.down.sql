DROP INDEX IF EXISTS idx_chunks_tenant_knowledge_parse_generation;
ALTER TABLE chunks DROP COLUMN parse_generation;
ALTER TABLE knowledges DROP COLUMN active_parse_generation;
