-- Existing documents stay unmanaged until explicitly submitted for review.
ALTER TABLE knowledges ADD COLUMN octo_lifecycle TEXT;
ALTER TABLE knowledges ADD COLUMN octo_content_revision BIGINT NOT NULL DEFAULT 0;

CREATE FUNCTION octo_fence_reviewed_chunks() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NOT (OLD.content IS DISTINCT FROM NEW.content OR
        OLD.content_revision IS DISTINCT FROM NEW.content_revision OR
        OLD.is_enabled IS DISTINCT FROM NEW.is_enabled OR
        OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR
        OLD.knowledge_id IS DISTINCT FROM NEW.knowledge_id OR
        OLD.tenant_id IS DISTINCT FROM NEW.tenant_id OR
        OLD.knowledge_base_id IS DISTINCT FROM NEW.knowledge_base_id) THEN
            RETURN NULL;
        END IF;
    END IF;
    IF TG_OP <> 'INSERT' THEN
        UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = OLD.knowledge_id AND tenant_id = OLD.tenant_id AND octo_lifecycle IS NOT NULL;
    END IF;
    IF TG_OP = 'INSERT' THEN
        UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = NEW.knowledge_id AND tenant_id = NEW.tenant_id AND octo_lifecycle IS NOT NULL;
    ELSIF TG_OP = 'UPDATE' THEN
        IF OLD.knowledge_id IS DISTINCT FROM NEW.knowledge_id OR OLD.tenant_id IS DISTINCT FROM NEW.tenant_id THEN
            UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
     WHERE id = NEW.knowledge_id AND tenant_id = NEW.tenant_id AND octo_lifecycle IS NOT NULL;
        END IF;
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER octo_review_chunk_change AFTER INSERT OR DELETE OR UPDATE OF content, content_revision, is_enabled, deleted_at, knowledge_id, tenant_id, knowledge_base_id
ON chunks FOR EACH ROW EXECUTE FUNCTION octo_fence_reviewed_chunks();
