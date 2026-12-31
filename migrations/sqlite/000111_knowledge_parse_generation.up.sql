ALTER TABLE knowledges ADD COLUMN active_parse_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE chunks ADD COLUMN parse_generation INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_chunks_tenant_knowledge_parse_generation
    ON chunks (tenant_id, knowledge_id, parse_generation)
    WHERE deleted_at IS NULL;
