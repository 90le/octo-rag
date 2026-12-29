package pggraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

var _ types.GraphWikiFusionRepository = (*Repository)(nil)

// Isolated Wiki and graph fixtures can legitimately lack the other table.
// A failed catalog query, however, must abort the write.
func fusionTableExists(tx *gorm.DB, table string) (bool, error) {
	query := "SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)"
	if tx.Name() == "postgres" {
		query = "SELECT to_regclass(?) IS NOT NULL"
	}
	var exists bool
	err := tx.Raw(query, table).Row().Scan(&exists)
	return exists, err
}

// HasGraphEntities determines whether Wiki writes need a fusion transaction.
func HasGraphEntities(db *gorm.DB) (bool, error) { return fusionTableExists(db, "graph_entities") }

// Serialize the lookup and assignment with competing Wiki and graph writes.
// Wiki creates already hold SHARE on the KB, so upgrading that row lock here
// would deadlock concurrent creates. SQLite serializes writers itself.
func lockFusion(tx *gorm.DB, kb string) error {
	if tx.Name() != "postgres" {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "graph-wiki:"+kb).Error
}

const liveWiki = "w.deleted_at IS NULL AND w.status='published' AND w.slug<>'index' AND w.page_type<>'index'"

// Keep the four indexed predicates separate. Even Unicode fallback rows
// must match a requested rune length, since Go's simple case mapping keeps
// one rune per input rune. These expressions mirror migrations 193 and 109.
func wikiCandidateQuery(postgres bool) string {
	const base = `SELECT w.id,w.title,w.slug,
 CASE w.page_type WHEN 'entity' THEN 0 WHEN 'concept' THEN 1 WHEN 'summary' THEN 2 ELSE 3 END
 FROM wiki_pages w WHERE w.tenant_id=? AND w.knowledge_base_id=? AND ` + liveWiki + " AND "
	exact := `lower(trim(w.%[1]s, ' ' || char(9,13,10))) IN (SELECT value FROM json_each(?))`
	fallback := `w.%[1]s GLOB '*[^ -~一-鿿]*' AND
 length(trim(w.%[1]s, char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288))) IN (SELECT length(value) FROM json_each(?))`
	if postgres {
		// Materialize the key array once. An IN subquery can become a hash
		// semi-join with a full scan of the Wiki for each field on PostgreSQL.
		exact = `lower(btrim(w.%[1]s, E' \t\r\n')) = ANY(ARRAY(SELECT jsonb_array_elements_text(CAST(? AS jsonb))))`
		fallback = `w.%[1]s COLLATE "C" ~ '[^ -~一-鿿]' AND
 length(btrim(w.%[1]s, E' \t\r\n\013\014\u0085\u00A0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u2028\u2029\u202F\u205F\u3000')) = ANY(ARRAY(SELECT length(value) FROM jsonb_array_elements_text(CAST(? AS jsonb))))`
	}
	var queries []string
	for _, field := range []string{"title", "slug"} {
		queries = append(queries, base+fmt.Sprintf(exact, field), base+fmt.Sprintf(fallback, field))
	}
	return strings.Join(queries, " UNION ALL ")
}

func wikiWinners(tx *gorm.DB, tenant uint64, kb string, keys map[string]string) error {
	raw, err := json.Marshal(slices.Collect(maps.Keys(keys)))
	if err != nil {
		return err
	}
	args := slices.Repeat([]any{tenant, kb, string(raw)}, 4)
	rows, err := tx.Raw(wikiCandidateQuery(tx.Name() == "postgres"), args...).Rows()
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	ranks := make(map[string]int, len(keys))
	for rows.Next() {
		var id, title, slug string
		var rank int
		if err := rows.Scan(&id, &title, &slug, &rank); err != nil {
			return err
		}
		for _, key := range []string{CanonicalName(title), CanonicalName(slug)} {
			if old, needed := keys[key]; needed && (old == "" || rank < ranks[key] || (rank == ranks[key] && id < old)) {
				keys[key] = id
				ranks[key] = rank
			}
		}
	}
	return rows.Err()
}

