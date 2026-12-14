DROP TRIGGER IF EXISTS octo_review_chunk_insert;
DROP TRIGGER IF EXISTS octo_review_chunk_update;
DROP TRIGGER IF EXISTS octo_review_chunk_delete;
ALTER TABLE knowledges DROP COLUMN octo_content_revision;
ALTER TABLE knowledges DROP COLUMN octo_lifecycle;
