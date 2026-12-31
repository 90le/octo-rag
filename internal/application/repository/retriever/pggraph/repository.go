// Package pggraph stores knowledge graphs in the application's SQL database.
package pggraph

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Repository implements both graph APIs over PostgreSQL or SQLite.
type Repository struct{ db *gorm.DB }

var (
	_ interfaces.RetrieveGraphRepository = (*Repository)(nil)
	_ interfaces.GraphSearchRepository   = (*Repository)(nil)
)

// New creates a graph repository sharing the application's connection pool.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// CanonicalName is the per-KB entity key used by extraction and backfill.
func CanonicalName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// EvidenceChunks returns the common source chunks of an extracted edge.
// Legacy edges without a common chunk have document-level provenance only.
func EvidenceChunks(a, b []string) []string {
	seen := make(map[string]bool, len(a))
	for _, id := range a {
		if id != "" {
			seen[id] = true
		}
	}
	var out []string
	for _, id := range b {
		if seen[id] {
			out = append(out, id)
			delete(seen, id)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// Lock one KB for writes so pruning cannot race an upsert on a shared entity.
// KB deletion can run after the KB itself has been soft-deleted.
func owner(tx *gorm.DB, kb string, live bool) (uint64, error) {
	if kb == "" {
		return 0, errors.New("missing graph knowledge base")
	}
	var row struct{ TenantID uint64 }
	q := tx.Table("knowledge_bases").Select("tenant_id").Where("id = ?", kb)
	if live {
		q = q.Where("deleted_at IS NULL")
	}
	if tx.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := q.Take(&row).Error
	return row.TenantID, err
}

// AddGraph persists all extractions for a document in a single transaction.
func (r *Repository) AddGraph(ctx context.Context, ns types.NameSpace, graphs []*types.GraphData) error {
	_, err := r.add(ctx, ns, graphs, false, nil)
	return err
}

// AddGraphForChunk additionally verifies that the model input is still current.
// A false result with no error means an edit, cancellation or deletion superseded this job.
func (r *Repository) AddGraphForChunk(ctx context.Context, chunk *types.Chunk, graph *types.GraphData) (bool, error) {
	ns := types.NameSpace{KnowledgeBase: chunk.KnowledgeBaseID, Knowledge: chunk.KnowledgeID}
	return r.add(ctx, ns, []*types.GraphData{graph}, false, chunk)
}

// ImportLegacyGraph binds Neo4j evidence to initial parse revision zero.
// Relationships and multi-chunk attributes lack exact chunk provenance.
func (r *Repository) ImportLegacyGraph(ctx context.Context, ns types.NameSpace, g *types.GraphData) error {
	_, err := r.add(ctx, ns, []*types.GraphData{g}, true, nil)
	return err
}

type mention struct {
	name       string
	attributes []string
}

type edgeKey struct{ source, target, kind string }

type graphBatch struct {
	mentions map[string]map[string]*mention
	edges    map[edgeKey]map[string]bool
	chunkIDs map[string]bool
}

// Merge aliases only within this call. A subsequent extraction replaces the
// old attributes rather than accumulating facts from previous revisions.
func (b *graphBatch) merge(key, chunk, name string, attrs []string) {
	if b.mentions[key] == nil {
		b.mentions[key] = map[string]*mention{}
	}
	m := b.mentions[key][chunk]
	if m == nil {
		m = &mention{name: name}
		b.mentions[key][chunk] = m
	}
	for _, a := range attrs {
		if !slices.Contains(m.attributes, a) {
			m.attributes = append(m.attributes, a)
		}
	}
}

func prepareBatch(graphs []*types.GraphData, legacy bool) graphBatch {
	b := graphBatch{mentions: map[string]map[string]*mention{}, edges: map[edgeKey]map[string]bool{}, chunkIDs: map[string]bool{}}
	for _, g := range graphs {
		if g == nil {
			continue
		}
		// Only co-mentions within this extraction can support its edges.
		chunks := map[string][]string{}
		for _, n := range g.Node {
			if n == nil {
				continue
			}
			name := strings.TrimSpace(n.Name)
			key := CanonicalName(name)
			if key == "" {
				continue
			}
			refs := map[string]bool{}
			for _, id := range n.Chunks {
				if id != "" {
					refs[id] = true
				}
			}
			attrs := n.Attributes
			if legacy && len(refs) > 1 && len(attrs) > 0 {
				b.merge(key, "", "", attrs)
				attrs = nil
			}
			for id := range refs {
				b.chunkIDs[id] = true
				b.merge(key, id, name, attrs)
				chunks[key] = append(chunks[key], id)
			}
		}
		for _, e := range g.Relation {
			if e == nil || strings.TrimSpace(e.Type) == "" {
				continue
			}
			key := edgeKey{CanonicalName(e.Node1), CanonicalName(e.Node2), e.Type}
			a, c := chunks[key.source], chunks[key.target]
			if len(a) == 0 || len(c) == 0 {
				continue
			}
			if b.edges[key] == nil {
				b.edges[key] = map[string]bool{}
			}
			if legacy {
				b.edges[key][""] = true
				continue
			}
			for _, id := range EvidenceChunks(a, c) {
				b.edges[key][id] = true
			}
		}
	}
	return b
}

func (r *Repository) add(ctx context.Context, ns types.NameSpace, graphs []*types.GraphData, legacy bool, expected *types.Chunk) (bool, error) {
	if ns.Knowledge == "" {
		return false, errors.New("missing graph document")
	}
	b := prepareBatch(graphs, legacy)
	if expected != nil {
		b.chunkIDs[expected.ID] = true
	}
	current := true
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tenant, err := owner(tx, ns.KnowledgeBase, true)
		if err != nil {
			return err
		}
		// DelGraph takes the same KB lock. Check after acquiring it: chunks
		// may still exist after deletion has already removed graph evidence.
		var writable bool
		if err := tx.Raw(`SELECT EXISTS (
 SELECT 1 FROM knowledges WHERE id=? AND tenant_id=? AND knowledge_base_id=?
 AND deleted_at IS NULL AND parse_status NOT IN (?,?))`,
			ns.Knowledge, tenant, ns.KnowledgeBase, types.ParseStatusDeleting, types.ParseStatusCancelled,
		).Row().Scan(&writable); err != nil {
			return err
		}
		if !writable {
			current = false
			return nil
		}
		var revisions map[string]int
		if !legacy {
			revisions, err = chunkRevisions(tx, ns, tenant, slices.Sorted(maps.Keys(b.chunkIDs)))
			if err != nil {
				return err
			}
			if expected != nil {
				v, exists := revisions[expected.ID]
				if !exists || v != expected.ContentRevision {
					current = false
					return nil
				}
			}
			if err := removeStaleEdges(tx, ns, revisions); err != nil {
				return err
			}
		}
		return b.write(tx, ns, tenant, revisions)
	})
	return current && err == nil, err
}

func chunkRevisions(tx *gorm.DB, ns types.NameSpace, tenant uint64, ids []string) (map[string]int, error) {
	revs := make(map[string]int, len(ids))
	for batch := range slices.Chunk(ids, 500) {
		var rows []struct {
			ID              string
			ContentRevision int
		}
		err := tx.Table("chunks").Select("id,content_revision").
			Where("tenant_id=? AND knowledge_base_id=? AND knowledge_id=? AND deleted_at IS NULL AND id IN ?", tenant, ns.KnowledgeBase, ns.Knowledge, batch).
			Find(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			revs[row.ID] = row.ContentRevision
		}
	}
	return revs, nil
}

// Updating both endpoints must not reactivate a relation which the new text
// no longer supports. Remove only evidence tied to superseded endpoint rows.
func removeStaleEdges(tx *gorm.DB, ns types.NameSpace, revs map[string]int) error {
	var edited []string
	for id, v := range revs {
		if v > 0 {
			edited = append(edited, id)
		}
	}
	for batch := range slices.Chunk(edited, 500) {
		err := tx.Exec(`DELETE FROM graph_relation_evidence
 WHERE knowledge_base_id=? AND knowledge_id=? AND chunk_id IN ?
 AND EXISTS (SELECT 1 FROM graph_relations r
 JOIN graph_entity_mentions m ON m.entity_id IN (r.source_entity_id,r.target_entity_id)
 JOIN chunks c ON c.id=m.chunk_id AND c.knowledge_id=m.knowledge_id AND c.knowledge_base_id=m.knowledge_base_id
 WHERE r.id=graph_relation_evidence.relation_id AND m.knowledge_id=graph_relation_evidence.knowledge_id
 AND m.chunk_id=graph_relation_evidence.chunk_id AND m.chunk_content_revision<>c.content_revision)`, ns.KnowledgeBase, ns.Knowledge, batch).Error
		if err != nil {
			return err
		}
	}
	return nil
}

func (b graphBatch) write(tx *gorm.DB, ns types.NameSpace, tenant uint64, revs map[string]int) error {
	links := make(map[string]string, len(b.mentions))
	if len(b.mentions) > 0 {
		exists, err := fusionTableExists(tx, "wiki_pages")
		if err != nil {
			return err
		}
		if exists {
			if err := lockFusion(tx, ns.KnowledgeBase); err != nil {
				return err
			}
			for key := range b.mentions {
				links[key] = ""
			}
			if err := wikiWinners(tx, tenant, ns.KnowledgeBase, links); err != nil {
				return err
			}
		}
	}
	ids := map[string]string{}
	for key, mentions := range b.mentions {
		var name, id string
		for _, m := range mentions {
			if m.name != "" && (name == "" || m.name < name) {
				name = m.name
			}
		}
		err := tx.Raw(`INSERT INTO graph_entities(id,tenant_id,knowledge_base_id,name,canonical_name,wiki_page_id)
 VALUES(?,?,?,?,?,NULLIF(?,'')) ON CONFLICT (knowledge_base_id,canonical_name)
 DO UPDATE SET updated_at=CURRENT_TIMESTAMP,wiki_page_id=excluded.wiki_page_id RETURNING id`,
			uuid.NewString(), tenant, ns.KnowledgeBase, name, key, links[key]).Row().Scan(&id)
		if err != nil {
			return err
		}
		ids[key] = id
		for chunk, m := range mentions {
			attrs, err := json.Marshal(append([]string{}, m.attributes...))
			if err != nil {
				return err
			}
			if err = tx.Exec(`INSERT INTO graph_entity_mentions
 (entity_id,knowledge_base_id,knowledge_id,chunk_id,entity_name,chunk_content_revision,attributes)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(entity_id,knowledge_id,chunk_id)
 DO UPDATE SET attributes=excluded.attributes,entity_name=excluded.entity_name,
 chunk_content_revision=excluded.chunk_content_revision`, id, ns.KnowledgeBase, ns.Knowledge, chunk, m.name, revs[chunk], string(attrs)).Error; err != nil {
				return err
			}
		}
	}
	for edge, evidence := range b.edges {
		var id string
		err := tx.Raw(`INSERT INTO graph_relations(id,tenant_id,knowledge_base_id,source_entity_id,target_entity_id,relation_type)
 VALUES(?,?,?,?,?,?) ON CONFLICT(knowledge_base_id,source_entity_id,target_entity_id,relation_type)
 DO UPDATE SET updated_at=CURRENT_TIMESTAMP RETURNING id`,
			uuid.NewString(), tenant, ns.KnowledgeBase, ids[edge.source], ids[edge.target], edge.kind).Row().Scan(&id)
		if err != nil {
			return err
		}
		for chunk := range evidence {
			if err = tx.Exec(`INSERT INTO graph_relation_evidence(relation_id,knowledge_base_id,knowledge_id,chunk_id)
 VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, id, ns.KnowledgeBase, ns.Knowledge, chunk).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// DelGraph removes the selected provenance before collecting unreferenced rows.
func (r *Repository) DelGraph(ctx context.Context, scopes []types.NameSpace) error {
	byKB := map[string]map[string]bool{}
	for _, ns := range scopes {
		if byKB[ns.KnowledgeBase] == nil {
			byKB[ns.KnowledgeBase] = map[string]bool{}
		}
		byKB[ns.KnowledgeBase][ns.Knowledge] = true
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, kb := range slices.Sorted(maps.Keys(byKB)) {
			if _, err := owner(tx, kb, false); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			docs := byKB[kb]
			ids := slices.Sorted(maps.Keys(docs))
			for _, table := range []string{"graph_relation_evidence", "graph_entity_mentions"} {
				if docs[""] {
					if err := tx.Table(table).Where("knowledge_base_id=?", kb).Delete(nil).Error; err != nil {
						return err
					}
					continue
				}
				for batch := range slices.Chunk(ids, 500) {
					if err := tx.Table(table).Where("knowledge_base_id=? AND knowledge_id IN ?", kb, batch).Delete(nil).Error; err != nil {
						return err
					}
				}
			}
			if err := pruneGraph(tx, kb); err != nil {
				return err
			}
		}
		return nil
	})
}

func pruneGraph(tx *gorm.DB, kb string) error {
	for _, stmt := range []string{
		`DELETE FROM graph_relations WHERE knowledge_base_id=? AND NOT EXISTS
 (SELECT 1 FROM graph_relation_evidence WHERE relation_id=graph_relations.id)`,
		`DELETE FROM graph_entities WHERE knowledge_base_id=? AND NOT EXISTS
 (SELECT 1 FROM graph_entity_mentions WHERE entity_id=graph_entities.id)`,
	} {
		if err := tx.Exec(stmt, kb).Error; err != nil {
			return err
		}
	}
	return nil
}

// DelGraphByChunkIDs retires only the specified provenance under the same
// KB lock used by extraction and whole-document deletion.
func (r *Repository) DelGraphByChunkIDs(ctx context.Context, ns types.NameSpace, chunkIDs []string, includeLegacyDocRows bool) error {
	ids := make([]string, 0, len(chunkIDs)+1)
	for _, id := range chunkIDs {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if includeLegacyDocRows {
		ids = append(ids, "")
	}
	if len(ids) == 0 {
		return nil
	}
	if ns.Knowledge == "" {
		return errors.New("missing graph knowledge")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := owner(tx, ns.KnowledgeBase, false); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		for _, table := range []string{"graph_relation_evidence", "graph_entity_mentions"} {
			for batch := range slices.Chunk(ids, 500) {
				if err := tx.Table(table).Where("knowledge_base_id=? AND knowledge_id=? AND chunk_id IN ?", ns.KnowledgeBase, ns.Knowledge, batch).Delete(nil).Error; err != nil {
					return err
				}
			}
		}
		return pruneGraph(tx, ns.KnowledgeBase)
	})
}