// SyncWikiPageLink runs after a page mutation, on its transaction. Reload the
// persisted identity: metadata-only updates may carry an obsolete title/slug.
// Old links cover renamed keys as well as unpublished or soft-deleted pages.
func SyncWikiPageLink(tx *gorm.DB, pageID string) error {
	if ok, err := HasGraphEntities(tx); err != nil || !ok {
		return err
	}
	var page types.WikiPage
	if err := tx.Unscoped().Select("tenant_id,knowledge_base_id,title,slug").Where("id=?", pageID).Take(&page).Error; err != nil {
		return err
	}
	kb, tenant := page.KnowledgeBaseID, page.TenantID
	if err := lockFusion(tx, kb); err != nil {
		return err
	}
	var entities []struct{ CanonicalName, WikiPageID string }
	if err := tx.Raw(`SELECT canonical_name,COALESCE(wiki_page_id,'') AS wiki_page_id FROM graph_entities
 WHERE tenant_id=? AND knowledge_base_id=? AND (wiki_page_id=? OR canonical_name IN (?,?))`,
		tenant, kb, pageID, CanonicalName(page.Title), CanonicalName(page.Slug)).Scan(&entities).Error; err != nil || len(entities) == 0 {
		return err
	}
	keys := make(map[string]string, len(entities))
	for _, e := range entities {
		keys[e.CanonicalName] = ""
	}
	if err := wikiWinners(tx, tenant, kb, keys); err != nil {
		return err
	}
	for _, e := range entities {
		if best := keys[e.CanonicalName]; best != e.WikiPageID {
			if err := tx.Exec(`UPDATE graph_entities SET wiki_page_id=NULLIF(?,'')
 WHERE tenant_id=? AND knowledge_base_id=? AND canonical_name=?`, best, tenant, kb, e.CanonicalName).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// ClearWikiPageLinks runs after a tenant-scoped whole-KB soft delete.
func ClearWikiPageLinks(tx *gorm.DB, tenant uint64, kb string) error {
	if ok, err := HasGraphEntities(tx); err != nil || !ok {
		return err
	}
	if err := lockFusion(tx, kb); err != nil {
		return err
	}
	return tx.Exec(`UPDATE graph_entities SET wiki_page_id=NULL WHERE tenant_id=? AND knowledge_base_id=?
 AND wiki_page_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM wiki_pages w
 WHERE w.id=graph_entities.wiki_page_id AND w.tenant_id=graph_entities.tenant_id
 AND w.knowledge_base_id=graph_entities.knowledge_base_id AND `+liveWiki+")", tenant, kb).Error
}

func fusionLimit(n int) int {
	if n <= 0 || n > 10 {
		return 10
	}
	return n
}

const linkedNodes = ` FROM nodes n JOIN graph_entities e ON e.id=n.eid AND e.tenant_id=n.tenant_id
 AND e.knowledge_base_id=n.knowledge_base_id
 JOIN wiki_pages w ON w.id=e.wiki_page_id AND w.knowledge_base_id=e.knowledge_base_id
 AND w.tenant_id=e.tenant_id AND ` + liveWiki

// WikiSeedNodes uses the same term match and document-scoped visibility as
// traversal, without requiring a relation. The caller rechecks these chunks
// alongside the traversal evidence before resolving any page metadata.
func (r *Repository) WikiSeedNodes(ctx context.Context, ns types.NameSpace, terms []string) ([]*types.GraphNode, bool, error) {
	if len(terms) == 0 {
		return nil, false, nil
	}
	raw, err := json.Marshal(terms)
	if err != nil {
		return nil, false, err
	}
	var graph types.GraphData
	var more bool
	err = r.read(ctx, ns, nil, func(tx *gorm.DB, s scope) error {
		query := s.sql + `, terms AS (` + s.list() + `),
 matched AS (SELECT eid,doc,MIN(CASE WHEN name IN (SELECT value FROM terms) THEN 0 ELSE 1 END) AS priority
 FROM mentions WHERE EXISTS (SELECT 1 FROM terms WHERE value<>'' AND ` + s.contains("name", "value") + `)
 GROUP BY eid,doc)
 SELECT n.uid` + linkedNodes + ` JOIN matched m ON m.eid=n.eid AND m.doc=n.doc
 ORDER BY m.priority,length(n.name),n.name,n.uid LIMIT ?`
		var ids []string
		if err := tx.Raw(query, append(s.args, string(raw), types.GraphSearchMaxSeeds+1)...).Scan(&ids).Error; err != nil {
			return err
		}
		if len(ids) > types.GraphSearchMaxSeeds {
			more = true
			ids = ids[:types.GraphSearchMaxSeeds]
		}
		return hydrate(tx, s, &graph, ids, true)
	})
	if err != nil {
		return nil, false, err
	}
	return graph.Node, more, nil
}

// LinkedWikiPagesForEntities accepts document-scoped node UIDs, never bare entity IDs.
func (r *Repository) LinkedWikiPagesForEntities(ctx context.Context, ns types.NameSpace, uids []string, limit int) ([]types.GraphWikiPageLink, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(uids)
	if err != nil {
		return nil, err
	}
	// A document-scoped UID maps to at most one page. An unbounded request
	// therefore has a natural upper bound and needs no pre-authorization cap.
	if limit <= 0 || limit > len(uids) {
		limit = len(uids)
	}
	var links []types.GraphWikiPageLink
	err = r.read(ctx, ns, nil, func(tx *gorm.DB, s scope) error {
		// Select the first visible mention of the actual display name. Keep
		// the page limit independent of the number of matched entities.
		query := s.sql + `, matches AS (
 SELECT w.id,n.name,m.chunk_id,m.chunk_content_revision,
 row_number() OVER (PARTITION BY w.id,n.name ORDER BY m.chunk_id,n.uid) AS seq` + linkedNodes + `
 JOIN mentions m ON m.eid=n.eid AND m.doc=n.doc AND m.name=n.name
 WHERE n.uid IN (` + s.list() + `)
 ), pages AS (
 SELECT DISTINCT id FROM matches ORDER BY id LIMIT ?
 )
 SELECT w.id AS page_id,w.tenant_id,w.knowledge_base_id,w.status,w.slug,w.title,w.page_type,
 w.summary,w.source_refs,w.updated_at,w.version,m.name AS entity_name,m.chunk_id,m.chunk_content_revision
 FROM pages p JOIN wiki_pages w ON w.id=p.id JOIN matches m ON m.id=p.id AND m.seq=1
 ORDER BY w.id,m.name`
		var rows []struct {
			types.GraphWikiPageLink
			EntityName, ChunkID  string
			ChunkContentRevision int
		}
		if err := tx.Raw(query, append(s.args, string(raw), limit)...).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if len(links) == 0 || links[len(links)-1].PageID != row.PageID {
				row.MentionProofs = make(map[string]types.GraphWikiProof)
				links = append(links, row.GraphWikiPageLink)
			}
			link := &links[len(links)-1]
			link.MatchedEntities = append(link.MatchedEntities, row.EntityName)
			link.MentionProofs[row.EntityName] = types.GraphWikiProof{ChunkID: row.ChunkID, ContentRevision: row.ChunkContentRevision}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return links, nil
}

// WikiPageContents checks the candidate snapshot again before binding
// evidence. Metadata-only edits can change source scope without a version bump.
func (r *Repository) WikiPageContents(ctx context.Context, pages []types.GraphWikiPageLink) (map[string]string, error) {
	if len(pages) == 0 {
		return nil, nil
	}
	if len(pages) > 5 {
		return nil, errors.New("too many Wiki pages for graph display")
	}
	expected := make(map[string]types.GraphWikiPageLink, len(pages))
	var where []string
	var args []any
	for _, p := range pages {
		expected[p.PageID] = p
		where = append(where, "(w.id=? AND w.tenant_id=? AND w.knowledge_base_id=? AND w.version=?)")
		args = append(args, p.PageID, p.TenantID, p.KnowledgeBaseID, p.Version)
	}
	var rows []types.GraphWikiPageLink
	query := `SELECT w.id AS page_id,w.title,w.slug,w.page_type,w.summary,w.source_refs,w.updated_at,w.content
 FROM wiki_pages w WHERE ` + liveWiki + " AND (" + strings.Join(where, " OR ") + ")"
	if err := r.db.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]string, len(rows))
	for _, row := range rows {
		p := expected[row.PageID]
		if p.Slug == row.Slug && p.Title == row.Title && p.PageType == row.PageType && p.Summary == row.Summary &&
			p.UpdatedAt.Equal(row.UpdatedAt) && slices.Equal(p.SourceRefs, row.SourceRefs) {
			result[row.PageID] = row.Content
		}
	}
	return result, nil
}

// RelationsForWikiPage selects only direct, proven edges of visible page nodes.
// The live page check, edges, endpoint names and evidence share one snapshot.
func (r *Repository) RelationsForWikiPage(ctx context.Context, ns types.NameSpace, pageID string, limit int) (*types.GraphData, bool, error) {
	graph, _, more, err := r.RelationsForWikiPageWithEvidence(ctx, ns, pageID, limit)
	return graph, more, err
}

// RelationsForWikiPageWithEvidence binds one actual witness per edge to the
// snapshot. Prefer a direct chunk over a legacy document-level witness.
func (r *Repository) RelationsForWikiPageWithEvidence(ctx context.Context, ns types.NameSpace, pageID string, limit int) (*types.GraphData, map[string]types.GraphWikiProof, bool, error) {
	out := &types.GraphSearchCandidates{Graph: &types.GraphData{}}
	// Only a negative answer is authoritative here. Recheck positive hits with
	// the tenant, publication and visibility predicates inside the snapshot.
	var linked bool
	err := r.db.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM graph_entities
 WHERE knowledge_base_id=? AND wiki_page_id=?)`, ns.KnowledgeBase, pageID).Row().Scan(&linked)
	if err != nil || !linked {
		return out.Graph, nil, false, err
	}
	proofs := make(map[string]types.GraphWikiProof)
	limit = fusionLimit(limit)
	truncated := false
	err = r.read(ctx, ns, nil, func(tx *gorm.DB, s scope) error {
		var live bool
		if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM wiki_pages w WHERE w.id=? AND w.knowledge_base_id=? AND `+liveWiki+")", pageID, ns.KnowledgeBase).Row().Scan(&live); err != nil || !live {
			return err
		}
		// Rank logical facts before the display limit. Keep a separate overflow
		// signal even when no matching edge has displayable fields.
		query := s.sql + `, anchors AS MATERIALIZED (
 SELECT n.uid,n.eid,row_number() OVER (ORDER BY n.uid) AS pos` + linkedNodes + ` WHERE w.id=?
 )` + fusionEdges(`(r.source_entity_id IN (SELECT eid FROM anchors) OR r.target_entity_id IN (SELECT eid FROM anchors))`) + `,
 matched AS MATERIALIZED (
 SELECT e.*,sn.name AS source_name,tn.name AS target_name,
 CASE WHEN a.pos IS NULL OR b.pos<a.pos THEN b.pos ELSE a.pos END AS pos,
 (length(sn.name)<=512 AND length(tn.name)<=512 AND length(e.kind)<=128) AS fits
 FROM edges e JOIN nodes sn ON sn.uid=e.sid JOIN nodes tn ON tn.uid=e.tid
 LEFT JOIN anchors a ON a.uid=e.sid LEFT JOIN anchors b ON b.uid=e.tid
 WHERE a.pos IS NOT NULL OR b.pos IS NOT NULL
 ), ranked AS (
 SELECT *,row_number() OVER (PARTITION BY source_name,kind,target_name
 ORDER BY pos,rid,doc,CASE WHEN chunk_id='' THEN 1 ELSE 0 END,chunk_id) AS seq
 FROM matched WHERE fits
 ), chosen AS (
 SELECT * FROM ranked WHERE seq=1 ORDER BY pos,rid,doc LIMIT ?
 )
 SELECT e.rid||':'||e.doc AS id,e.sid AS source,e.tid AS target,e.kind,e.chunk_id,e.content_revision,
 flags.overflow FROM (SELECT EXISTS (SELECT 1 FROM matched WHERE NOT fits) AS overflow) flags
 LEFT JOIN chosen e ON true ORDER BY e.pos,e.rid,e.doc`
		var rows []struct {
			ID, Source, Target, Kind string
			types.GraphWikiProof
			Overflow bool
		}
		if err := tx.Raw(query, append(s.args, pageID, ns.KnowledgeBase, limit+1)...).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			truncated = rows[0].Overflow
		}
		if len(rows) > limit {
			truncated = true
			rows = rows[:limit]
		}
		edges := make([]candidate, 0, len(rows))
		for _, row := range rows {
			if row.ID == "" {
				continue
			}
			edges = append(edges, candidate{ID: row.ID, Source: row.Source, Target: row.Target, Kind: row.Kind})
			proofs[row.ID] = row.GraphWikiProof
		}
		return expand(tx, s, out, nil, edges, false)
	})
	if err != nil {
		return nil, nil, false, err
	}
	return out.Graph, proofs, truncated, nil
}

