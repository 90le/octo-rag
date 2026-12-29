package pggraph

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

// SearchGraph finds case-sensitive substring matches and their immediate neighbours.
func (r *Repository) SearchGraph(ctx context.Context, ns types.NameSpace, query string) (*types.GraphSearchCandidates, error) {
	return r.BrowseGraph(ctx, ns, types.GraphSearchRequest{Query: query})
}

func (s scope) contains(column string, needle string) string {
	if s.postgres {
		return "strpos(" + column + "," + needle + ")>0"
	}
	return "instr(" + column + "," + needle + ")>0"
}

// Return both ordered probes from one materialization of the visible graph.
// The overflow seed must never participate in the induced subgraph.
func (s scope) overviewQuery(req types.GraphSearchRequest) (string, []any) {
	query, args := s.visibleGraph()
	// Reuse edges directly for the unfiltered overview. Only materialize
	// a second edge set when the relation filter can narrow it.
	matching, where := "NOT MATERIALIZED (SELECT rid,kind,doc,sid,tid FROM edges)", ""
	if req.RelationType != "" {
		matching = "MATERIALIZED (SELECT rid,kind,doc,sid,tid FROM edges WHERE kind=?)"
		where = " WHERE degree.total IS NOT NULL"
		args = append(args, req.RelationType)
	}
	query += `, matching AS ` + matching + `, degree AS (
 SELECT endpoint,count(*) AS total FROM (
 SELECT sid AS endpoint FROM matching UNION ALL SELECT tid FROM matching WHERE sid<>tid
 ) endpoints GROUP BY endpoint
 ), seed_probe AS (
 SELECT n.uid,COALESCE(degree.total,0) AS total,n.name,n.doc,n.eid
 FROM nodes n LEFT JOIN degree ON degree.endpoint=n.uid` + where + `
 ORDER BY total DESC,n.name,n.doc,n.eid LIMIT ?
 ), top_seeds AS MATERIALIZED (
 SELECT uid,row_number() OVER (ORDER BY total DESC,name,doc,eid) AS pos FROM seed_probe
 ), active AS MATERIALIZED (
 SELECT uid,pos FROM top_seeds WHERE pos<=?
 ), overview_edges AS (
 SELECT e.*,CASE WHEN a.pos IS NULL OR b.pos<a.pos THEN b.pos ELSE a.pos END AS pos
 FROM matching e JOIN active a ON a.uid=e.sid JOIN active b ON b.uid=e.tid
 ORDER BY pos,e.rid LIMIT ?
 )
 SELECT id,source,target,kind FROM (
 SELECT 0 AS section,pos,'' AS rid,uid AS id,'' AS source,'' AS target,'' AS kind FROM top_seeds
 UNION ALL
 SELECT 1,pos,rid,rid||':'||doc,sid,tid,substr(kind,1,129) FROM overview_edges
 ) result ORDER BY section,pos,rid`
	return query, append(args, types.GraphBrowseMaxNodes+1, types.GraphBrowseMaxNodes, types.GraphBrowseMaxRows+1)
}

func (s scope) seeds(req types.GraphSearchRequest) (string, []any, int, int) {
	limit, rows := types.GraphSearchMaxSeeds, types.GraphSearchMaxRows
	where, rank := "", ""
	var args, orderArgs []any
	switch req.Mode {
	case "suggest":
		q := CanonicalName(req.Query)
		where = s.contains("n.canonical_name", "?")
		args = append(args, q)
		rank = "CASE WHEN n.canonical_name=? THEN 0 WHEN substr(n.canonical_name,1,length(?))=? THEN 1 ELSE 2 END,length(n.name),"
		orderArgs = append(orderArgs, q, q, q)
	case "focus", "detail":
		limit = 1
		where = "n.doc=? AND n.uid IN (SELECT eid||':'||doc FROM mentions WHERE name=?)"
		args = append(args, req.KnowledgeID, req.Query)
	case "frontier":
		limit, rows = types.GraphFrontierMaxAnchors, types.GraphBrowseMaxRows
		var terms []string
		for _, a := range req.Anchors {
			terms = append(terms, "(doc=? AND name=?)")
			args = append(args, a.KnowledgeID, a.Name)
		}
		where = "n.uid IN (SELECT eid||':'||doc FROM mentions WHERE " + strings.Join(terms, " OR ") + ")"
	default:
		where = "n.uid IN (SELECT eid||':'||doc FROM mentions WHERE " + s.contains("name", "?") + ")"
		args = append(args, req.Query)
		rank = "CASE WHEN n.uid IN (SELECT eid||':'||doc FROM mentions WHERE name=?) THEN 0 ELSE 1 END,length(n.name),"
		orderArgs = append(orderArgs, req.Query)
	}
	if req.SourceDocument != "" {
		where += " AND n.doc=?"
		args = append(args, req.SourceDocument)
	}
	query := s.sql + " SELECT n.uid FROM nodes n WHERE " + where + " ORDER BY " + rank + "n.name,n.doc,n.eid LIMIT ?"
	args = append(args, orderArgs...)
	return query, append(args, limit+1), limit, rows
}

