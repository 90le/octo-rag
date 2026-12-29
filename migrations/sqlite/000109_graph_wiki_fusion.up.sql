-- Additive only. Existing application images do not rely on this index.
CREATE INDEX IF NOT EXISTS graph_entities_wiki_page
    ON graph_entities (knowledge_base_id, wiki_page_id)
    WHERE wiki_page_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_title
    ON wiki_pages (tenant_id, knowledge_base_id, lower(trim(title, ' ' || char(9,13,10))))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index';
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_slug
    ON wiki_pages (tenant_id, knowledge_base_id, lower(trim(slug, ' ' || char(9,13,10))))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index';
-- Go folds Unicode case even in the C locale and on SQLite. For names
-- outside printable ASCII and caseless CJK ideographs, narrow by rune
-- length after trimming the Unicode White_Space set before checking in Go.
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_unicode_title
    ON wiki_pages (tenant_id, knowledge_base_id, length(trim(title, char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288))))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index'
      AND title GLOB '*[^ -~一-鿿]*';
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_unicode_slug
    ON wiki_pages (tenant_id, knowledge_base_id, length(trim(slug, char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288))))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index'
      AND slug GLOB '*[^ -~一-鿿]*';