// fusionEdges uses the authorized mentions from read. A direct witness
// requires both endpoints in that exact chunk. A legacy document-level
// witness requires all real mentions of both endpoints at revision zero.
func fusionEdges(filter string) string {
	return `, selected_edges AS MATERIALIZED (
 SELECT v.chunk_id,r.id AS rid,r.relation_type AS kind,v.knowledge_id AS doc,
 r.source_entity_id AS src,r.target_entity_id AS dst,r.tenant_id,r.knowledge_base_id
 FROM graph_relations r JOIN graph_relation_evidence v ON r.id=v.relation_id
 AND r.knowledge_base_id=v.knowledge_base_id WHERE r.knowledge_base_id=? AND ` + filter + `
 ), proof AS MATERIALIZED (
 SELECT eid,doc,tenant_id,knowledge_base_id,chunk_id,chunk_content_revision FROM mentions
 UNION ALL
 SELECT eid,doc,tenant_id,knowledge_base_id,'',0 FROM mentions
 WHERE doc IN (SELECT doc FROM selected_edges WHERE chunk_id='')
 GROUP BY eid,doc,tenant_id,knowledge_base_id
 HAVING MAX(chunk_content_revision)=0 AND count(*)=(SELECT count(*) FROM graph_entity_mentions m
 WHERE m.entity_id=mentions.eid AND m.knowledge_id=mentions.doc AND m.chunk_id<>'')
 ), from_source AS MATERIALIZED (
 SELECT e.*,a.chunk_content_revision AS content_revision
 FROM selected_edges e JOIN proof a ON a.eid=e.src AND a.doc=e.doc AND a.chunk_id=e.chunk_id
 AND a.tenant_id=e.tenant_id AND a.knowledge_base_id=e.knowledge_base_id
 ), edges AS (
 SELECT e.*,e.src||':'||e.doc AS sid,e.dst||':'||e.doc AS tid
 FROM from_source e JOIN proof b ON b.eid=e.dst AND b.doc=e.doc AND b.chunk_id=e.chunk_id
 AND b.tenant_id=e.tenant_id AND b.knowledge_base_id=e.knowledge_base_id
 )`
}

