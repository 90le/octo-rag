package pggraph

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

// A single snapshot covers publication decisions, traversal and hydration.
// The publication check and the graph use the very same candidate documents.
func (r *Repository) read(ctx context.Context, ns types.NameSpace, docs []string, fn func(*gorm.DB, scope) error) error {
	if ns.KnowledgeBase == "" {
		return errors.New("missing graph knowledge base")
	}
	ctx, cancel := context.WithTimeout(ctx, types.GraphSearchTimeout)
	defer cancel()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		s := scope{postgres: tx.Name() == "postgres"}
		grants, _ := types.GraphSearchScopeFromContext(ctx)
		source, args, err := s.visibleSource(ns, docs, grants)
		if err != nil {
			return err
		}
		var denied []string
		rows, err := s.publicationQuery(tx, source, args).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var doc types.Knowledge
			if err := tx.ScanRows(rows, &doc); err != nil {
				return err
			}
			if !types.IsPublishedKnowledgeForAnswer(&doc) {
				denied = append(denied, doc.ID)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(denied) > 0 {
			data, err := json.Marshal(denied)
			if err != nil {
				return err
			}
			s.denied = string(data)
		}
		s.sql, s.args = s.visibleNodes("")
		s.tx = tx
		if err := fn(tx, s); err != nil {
			return err
		}
		return tx.Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

type scope struct {
	tx                      *gorm.DB
	postgres                bool
	ns                      types.NameSpace
	docs                    []string
	docGrant, grant, denied string
	grantArgs               []any
	sql                     string
	args                    []any
}

func (s scope) documentFilter(column string, args *[]any) string {
	filter := ""
	if s.ns.Knowledge != "" {
		filter += " AND " + column + "=?"
		*args = append(*args, s.ns.Knowledge)
	}
	if len(s.docs) > 0 {
		filter += " AND " + column + " IN ?"
		*args = append(*args, s.docs)
	}
	return filter
}

const (
	liveDocument = `k.knowledge_base_id=? AND k.deleted_at IS NULL AND k.enable_status='enabled' AND k.parse_status='completed'`
	liveChunk    = `c.deleted_at IS NULL AND c.is_enabled=true AND c.index_status IN ('','ready')`
)

// Bind the same restrictions for publication, traversal and hydration.
func (s *scope) visibleSource(ns types.NameSpace, docs []string, grants types.GraphSearchScope) (string, []any, error) {
	s.ns, s.docs = ns, docs
	if err := s.authorize(grants); err != nil {
		return "", nil, err
	}
	args := []any{s.ns.KnowledgeBase}
	source := `FROM knowledges k
 JOIN knowledge_bases b ON b.id=k.knowledge_base_id AND b.tenant_id=k.tenant_id AND b.deleted_at IS NULL
 WHERE ` + liveDocument + s.documentFilter("k.id", &args) + `
 AND (k.type='manual' OR k.channel IN ('github','local_folder') OR k.octo_lifecycle IS NOT NULL)
 AND EXISTS (SELECT 1 FROM graph_entity_mentions m
 JOIN graph_entities e ON e.id=m.entity_id AND e.knowledge_base_id=m.knowledge_base_id AND e.tenant_id=b.tenant_id
 JOIN chunks c ON c.id=m.chunk_id AND c.knowledge_id=k.id AND c.knowledge_base_id=b.id AND c.tenant_id=b.tenant_id
 WHERE m.knowledge_base_id=b.id AND m.knowledge_id=k.id AND m.chunk_id<>'' AND ` + liveChunk + `
 AND m.chunk_content_revision=c.content_revision` + s.grant + ")"
	return source, append(args, s.grantArgs...), nil
}

// Select metadata once per referenced document. Never load a manual's body
// into Go. Malformed JSON or an invalid content type must fail closed.
func (s scope) publicationQuery(tx *gorm.DB, source string, args []any) *gorm.DB {
	metadata := `CASE WHEN k.type='manual' THEN
 CASE WHEN json_valid(k.metadata) THEN
 CASE WHEN json_type(k.metadata)='object' AND COALESCE(json_type(k.metadata,'$.content'),'null') IN ('text','null')
 THEN json_remove(k.metadata,'$.content') END END
 WHEN k.channel IN ('github','local_folder') AND json_valid(k.metadata) THEN k.metadata END`
	if s.postgres {
		metadata = `CASE WHEN k.type='manual' THEN
 CASE WHEN jsonb_typeof(k.metadata::jsonb)='object'
 AND COALESCE(jsonb_typeof(k.metadata::jsonb->'content'),'null') IN ('string','null')
 THEN (k.metadata::jsonb-'content')::text END
 WHEN k.channel IN ('github','local_folder') THEN k.metadata::text END`
	}
	return tx.Raw(`SELECT k.id,k.tenant_id,k.knowledge_base_id,k.type,k.channel,k.enable_status,
 `+metadata+` AS metadata,k.file_hash,k.updated_at,k.octo_content_revision,k.octo_lifecycle
 `+source, args...)
}

// Document tags moved to knowledge_tag_relations in PG 63 / SQLite 10.
// A physical chunk tag can narrow a grant, never establish one on its own.
func (s *scope) authorize(g types.GraphSearchScope) error {
	s.docGrant, s.grant, s.grantArgs = "", "", nil
	if !g.Restricted {
		return nil
	}
	var docTerm, tagTerm string
	if len(g.KnowledgeIDs) > 0 {
		data, err := json.Marshal(g.KnowledgeIDs)
		if err != nil {
			return err
		}
		docTerm = "k.id IN (" + s.list() + ")"
		s.grantArgs = append(s.grantArgs, string(data))
	}
	if len(g.TagIDs) > 0 {
		data, err := json.Marshal(g.TagIDs)
		if err != nil {
			return err
		}
		tagTerm = `EXISTS (SELECT 1 FROM knowledge_tag_relations tr
 JOIN knowledge_tags t ON t.id=tr.tag_id AND t.tenant_id=k.tenant_id AND t.knowledge_base_id=k.knowledge_base_id
 WHERE tr.knowledge_id=k.id AND t.deleted_at IS NULL AND t.id IN (` + s.list() + `)`
		s.grantArgs = append(s.grantArgs, string(data))
	}
	filter := func(narrow string) string {
		var terms []string
		if docTerm != "" {
			terms = append(terms, docTerm)
		}
		if tagTerm != "" {
			terms = append(terms, tagTerm+narrow+")")
		}
		if len(terms) == 0 {
			return " AND 1=0"
		}
		return " AND (" + strings.Join(terms, " OR ") + ")"
	}
	s.docGrant = filter("")
	s.grant = filter(" AND (c.tag_id IS NULL OR c.tag_id='' OR c.tag_id=t.id)")
	return nil
}

// Only whole documents may be excluded before computing legacy completeness.
// Drive both document indexes from live_docs, leaving chunk checks for later.
func (s scope) documentSource(table, alias, columns string) string {
	if s.docGrant == "" {
		return table + " " + alias
	}
	if s.postgres {
		return "live_docs ld CROSS JOIN LATERAL (SELECT " + columns + " FROM " + table +
			" WHERE knowledge_base_id=ld.knowledge_base_id AND knowledge_id=ld.id OFFSET 0) " + alias
	}
	index := "graph_mentions_document"
	if table == "graph_relation_evidence" {
		index = "graph_evidence_document"
	}
	return "live_docs ld CROSS JOIN " + table + " " + alias + " INDEXED BY " + index + " ON " + alias +
		".knowledge_base_id=ld.knowledge_base_id AND " + alias + ".knowledge_id=ld.id"
}

func (s scope) list() string {
	if s.postgres {
		return "SELECT jsonb_array_elements_text(CAST(? AS jsonb)) AS value"
	}
	return "SELECT value FROM json_each(?)"
}

// Keep hidden and stale mentions in the denominator. A real chunk supplies
// direct proof at its current revision, but only a fully visible, unedited
// document instance can supply legacy proof.
func (s scope) visibleNodes(wanted string) (string, []any) {
	kb := s.ns.KnowledgeBase
	args := []any{kb, kb}
	docs := s.documentFilter("k.id", &args)
	if s.denied != "" {
		docs += " AND k.id NOT IN (" + s.list() + ")"
		args = append(args, s.denied)
	}
	docs += s.docGrant
	args = append(args, s.grantArgs...)
	var mentions string
	entityJoin := "JOIN"
	prefix := "WITH "
	if wanted != "" {
		prefix += "wanted AS MATERIALIZED (" + s.pairs() + "), "
		args = append([]any{wanted}, args...)
		docs += " AND k.id IN (SELECT doc FROM wanted)"
		mentions = s.probe("wanted", "graph_entity_mentions", "entity_id", "m")
	} else {
		mentions = s.documentSource("graph_entity_mentions", "m", "entity_id,knowledge_base_id,knowledge_id,chunk_id,entity_name,chunk_content_revision")
		if !s.postgres && s.docGrant != "" {
			entityJoin = "CROSS JOIN"
		}
	}
	args = append(args, kb, kb)
	mentionFilter := s.documentFilter("m.knowledge_id", &args)
	// Drive chunk lookups from the distinct references, including for a
	// single wanted instance. Keep SQLite's join order and prevent PG from
	// flattening the primary-key probe into a scan of unrelated chunks.
	chunks := "CROSS JOIN chunks c ON c.id=ref.chunk_id AND c.knowledge_id=ref.doc"
	if s.postgres {
		chunks = `CROSS JOIN LATERAL (
 SELECT id,knowledge_id,knowledge_base_id,tenant_id,content_revision,tag_id,deleted_at,is_enabled,index_status
 FROM chunks WHERE id=ref.chunk_id AND knowledge_id=ref.doc OFFSET 0
 ) c`
	}
	args = append(args, kb)
	args = append(args, s.grantArgs...)
	query := prefix + `kb AS MATERIALIZED (
 SELECT id,tenant_id FROM knowledge_bases WHERE id=? AND deleted_at IS NULL
 ), live_docs AS MATERIALIZED (
 SELECT k.id,k.tenant_id,k.knowledge_base_id FROM knowledges k
 JOIN kb b ON b.id=k.knowledge_base_id AND b.tenant_id=k.tenant_id WHERE ` + liveDocument + docs + `
 ), raw_mentions AS MATERIALIZED (
 SELECT e.id AS eid,CASE WHEN m.entity_name<>'' THEN m.entity_name ELSE e.name END AS name,
 e.canonical_name,m.knowledge_id AS doc,m.chunk_id,m.chunk_content_revision,e.tenant_id,e.knowledge_base_id
 FROM ` + mentions + `
 ` + entityJoin + ` graph_entities e ON e.id=m.entity_id
 JOIN kb b ON b.id=e.knowledge_base_id AND b.tenant_id=e.tenant_id
 WHERE m.knowledge_base_id=? AND e.knowledge_base_id=? AND m.chunk_id<>''` + mentionFilter + `
 ), mentioned_chunks AS MATERIALIZED (
 SELECT DISTINCT chunk_id,doc FROM raw_mentions
 ), live_chunks AS MATERIALIZED (
 SELECT c.id AS chunk_id,c.knowledge_id AS doc,c.content_revision
 FROM mentioned_chunks ref ` + chunks + `
 JOIN live_docs k ON k.id=ref.doc AND k.tenant_id=c.tenant_id
 WHERE c.knowledge_base_id=? AND ` + liveChunk + s.grant + `
 ), all_mentions AS MATERIALIZED (
 SELECT m.*,CASE WHEN c.chunk_id IS NOT NULL AND m.chunk_content_revision=c.content_revision THEN 1 ELSE 0 END AS visible
 FROM raw_mentions m LEFT JOIN live_chunks c ON c.chunk_id=m.chunk_id AND c.doc=m.doc
` + nodeProjection
	return query, args
}

const nodeProjection = ` ), mentions AS MATERIALIZED (
 SELECT eid,name,canonical_name,doc,chunk_id,chunk_content_revision,tenant_id,knowledge_base_id
 FROM all_mentions WHERE visible=1
 ), nodes AS MATERIALIZED (
 SELECT eid,doc,MIN(CASE WHEN visible=1 THEN name END) AS name,canonical_name,eid||':'||doc AS uid,tenant_id,knowledge_base_id,
 CASE WHEN SUM(visible)=COUNT(*) AND MAX(CASE WHEN visible=1 THEN chunk_content_revision END)=0 THEN 1 ELSE 0 END AS is_complete
 FROM all_mentions GROUP BY eid,doc,canonical_name,tenant_id,knowledge_base_id HAVING SUM(visible)>0
 )`

// A bounded set of (physical ID, document) keys drives primary-key lookups.
// OFFSET 0 keeps PG from flattening the lateral probe into a full table join.
// SQLite respects CROSS JOIN order.
func (s scope) probe(keys, table, column, alias string) string {
	if s.postgres {
		fields := column + ",knowledge_id,knowledge_base_id,chunk_id"
		if table == "graph_entity_mentions" {
			fields += ",entity_name,chunk_content_revision"
		}
		return keys + " w CROSS JOIN LATERAL (SELECT " + fields + " FROM " + table +
			" WHERE " + column + "=w.id AND knowledge_id=w.doc OFFSET 0) " + alias
	}
	return keys + " w CROSS JOIN " + table + " " + alias + " ON " + alias + "." + column + "=w.id AND " + alias + ".knowledge_id=w.doc"
}

func (s scope) pairs() string {
	if s.postgres {
		return "SELECT value->>0 AS id,value->>1 AS doc FROM jsonb_array_elements(CAST(? AS jsonb))"
	}
	return "SELECT json_extract(value,'$[0]') AS id,json_extract(value,'$[1]') AS doc FROM json_each(?)"
}

func instancePairs(ids []string) (string, error) {
	seen := make(map[string]bool, len(ids))
	pairs := make([][2]string, 0, len(ids))
	for _, uid := range ids {
		if seen[uid] {
			continue
		}
		id, doc, ok := strings.Cut(uid, ":")
		if !ok || id == "" || doc == "" {
			return "", errors.New("invalid graph instance ID")
		}
		seen[uid] = true
		pairs = append(pairs, [2]string{id, doc})
	}
	raw, err := json.Marshal(pairs)
	return string(raw), err
}

// Prove one endpoint at a time to avoid pairing every mention on a hub.
// Both entity and relation owners have already been checked against kb.
func (s scope) visibleEvidence(query string, args []any, selected string) (string, []any) {
	var source string

	relationJoin := "JOIN"
	filter := ""
	if selected != "" {
		query += ", selected_keys AS MATERIALIZED (" + s.pairs() + ")"
		args = append(args, selected)
		source = s.probe("selected_keys", "graph_relation_evidence", "relation_id", "v")
		filter = " AND v.chunk_id<>''"
	} else {
		source = s.documentSource("graph_relation_evidence", "v", "relation_id,knowledge_base_id,knowledge_id,chunk_id")
		if !s.postgres && s.docGrant != "" {
			relationJoin = "CROSS JOIN"
		}
	}
	args = append(args, s.ns.KnowledgeBase, s.ns.KnowledgeBase)
	query += `, proof AS MATERIALIZED (
 SELECT eid,doc,chunk_id FROM mentions
 UNION ALL SELECT eid,doc,'' AS chunk_id FROM nodes WHERE is_complete=1
 ), scoped_edges AS MATERIALIZED (
 SELECT v.chunk_id,r.id AS rid,r.relation_type AS kind,v.knowledge_id AS doc,
 r.source_entity_id AS src,r.target_entity_id AS dst
 FROM ` + source + `
 ` + relationJoin + ` graph_relations r ON r.id=v.relation_id
 JOIN kb b ON b.id=r.knowledge_base_id AND b.tenant_id=r.tenant_id
 WHERE v.knowledge_base_id=? AND r.knowledge_base_id=?` + filter + s.documentFilter("v.knowledge_id", &args) + `
 ), from_source AS MATERIALIZED (
 SELECT e.* FROM scoped_edges e JOIN proof a ON a.eid=e.src AND a.doc=e.doc AND a.chunk_id=e.chunk_id
 ), evidence AS (
 SELECT e.*,e.src||':'||e.doc AS sid,e.dst||':'||e.doc AS tid
 FROM from_source e JOIN proof b ON b.eid=e.dst AND b.doc=e.doc AND b.chunk_id=e.chunk_id
 )`
	return query, args
}

func (s scope) smallEvidence() bool {
	kb := s.ns.KnowledgeBase
	args := []any{kb, kb}
	docs := s.documentFilter("k.id", &args)
	if s.denied != "" {
		docs += " AND k.id NOT IN (" + s.list() + ")"
		args = append(args, s.denied)
	}
	docs += s.docGrant
	args = append(args, s.grantArgs...)
	args = append(args, kb)
	filter := s.documentFilter("v.knowledge_id", &args)
	query := `WITH kb AS MATERIALIZED (
 SELECT id,tenant_id FROM knowledge_bases WHERE id=? AND deleted_at IS NULL
 ), live_docs AS MATERIALIZED (
 SELECT k.id,k.tenant_id,k.knowledge_base_id FROM knowledges k
 JOIN kb b ON b.id=k.knowledge_base_id AND b.tenant_id=k.tenant_id WHERE ` + liveDocument + docs + `
 ) SELECT count(*)<=512 FROM (
 SELECT 1 FROM live_docs ld
 CROSS JOIN graph_relation_evidence v INDEXED BY graph_evidence_document
 ON v.knowledge_base_id=ld.knowledge_base_id AND v.knowledge_id=ld.id
 WHERE v.knowledge_base_id=?` + filter + ` LIMIT 513)`
	var small bool
	if err := s.tx.Raw(query, args...).Row().Scan(&small); err != nil {
		_ = s.tx.AddError(err)
		return false
	}
	return small
}

func (s scope) visibleGraph() (string, []any) {
	query, args := s.visibleEvidence(s.sql, s.args, "")
	query += `, edges AS MATERIALIZED (
 SELECT rid,kind,doc,src,dst,sid,tid FROM evidence GROUP BY rid,kind,doc,src,dst,sid,tid
 )`
	if !s.postgres && s.docGrant != "" && s.smallEvidence() {
		// SQLite expands the visibility CTEs for every reference while
		// preparing a two-hop walk, even with AS MATERIALIZED. Bind small
		// projections once in the same snapshot after a cheap O(513) bound check.
		var edges string
		err := s.tx.Raw(query+` SELECT COALESCE(json_group_array(json_array(rid,kind,doc,src,dst,sid,tid)),'[]')
 FROM edges`, args...).Row().Scan(&edges)
		if err != nil {
			_ = s.tx.AddError(err)
		}
		if edges != "" {
			return s.sql + `, edges(rid,kind,doc,src,dst,sid,tid) AS MATERIALIZED (
 SELECT value->>0,value->>1,value->>2,value->>3,value->>4,value->>5,value->>6 FROM json_each(?)
 )`, append(s.args, edges)
		}
	}
	return query, args
}

type candidate struct {
	ID, Source, Target, Kind              string
	SeedCount, FrontierCount, BudgetCount int
}

func hydrate(tx *gorm.DB, s scope, graph *types.GraphData, ids []string, layout bool) error {
	if len(ids) == 0 {
		return nil
	}
	data, err := instancePairs(ids)
	if err != nil {
		return err
	}
	// As with the Bolt projection, preserve a one-item overflow sentinel for
	// the public service to report field truncation.
	attrs, attrJoin, legacy := "'[]'", "", ""
	if !layout {
		attrs = `(SELECT json_group_array(substr(value,1,1001)) FROM json_each(m.attributes) WHERE key<21)`
		if s.postgres {
			attrs = `(SELECT COALESCE(json_agg(substr(value,1,1001))::text,'[]')
 FROM jsonb_array_elements_text(m.attributes) WITH ORDINALITY AS x(value,i) WHERE i<=21)`
		}
		// Fetch attributes after ranking and only for returned rows. The
		// inner join drops a missing legacy sentinel.
		attrJoin = ` JOIN graph_entity_mentions m ON m.entity_id=r.eid AND m.knowledge_id=r.doc
 AND m.chunk_id=r.chunk_id AND m.knowledge_base_id=r.knowledge_base_id`
		if !s.postgres {
			// Probe the primary key from ranked rows, never scan all attributes.
			attrJoin = " CROSS" + attrJoin
		}
		legacy = ` UNION ALL SELECT uid,name,doc,eid,knowledge_base_id,'',0 FROM nodes WHERE is_complete=1`
	}
	query, args := s.visibleNodes(data)
	join, priority := "", ""
	if len(graph.Relation) > 0 {
		selected := make([]string, 0, len(graph.Relation))
		for _, e := range graph.Relation {
			selected = append(selected, e.ID)
		}
		raw, err := instancePairs(selected)
		if err != nil {
			return err
		}
		query, args = s.visibleEvidence(query, args, raw)
		query += `, support AS MATERIALIZED (
 SELECT sid AS uid,chunk_id FROM evidence UNION SELECT tid,chunk_id FROM evidence
 )`
		join = " LEFT JOIN support p ON p.uid=n.uid AND p.chunk_id=m.chunk_id"
		priority = "CASE WHEN p.uid IS NULL THEN 1 ELSE 0 END,"
	}
	query += `, ranked AS (
 SELECT n.uid,n.name,n.doc,n.eid,n.knowledge_base_id,m.chunk_id,
 row_number() OVER (PARTITION BY n.uid ORDER BY ` + priority + `m.chunk_id) AS seq
 FROM mentions m JOIN nodes n ON n.eid=m.eid AND n.doc=m.doc` + join + legacy + `)
 SELECT r.uid,substr(r.name,1,513),substr(r.doc,1,129),substr(r.chunk_id,1,129),` + attrs + `
 FROM ranked r` + attrJoin + ` WHERE r.seq<=513 ORDER BY r.uid,r.seq`
	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	byID := make(map[string]*types.GraphNode, len(ids))
	for rows.Next() {
		var id, name, doc, chunk, raw string
		if err := rows.Scan(&id, &name, &doc, &chunk, &raw); err != nil {
			return err
		}
		n := byID[id]
		if n == nil {
			n = &types.GraphNode{ID: id, Name: name, KnowledgeID: doc, Attributes: []string{}}
			byID[id] = n
		}
		if chunk != "" {
			n.Chunks = append(n.Chunks, chunk)
		}
		if layout || len(n.Attributes) > types.GraphSearchMaxAttributes {
			continue
		}
		var values []string
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			return err
		}
		for _, v := range values {
			if len(n.Attributes) > types.GraphSearchMaxAttributes {
				break
			}
			if !slices.Contains(n.Attributes, v) {
				n.Attributes = append(n.Attributes, v)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if byID[id] == nil {
			return errors.New("missing graph endpoint")
		}
		graph.Node = append(graph.Node, byID[id])
	}
	for _, e := range graph.Relation {
		e.Node1 = byID[e.SourceID].Name
		e.Node2 = byID[e.TargetID].Name
	}
	return nil
}

func expand(tx *gorm.DB, s scope, out *types.GraphSearchCandidates, ids []string, edges []candidate, layout bool) error {
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	for _, e := range edges {
		for _, id := range []string{e.Source, e.Target} {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		out.Graph.Relation = append(out.Graph.Relation, &types.GraphRelation{
			ID: e.ID, SourceID: e.Source, TargetID: e.Target, Type: e.Kind,
		})
	}
	return hydrate(tx, s, out.Graph, ids, layout)
}
