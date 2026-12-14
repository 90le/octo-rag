DROP TRIGGER IF EXISTS octo_review_chunk_change ON chunks;
DROP FUNCTION IF EXISTS octo_fence_reviewed_chunks();
ALTER TABLE knowledges DROP COLUMN octo_content_revision;
ALTER TABLE knowledges DROP COLUMN octo_lifecycle;