// GraphRelationProofs resolves real relation witnesses, not incidental
// co-mentions of the same two entities. Missing or stale edges have no proof.
func (r *Repository) GraphRelationProofs(ctx context.Context, ns types.NameSpace, ids []string) (map[string]types.GraphWikiProof, error) {
	proofs := make(map[string]types.GraphWikiProof, len(ids))
	if len(ids) == 0 {
		return proofs, nil
	}
	var physical []string
	for _, id := range ids {
		rid, _, _ := strings.Cut(id, ":")
		physical = append(physical, rid)
	}
	err := r.read(ctx, ns, nil, func(tx *gorm.DB, s scope) error {
		rawIDs, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		rawPhysical, err := json.Marshal(physical)
		if err != nil {
			return err
		}
		query := s.sql + fusionEdges("r.id IN ("+s.list()+") AND r.id||':'||v.knowledge_id IN ("+s.list()+")") + `,
 ranked AS (SELECT *,row_number() OVER (PARTITION BY rid,doc
 ORDER BY CASE WHEN chunk_id='' THEN 1 ELSE 0 END,chunk_id) AS seq FROM edges)
 SELECT rid||':'||doc AS id,chunk_id,content_revision FROM ranked WHERE seq=1`
		var rows []struct {
			ID string
			types.GraphWikiProof
		}
		if err := tx.Raw(query, append(s.args, ns.KnowledgeBase, string(rawPhysical), string(rawIDs))...).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			proofs[row.ID] = row.GraphWikiProof
		}
		return nil
	})
	return proofs, err
}
