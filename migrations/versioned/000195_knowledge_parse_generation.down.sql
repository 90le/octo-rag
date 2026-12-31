DROP INDEX IF EXISTS idx_chunks_tenant_knowledge_parse_generation;
ALTER TABLE chunks DROP COLUMN IF EXISTS parse_generation;
ALTER TABLE knowledges DROP COLUMN IF EXISTS active_parse_generation;