func (s scope) neighbours(tx *gorm.DB, req types.GraphSearchRequest, ids []string, limit int) ([]candidate, error) {
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	seeds := "SELECT value AS uid,key AS pos FROM json_each(?)"
	if s.postgres {
		seeds = "SELECT value AS uid,i AS pos FROM jsonb_array_elements_text(CAST(? AS jsonb)) WITH ORDINALITY AS j(value,i)"
	}
	query, args := s.visibleGraph()
	args = append(args, string(data))
	// A bidirectional lookup must never reverse or double count a stored edge.
	// Join each endpoint by equality. Matching both endpoints through an
	// OR and joining every neighbour to all nodes scales badly on large hubs.
	query += `, seeds AS MATERIALIZED (` + seeds + `)
 SELECT e.rid||':'||e.doc AS id,e.sid AS source,e.tid AS target,substr(e.kind,1,129) AS kind
 FROM edges e
 LEFT JOIN seeds a ON a.uid=e.sid
 LEFT JOIN seeds b ON b.uid=e.tid
 WHERE (a.pos IS NOT NULL OR b.pos IS NOT NULL)`
	switch req.Mode {
	case "frontier":
		query += " AND e.sid<>e.tid"
	case "detail":
		if req.RelatedName == "" {
			query += " AND e.sid=e.tid"
		} else {
			query += " AND (CASE WHEN a.pos IS NULL THEN e.sid ELSE e.tid END) IN (SELECT eid||':'||doc FROM mentions WHERE name=?)"
			args = append(args, req.RelatedName)
		}
	}
	if req.RelationType != "" {
		query += " AND e.kind=?"
		args = append(args, req.RelationType)
	}
	var edges []candidate
	query += ` ORDER BY CASE WHEN a.pos IS NULL OR b.pos<a.pos THEN b.pos ELSE a.pos END,e.rid LIMIT ?`
	err = tx.Raw(query, append(args, limit+1)...).Scan(&edges).Error
	return edges, err
}

