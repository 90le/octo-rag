ALTER TABLE knowledge_bases ADD COLUMN im_visibility TEXT NOT NULL DEFAULT 'restricted';
ALTER TABLE knowledge_bases ADD COLUMN im_visibility_updated_at DATETIME NULL;
CREATE INDEX IF NOT EXISTS idx_kb_tenant_im_visibility ON knowledge_bases (tenant_id, im_visibility) WHERE deleted_at IS NULL;
