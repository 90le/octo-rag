-- Additive, index-only. On a busy table prebuild HNSW CONCURRENTLY outside
-- this transaction. Never drop an existing (possibly operator-owned) index.
DO $$
DECLARE
    target_rel regclass := to_regclass('embeddings');
    text_fields_option text;
    content_tokenizer text;
BEGIN
    -- 000002 skips the entire table for Milvus-only installations.
    IF target_rel IS NULL THEN
        RAISE NOTICE '[000191] embeddings absent, skipping retrieval indexes';
        RETURN;
    END IF;

    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector')
       AND to_regtype('halfvec') IS NOT NULL THEN
        -- Reuse operator-built indexes regardless of name. Repeat the same
        -- catalog check after CREATE: IF NOT EXISTS alone trusts a name.
        FOR attempt IN 1..2 LOOP
            EXIT WHEN EXISTS (
                SELECT 1 FROM pg_index i
                JOIN pg_class c ON c.oid = i.indexrelid
                JOIN pg_am am ON am.oid = c.relam
                JOIN pg_opclass opc ON opc.oid = i.indclass[0]
                WHERE i.indrelid = target_rel
                  AND i.indisvalid AND i.indisready AND i.indnatts = 1
                  AND am.amname = 'hnsw' AND opc.opcname = 'halfvec_cosine_ops'
                  AND pg_get_indexdef(i.indexrelid, 1, false) IN
                      ('(embedding::halfvec(2560))', '((embedding)::halfvec(2560))')
                  AND pg_get_expr(i.indpred, i.indrelid) = '(dimension = 2560)'
            );
            IF attempt = 2 THEN
                RAISE EXCEPTION '[000191] invalid or incompatible embeddings_embedding_idx_2560';
            END IF;
            CREATE INDEX IF NOT EXISTS embeddings_embedding_idx_2560 ON embeddings
            USING hnsw ((embedding::halfvec(2560)) halfvec_cosine_ops)
            WITH (m = 16, ef_construction = 64)
            WHERE (dimension = 2560);
        END LOOP;
    ELSE
        RAISE NOTICE '[000191] vector with halfvec unavailable, skipping HNSW';
    END IF;

    -- Stock pgvector has no bm25 access method. Do not install extensions.
    IF NOT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_search') THEN
        RAISE NOTICE '[000191] pg_search unavailable, skipping BM25';
        RETURN;
    END IF;
    -- Reuse any existing BM25 index on this table regardless of name, because
    -- ParadeDB restricts multiple BM25 indexes on the same table.
    IF NOT EXISTS (
        SELECT 1 FROM pg_index i
        JOIN pg_class c ON c.oid = i.indexrelid
        JOIN pg_am am ON am.oid = c.relam
        WHERE i.indrelid = target_rel AND am.amname = 'bm25'
    ) THEN
        CREATE INDEX IF NOT EXISTS embeddings_search_idx ON embeddings
        USING bm25 (id, knowledge_base_id, content, knowledge_id, chunk_id)
        WITH (key_field = 'id', text_fields = '{"content":{"tokenizer":{"type":"chinese_lindera"}}}');
    END IF;
    -- Extract only text_fields before parsing. Other reloptions are not JSON.
    SELECT substring(opt FROM 13) INTO text_fields_option
        FROM pg_index i
        JOIN pg_class c ON c.oid = i.indexrelid
        JOIN pg_am am ON am.oid = c.relam
        CROSS JOIN LATERAL unnest(c.reloptions) AS opts(opt)
        WHERE i.indrelid = target_rel
          AND i.indisvalid AND i.indisready AND i.indpred IS NULL
          AND am.amname = 'bm25' AND 'key_field=id' = ANY(c.reloptions)
          AND pg_get_indexdef(i.indexrelid) LIKE '%(id, knowledge_base_id, content, knowledge_id, chunk_id)%'
          AND starts_with(opt, 'text_fields=')
        ORDER BY c.relname = 'embeddings_search_idx' DESC, c.relname
        LIMIT 1;
    BEGIN
        content_tokenizer := text_fields_option::jsonb #>> '{content,tokenizer,type}';
    EXCEPTION WHEN data_exception THEN
        RAISE EXCEPTION '[000191] malformed text_fields JSON in embeddings_search_idx';
    END;
    IF content_tokenizer IS DISTINCT FROM 'chinese_lindera' THEN
        RAISE EXCEPTION '[000191] invalid or incompatible embeddings_search_idx: expected chinese_lindera for content';
    END IF;
END $$;