// BrowseGraph projects document-scoped candidates, preserving probe rows for
// truncation metadata. Response limits are applied by the public service.
func (r *Repository) BrowseGraph(ctx context.Context, ns types.NameSpace, req types.GraphSearchRequest) (*types.GraphSearchCandidates, error) {
	if ns.Knowledge != "" {
		return nil, errors.New("graph search requires exactly one knowledge base")
	}
	if err := req.Normalize(); err != nil {
		return nil, err
	}
	out := &types.GraphSearchCandidates{Graph: &types.GraphData{}}
	ns.Knowledge = req.SourceDocument
	var docs []string
	if req.KnowledgeID != "" {
		docs = append(docs, req.KnowledgeID)
	}
	for _, a := range req.Anchors {
		docs = append(docs, a.KnowledgeID)
	}
	err := r.read(ctx, ns, docs, func(tx *gorm.DB, s scope) error {
		var ids []string
		var edges []candidate
		limit, rows := types.GraphBrowseMaxNodes, types.GraphBrowseMaxRows
		if req.Mode == "overview" {
			query, args := s.overviewQuery(req)
			var probe []candidate
			if err := tx.Raw(query, args...).Scan(&probe).Error; err != nil {
				return err
			}
			for _, item := range probe {
				if item.Source == "" {
					ids = append(ids, item.ID)
				} else {
					edges = append(edges, item)
				}
			}
		} else {
			query, args, seedLimit, rowLimit := s.seeds(req)
			limit, rows = seedLimit, rowLimit
			if err := tx.Raw(query, append(s.args, args...)...).Scan(&ids).Error; err != nil {
				return err
			}
		}
		if len(ids) > limit {
			out.TruncationReasons = append(out.TruncationReasons, "candidate_seeds")
			ids = ids[:limit]
		}
		if len(ids) > 0 && req.Mode != "suggest" && req.Mode != "overview" {
			var err error
			edges, err = s.neighbours(tx, req, ids, rows)
			if err != nil {
				return err
			}
		}
		if len(edges) > rows {
			out.TruncationReasons = append(out.TruncationReasons, "candidate_relations")
			edges = edges[:rows]
		}
		return expand(tx, s, out, ids, edges, req.LayoutOnly())
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SearchNode preserves the legacy retrieval interface.
func (r *Repository) SearchNode(ctx context.Context, ns types.NameSpace, names []string) (*types.GraphData, error) {
	out, err := r.SearchNodeWithMetadata(ctx, ns, names)
	if err != nil {
		return nil, err
	}
	return out.Graph, nil
}

// SearchNodeWithMetadata returns two-hop results and the observed candidate caps.
func (r *Repository) SearchNodeWithMetadata(ctx context.Context, ns types.NameSpace, names []string) (*types.GraphSearchCandidates, error) {
	out := &types.GraphSearchCandidates{Graph: &types.GraphData{}}
	var terms []string
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			terms = append(terms, name)
		}
	}
	if len(terms) == 0 {
		return out, nil
	}
	data, err := json.Marshal(terms)
	if err != nil {
		return nil, err
	}
	err = r.read(ctx, ns, nil, func(tx *gorm.DB, s scope) error {
		const seedCap, rowCap = types.GraphSearchMaxSeeds, types.GraphSearchMaxRows
		// Expand each intermediate entity once, regardless of how many
		// parallel relations led to it. A single root cannot return to itself.
		query, args := s.visibleGraph()
		query += `,
 terms AS (` + s.list() + `),
 links AS MATERIALIZED (SELECT DISTINCT rid,src,dst FROM edges),
 arcs AS MATERIALIZED (SELECT rid,src AS origin,dst AS dest FROM links
 UNION ALL SELECT rid,dst,src FROM links WHERE src<>dst),
 seeds AS MATERIALIZED (
 SELECT eid,MIN(name) AS name,MIN(CASE WHEN name IN (SELECT value FROM terms) THEN 0 ELSE 1 END) AS priority,
 MIN(length(name)) AS size_rank FROM mentions
 WHERE EXISTS (SELECT 1 FROM terms WHERE ` + s.contains("name", "value") + `)
 AND eid IN (SELECT origin FROM arcs)
 GROUP BY eid ORDER BY priority,size_rank,name,eid LIMIT ?
 ), active_seeds AS (
 SELECT eid,priority FROM seeds ORDER BY priority,size_rank,name,eid LIMIT ?
 ), hop1_raw AS MATERIALIZED (
 SELECT a.rid,a.origin AS root,a.dest,s.priority
 FROM active_seeds s JOIN arcs a ON a.origin=s.eid
 ), hop1_edges AS MATERIALIZED (
 SELECT rid,1 AS min_depth,MIN(priority) AS best_priority FROM hop1_raw
 GROUP BY rid ORDER BY best_priority,rid LIMIT ?
 ), frontier_probe AS MATERIALIZED (
 SELECT dest AS eid,MIN(priority) AS best_priority,
 CASE WHEN COUNT(DISTINCT root)=1 THEN MIN(root) ELSE '' END AS sole_root
 FROM hop1_raw WHERE dest<>root AND (SELECT COUNT(*) FROM hop1_edges)<=?
 GROUP BY dest ORDER BY best_priority,eid LIMIT ?
 ), frontier AS (
 SELECT * FROM frontier_probe ORDER BY best_priority,eid LIMIT ?
 ), hop2_edges AS (
 SELECT a.rid,2 AS min_depth,MIN(f.best_priority) AS best_priority
 FROM frontier f JOIN arcs a ON a.origin=f.eid
 WHERE a.dest<>f.eid AND (f.sole_root='' OR a.dest<>f.sole_root)
 AND a.rid NOT IN (SELECT rid FROM hop1_edges)
 GROUP BY a.rid ORDER BY best_priority,a.rid LIMIT ?
 ), budget AS MATERIALIZED (
 SELECT * FROM hop1_edges UNION ALL SELECT * FROM hop2_edges
 ORDER BY min_depth,best_priority,rid LIMIT ?
 ), active_budget AS (
 SELECT * FROM budget ORDER BY min_depth,best_priority,rid LIMIT ?
 )
 SELECT e.rid||':'||e.doc AS id,e.sid AS source,e.tid AS target,substr(e.kind,1,129) AS kind,
 (SELECT COUNT(*) FROM seeds) AS seed_count,(SELECT COUNT(*) FROM frontier_probe) AS frontier_count,
 (SELECT COUNT(*) FROM budget) AS budget_count
 FROM edges e JOIN active_budget b ON b.rid=e.rid ORDER BY b.min_depth,b.best_priority,e.rid,e.doc LIMIT ?`
		args = append(args, string(data),
			seedCap+1, seedCap, // probe, then cap active seeds
			rowCap+1, rowCap, // probe hop one, suppress frontier on overflow
			rowCap+1, rowCap, // probe, then cap unique intermediate entities
			rowCap+1, rowCap+1, rowCap, // second hop, combined budget, active budget
			rowCap+1, // projected document instances
		)
		var edges []candidate
		if err := tx.Raw(query, args...).Scan(&edges).Error; err != nil {
			return err
		}
		if len(edges) == 0 {
			return nil
		}
		if edges[0].SeedCount > seedCap {
			out.TruncationReasons = append(out.TruncationReasons, "candidate_seeds")
		}
		if edges[0].FrontierCount > rowCap {
			out.TruncationReasons = append(out.TruncationReasons, "candidate_frontier")
		}
		if edges[0].BudgetCount > rowCap {
			out.TruncationReasons = append(out.TruncationReasons, "candidate_relations")
		}
		if len(edges) > rowCap {
			out.TruncationReasons = append(out.TruncationReasons, "candidate_instances")
			edges = edges[:rowCap]
		}
		return expand(tx, s, out, nil, edges, false)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
