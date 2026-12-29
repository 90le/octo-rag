-- Additive only. Existing application images ignore im_visibility; default 'restricted' preserves existing scope bindings.
ALTER TABLE knowledge_bases ADD COLUMN IF NOT EXISTS im_visibility VARCHAR(32) NOT NULL DEFAULT 'restricted';
ALTER TABLE knowledge_bases ADD COLUMN IF NOT EXISTS im_visibility_updated_at TIMESTAMP NULL;
CREATE INDEX IF NOT EXISTS idx_kb_tenant_im_visibility ON knowledge_bases (tenant_id, im_visibility) WHERE deleted_at IS NULL;
