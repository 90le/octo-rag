-- Additive only. Existing application images do not access these tables.
CREATE TABLE graph_entities (
    id TEXT PRIMARY KEY NOT NULL,
    tenant_id BIGINT NOT NULL,
    knowledge_base_id TEXT NOT NULL,
    name TEXT NOT NULL,
    canonical_name TEXT NOT NULL,
    entity_type TEXT NOT NULL DEFAULT '',
    attributes TEXT NOT NULL DEFAULT '[]',
    wiki_page_id TEXT,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (knowledge_base_id, canonical_name)
);
CREATE INDEX graph_entities_owner ON graph_entities (tenant_id, knowledge_base_id);
CREATE INDEX graph_entities_name ON graph_entities (name);

CREATE TABLE graph_entity_mentions (
    entity_id TEXT NOT NULL REFERENCES graph_entities(id) ON DELETE CASCADE,
    knowledge_base_id TEXT NOT NULL,
    knowledge_id TEXT NOT NULL,
    chunk_id TEXT NOT NULL,
    entity_name TEXT NOT NULL DEFAULT '',
    chunk_content_revision INTEGER NOT NULL DEFAULT 0,
    attributes TEXT NOT NULL DEFAULT '[]',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (entity_id, knowledge_id, chunk_id)
);
CREATE INDEX graph_mentions_document ON graph_entity_mentions (knowledge_base_id, knowledge_id);
CREATE INDEX graph_mentions_knowledge ON graph_entity_mentions (knowledge_id);

CREATE TABLE graph_relations (
    id TEXT PRIMARY KEY NOT NULL,
    tenant_id BIGINT NOT NULL,
    knowledge_base_id TEXT NOT NULL,
    source_entity_id TEXT NOT NULL REFERENCES graph_entities(id) ON DELETE CASCADE,
    target_entity_id TEXT NOT NULL REFERENCES graph_entities(id) ON DELETE CASCADE,
    relation_type TEXT NOT NULL,
    weight DOUBLE PRECISION NOT NULL DEFAULT 1.0,
    attributes TEXT NOT NULL DEFAULT '{}',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (knowledge_base_id, source_entity_id, target_entity_id, relation_type)
);
CREATE INDEX graph_relations_source ON graph_relations (knowledge_base_id, source_entity_id);
CREATE INDEX graph_relations_target ON graph_relations (knowledge_base_id, target_entity_id);
CREATE INDEX graph_relations_type ON graph_relations (knowledge_base_id, relation_type);

CREATE TABLE graph_relation_evidence (
    relation_id TEXT NOT NULL REFERENCES graph_relations(id) ON DELETE CASCADE,
    knowledge_base_id TEXT NOT NULL,
    knowledge_id TEXT NOT NULL,
    chunk_id TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (relation_id, knowledge_id, chunk_id)
);
CREATE INDEX graph_evidence_document ON graph_relation_evidence (knowledge_base_id, knowledge_id);
