-- Additive only. Existing application images ignore active_parse_generation and parse_generation; default 0 preserves existing published rows and queries.
ALTER TABLE knowledges ADD COLUMN IF NOT EXISTS active_parse_generation BIGINT NOT NULL DEFAULT 0;
ALTER TABLE chunks ADD COLUMN IF NOT EXISTS parse_generation BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_chunks_tenant_knowledge_parse_generation
    ON chunks (tenant_id, knowledge_id, parse_generation)
    WHERE deleted_at IS NULL;
