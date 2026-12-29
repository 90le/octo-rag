DROP INDEX IF EXISTS idx_kb_tenant_im_visibility;
ALTER TABLE knowledge_bases DROP COLUMN im_visibility_updated_at;
ALTER TABLE knowledge_bases DROP COLUMN im_visibility;
