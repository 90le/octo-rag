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
		denied := []string{}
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
		data, err := json.Marshal(denied)
		if err != nil {
			return err
		}
		s.args = append(args, string(data))
		s.sql = `WITH mentions AS (
 SELECT e.id AS eid,CASE WHEN m.entity_name<>'' THEN m.entity_name ELSE e.name END AS name,
 e.canonical_name,m.knowledge_id AS doc,m.chunk_id,m.attributes,m.chunk_content_revision,e.tenant_id,e.knowledge_base_id
 ` + source + ` AND k.id NOT IN (` + s.list() + `)
 ), nodes AS (
 SELECT eid,doc,MIN(name) AS name,canonical_name,eid||':'||doc AS uid,tenant_id,knowledge_base_id
 FROM mentions GROUP BY eid,doc,canonical_name,tenant_id,knowledge_base_id
 ), complete AS (
 SELECT eid,doc FROM mentions GROUP BY eid,doc
 HAVING MAX(chunk_content_revision)=0 AND count(*)=(SELECT count(*) FROM graph_entity_mentions all_m
 WHERE all_m.entity_id=mentions.eid AND all_m.knowledge_id=mentions.doc AND all_m.chunk_id<>'')
 )`
		return fn(tx, s)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

// visibleSource excludes stale revisions before selecting seeds or evidence.
// A live re-extraction can supply new direct facts but cannot renew legacy
// document-level facts, which were only ever extracted at revision zero.
func (s scope) visibleSource(ns types.NameSpace, docs []string, grants types.GraphSearchScope) (string, []any, error) {
	source := `FROM graph_entity_mentions m
 JOIN graph_entities e ON e.id=m.entity_id AND e.knowledge_base_id=m.knowledge_base_id
 JOIN knowledge_bases b ON b.id=e.knowledge_base_id AND b.tenant_id=e.tenant_id AND b.deleted_at IS NULL
 JOIN knowledges k ON k.id=m.knowledge_id AND k.knowledge_base_id=b.id AND k.tenant_id=b.tenant_id
 JOIN chunks c ON c.id=m.chunk_id AND c.knowledge_id=k.id AND c.knowledge_base_id=b.id AND c.tenant_id=b.tenant_id
 WHERE m.knowledge_base_id=? AND m.chunk_id<>'' AND k.deleted_at IS NULL AND k.enable_status='enabled' AND k.parse_status='completed'
 AND c.deleted_at IS NULL AND c.is_enabled=true AND c.index_status IN ('','ready')
 AND m.chunk_content_revision=c.content_revision`
	args := []any{ns.KnowledgeBase}
	if ns.Knowledge != "" {
		source += " AND k.id=?"
		args = append(args, ns.Knowledge)
	}
	if len(docs) > 0 {
		source += " AND k.id IN ?"
		args = append(args, docs)
	}
	if grants.Restricted {
		filter, params, err := s.authorized(grants)
		if err != nil {
			return "", nil, err
		}
		source += " AND " + filter
		args = append(args, params...)
	}
	return source, args, nil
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
 FROM knowledges k WHERE (k.type='manual' OR k.channel IN ('github','local_folder') OR k.octo_lifecycle IS NOT NULL)
 AND k.id IN (SELECT k.id `+source+")", args...)
}

type scope struct {
	postgres bool
	sql      string
	args     []any
}

// Document tags moved to knowledge_tag_relations in PG 63 / SQLite 10.
// A physical chunk tag can narrow a grant, never establish one on its own.
func (s scope) authorized(g types.GraphSearchScope) (string, []any, error) {
	var terms []string
	var args []any
	if len(g.KnowledgeIDs) > 0 {
		data, err := json.Marshal(g.KnowledgeIDs)
		if err != nil {
			return "", nil, err
		}
		terms = append(terms, "k.id IN ("+s.list()+")")
		args = append(args, string(data))
	}
	if len(g.TagIDs) > 0 {
		data, err := json.Marshal(g.TagIDs)
		if err != nil {
			return "", nil, err
		}
		terms = append(terms, `EXISTS (SELECT 1 FROM knowledge_tag_relations tr
 JOIN knowledge_tags t ON t.id=tr.tag_id AND t.tenant_id=k.tenant_id AND t.knowledge_base_id=k.knowledge_base_id
 WHERE tr.knowledge_id=k.id AND t.deleted_at IS NULL AND t.id IN (`+s.list()+`)
 AND (c.tag_id IS NULL OR c.tag_id='' OR c.tag_id=t.id))`)
		args = append(args, string(data))
	}
	if len(terms) == 0 {
		return "1=0", nil, nil
	}
	return "(" + strings.Join(terms, " OR ") + ")", args, nil
}

func (s scope) list() string {
	if s.postgres {
		return "SELECT jsonb_array_elements_text(CAST(? AS jsonb)) AS value"
	}
	return "SELECT value FROM json_each(?)"
}

// Public node identities are document-scoped even though traversal can
// follow a shared physical entity. An edge needs live mentions at both ends
// in the evidence document, and in its exact chunk when one was recorded.
// Materialize one endpoint at a time so a hub does not pair every mention
// in its chunk with every other mention before evaluating the edge ID.
const visibleEvidence = `,
 proof AS MATERIALIZED (
 SELECT eid,doc,chunk_id,tenant_id,knowledge_base_id FROM mentions
 UNION ALL SELECT eid,doc,'' AS chunk_id,tenant_id,knowledge_base_id FROM nodes JOIN complete USING(eid,doc)
 ), scoped_edges AS MATERIALIZED (
 SELECT v.chunk_id,r.id AS rid,r.relation_type AS kind,v.knowledge_id AS doc,
 r.source_entity_id AS src,r.target_entity_id AS dst,r.tenant_id,r.knowledge_base_id
 FROM graph_relation_evidence v
 JOIN graph_relations r ON r.id=v.relation_id AND r.knowledge_base_id=v.knowledge_base_id
 WHERE v.knowledge_base_id IN (SELECT knowledge_base_id FROM nodes)
 AND v.knowledge_id IN (SELECT doc FROM nodes)
 ), from_source AS MATERIALIZED (
 SELECT e.* FROM scoped_edges e
 JOIN proof a ON a.eid=e.src AND a.doc=e.doc AND a.chunk_id=e.chunk_id
 AND a.tenant_id=e.tenant_id AND a.knowledge_base_id=e.knowledge_base_id
 ), evidence AS (
 SELECT e.*,e.src||':'||e.doc AS sid,e.dst||':'||e.doc AS tid
 FROM from_source e JOIN proof b ON b.eid=e.dst AND b.doc=e.doc AND b.chunk_id=e.chunk_id
 AND b.tenant_id=e.tenant_id AND b.knowledge_base_id=e.knowledge_base_id
 )`

const visibleGraph = visibleEvidence + `, edges AS MATERIALIZED (
 SELECT DISTINCT rid,kind,doc,src,dst,sid,tid FROM evidence
 )`

type candidate struct {
	ID, Source, Target, Kind              string
	SeedCount, FrontierCount, BudgetCount int
}

func hydrate(tx *gorm.DB, s scope, graph *types.GraphData, ids []string, layout bool) error {
	if len(ids) == 0 {
		return nil
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	// As with the Bolt projection, preserve a one-item overflow sentinel for
	// the public service to report field truncation.
	attrs := "'[]'"
	if !layout {
		attrs = `(SELECT json_group_array(substr(value,1,1001)) FROM json_each(attributes) WHERE key<21)`
		if s.postgres {
			attrs = `(SELECT COALESCE(json_agg(substr(value,1,1001))::text,'[]')
 FROM jsonb_array_elements_text(attributes) WITH ORDINALITY AS x(value,i) WHERE i<=21)`
		}
	}
	// Legacy attributes have no chunk provenance. Include the sentinel only
	// when every real mention survived the same visibility and scope checks.
	legacy := ""
	if !layout {
		legacy = ` UNION ALL
 SELECT n.uid,n.name,l.knowledge_id,'',l.attributes,0
 FROM graph_entity_mentions l JOIN nodes n ON n.eid=l.entity_id AND n.doc=l.knowledge_id
 JOIN complete p ON p.eid=l.entity_id AND p.doc=l.knowledge_id
 WHERE l.chunk_id='' AND l.knowledge_base_id=n.knowledge_base_id
 AND n.uid IN (SELECT value FROM wanted)`
	}
	// A co-mention is not evidence. Rank only concrete chunks supporting
	// selected relation instances, with both endpoints live in this snapshot.
	args := append(s.args, string(data))
	query := s.sql + `, wanted AS (` + s.list() + `)`
	join, priority := "", ""
	if len(graph.Relation) > 0 {
		selected := make([]string, 0, len(graph.Relation))
		for _, e := range graph.Relation {
			selected = append(selected, e.ID)
		}
		raw, err := json.Marshal(selected)
		if err != nil {
			return err
		}
		args = append(args, string(raw))
		query += visibleEvidence + `,
 selected AS MATERIALIZED (
 SELECT sid,tid,chunk_id FROM evidence
 WHERE chunk_id<>'' AND rid||':'||doc IN (` + s.list() + `)
 ), support AS MATERIALIZED (
 SELECT sid AS uid,chunk_id FROM selected UNION SELECT tid,chunk_id FROM selected
 )`
		join = " LEFT JOIN support p ON p.uid=n.uid AND p.chunk_id=m.chunk_id"
		priority = "CASE WHEN p.uid IS NULL THEN 1 ELSE 0 END,"
	}
	query += `, ranked AS (
 SELECT n.uid,n.name,n.doc,m.chunk_id,m.attributes,
 row_number() OVER (PARTITION BY n.uid ORDER BY ` + priority + `m.chunk_id) AS seq
 FROM mentions m JOIN nodes n ON n.eid=m.eid AND n.doc=m.doc` + join + `
 WHERE n.uid IN (SELECT value FROM wanted)` + legacy + `)
 SELECT uid,substr(name,1,513),substr(doc,1,129),substr(chunk_id,1,129),` + attrs + `
 FROM ranked WHERE seq<=513 ORDER BY uid,seq`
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
