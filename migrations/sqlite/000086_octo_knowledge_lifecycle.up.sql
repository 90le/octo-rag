-- Existing documents stay unmanaged until explicitly submitted for review.
ALTER TABLE knowledges ADD COLUMN octo_lifecycle TEXT;
ALTER TABLE knowledges ADD COLUMN octo_content_revision BIGINT NOT NULL DEFAULT 0;

CREATE TRIGGER octo_review_chunk_insert AFTER INSERT ON chunks
BEGIN
    UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = NEW.knowledge_id AND tenant_id = NEW.tenant_id AND octo_lifecycle IS NOT NULL;
END;

CREATE TRIGGER octo_review_chunk_update AFTER UPDATE OF content, content_revision, is_enabled, deleted_at, knowledge_id, tenant_id, knowledge_base_id ON chunks
WHEN OLD.content IS NOT NEW.content OR
        OLD.content_revision IS NOT NEW.content_revision OR
        OLD.is_enabled IS NOT NEW.is_enabled OR
        OLD.deleted_at IS NOT NEW.deleted_at OR
        OLD.knowledge_id IS NOT NEW.knowledge_id OR
        OLD.tenant_id IS NOT NEW.tenant_id OR
        OLD.knowledge_base_id IS NOT NEW.knowledge_base_id
BEGIN
    UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = OLD.knowledge_id AND tenant_id = OLD.tenant_id AND octo_lifecycle IS NOT NULL;
    UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = NEW.knowledge_id AND tenant_id = NEW.tenant_id AND octo_lifecycle IS NOT NULL
       AND (OLD.knowledge_id IS NOT NEW.knowledge_id OR OLD.tenant_id IS NOT NEW.tenant_id);
END;

CREATE TRIGGER octo_review_chunk_delete AFTER DELETE ON chunks
BEGIN
    UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = OLD.knowledge_id AND tenant_id = OLD.tenant_id AND octo_lifecycle IS NOT NULL;
END;
