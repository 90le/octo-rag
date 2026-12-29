-- Additive only. Existing application images do not rely on this index.
CREATE INDEX IF NOT EXISTS graph_entities_wiki_page
    ON graph_entities (knowledge_base_id, wiki_page_id)
    WHERE wiki_page_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_title
    ON wiki_pages (tenant_id, knowledge_base_id, lower(btrim(title, E' \t\r\n')))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index';
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_slug
    ON wiki_pages (tenant_id, knowledge_base_id, lower(btrim(slug, E' \t\r\n')))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index';
-- Go folds Unicode case even in the C locale and on SQLite. For names
-- outside printable ASCII and caseless CJK ideographs, narrow by rune
-- length after trimming the Unicode White_Space set before checking in Go.
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_unicode_title
    ON wiki_pages (tenant_id, knowledge_base_id, length(btrim(title, E' \t\r\n\013\014\u0085\u00A0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u2028\u2029\u202F\u205F\u3000')))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index'
      AND title COLLATE "C" ~ '[^ -~一-鿿]';
CREATE INDEX IF NOT EXISTS idx_wiki_pages_fusion_unicode_slug
    ON wiki_pages (tenant_id, knowledge_base_id, length(btrim(slug, E' \t\r\n\013\014\u0085\u00A0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u2028\u2029\u202F\u205F\u3000')))
    WHERE deleted_at IS NULL AND status = 'published' AND slug <> 'index' AND page_type <> 'index'
      AND slug COLLATE "C" ~ '[^ -~一-鿿]';
