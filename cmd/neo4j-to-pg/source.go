package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository/retriever/pggraph"
	"github.com/Tencent/WeKnora/internal/types"
)

// Stream in document order. Do not execute SQL writes inside an automatically
// retried Neo4j transaction. A restart replays idempotent document upserts.
type graphSource interface {
	read(context.Context, string, func(string, *types.GraphData) error) error
}

type boltSource struct{ driver neo4j.Driver }

func sourceQuery(kb string) string {
	label := "`ENTITY" + strings.NewReplacer("-", "_", "`", "``").Replace(kb) + "`"
	return fmt.Sprintf(`MATCH (n:%[1]s)
 OPTIONAL MATCH (n)-[r]->(m:%[1]s) WHERE n.kg=m.kg
 RETURN n.kg AS doc,n.name AS name,coalesce(n.chunks,[]) AS chunks,
 coalesce(n.attributes,[]) AS attrs,collect([m.name,type(r)]) AS outgoing
 ORDER BY doc,name`, label)
}

func list(v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, errors.New("invalid source list")
	}
	var out []string
	for _, item := range items {
		value, ok := item.(string)
		if !ok {
			return nil, errors.New("invalid source text")
		}
		if value != "" {
			out = append(out, value)
		}
	}
	return out, nil
}

func appendRecord(g *types.GraphData, record *neo4j.Record) error {
	name, _, err := neo4j.GetRecordValue[string](record, "name")
	if err != nil || pggraph.CanonicalName(name) == "" {
		return errors.New("invalid source entity name")
	}
	raw, _ := record.Get("chunks")
	chunks, err := list(raw)
	if err != nil {
		return err
	}
	raw, _ = record.Get("attrs")
	attrs, err := list(raw)
	if err != nil {
		return err
	}
	g.Node = append(g.Node, &types.GraphNode{Name: name, Chunks: chunks, Attributes: attrs})
	edges, _, err := neo4j.GetRecordValue[[]any](record, "outgoing")
	if err != nil {
		return err
	}
	for _, edge := range edges {
		fields, ok := edge.([]any)
		if !ok || len(fields) != 2 {
			return errors.New("invalid source edge")
		}
		if fields[0] == nil && fields[1] == nil {
			continue
		}
		target, ok := fields[0].(string)
		kind, valid := fields[1].(string)
		if !ok || !valid || strings.TrimSpace(kind) == "" {
			return errors.New("invalid source edge fields")
		}
		g.Relation = append(g.Relation, &types.GraphRelation{Node1: name, Node2: target, Type: kind})
	}
	return nil
}

func (b boltSource) read(ctx context.Context, kb string, consume func(string, *types.GraphData) error) (err error) {
	session := b.driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer func() { err = errors.Join(err, session.Close(context.Background())) }()
	result, err := session.Run(ctx, sourceQuery(kb), nil)
	if err != nil {
		return fmt.Errorf("query source: %w", err)
	}
	return consumeRecords(ctx, result, consume)
}

type records interface {
	Next(context.Context) bool
	Record() *neo4j.Record
	Err() error
}

func consumeRecords(ctx context.Context, result records, consume func(string, *types.GraphData) error) error {
	doc := ""
	g := &types.GraphData{}
	for result.Next(ctx) {
		record := result.Record()
		id, _, err := neo4j.GetRecordValue[string](record, "doc")
		if err != nil || id == "" {
			return errors.New("missing source document")
		}
		if doc != "" && id != doc {
			if err := consume(doc, g); err != nil {
				return err
			}
			g = &types.GraphData{}
		}
		doc = id
		if err := appendRecord(g, record); err != nil {
			return err
		}
	}
	if err := result.Err(); err != nil {
		return err
	}
	if doc != "" {
		return consume(doc, g)
	}
	return nil
}

type edgeKey struct{ source, target, kind string }

// Count logical keys, not raw Neo4j nodes. Multiple documents can describe
// one entity or edge. Mentions and evidence retain their document identity.
func importKB(ctx context.Context, db *gorm.DB, source graphSource, kb string, dry bool) (counts, error) {
	var liveDocs []string
	if err := db.Table("knowledges k").
		Joins("JOIN knowledge_bases b ON b.id=k.knowledge_base_id AND b.tenant_id=k.tenant_id AND b.deleted_at IS NULL").
		Where("k.knowledge_base_id=? AND k.deleted_at IS NULL AND k.parse_status NOT IN (?,?)",
			kb, types.ParseStatusDeleting, types.ParseStatusCancelled).
		Pluck("k.id", &liveDocs).Error; err != nil {
		return counts{}, fmt.Errorf("list live documents: %w", err)
	}
	writable := make(map[string]bool, len(liveDocs))
	for _, id := range liveDocs {
		writable[id] = true
	}
	repo := pggraph.New(db)
	entities := map[string]bool{}
	relations := map[edgeKey]bool{}
	var total counts
	err := source.read(ctx, kb, func(doc string, g *types.GraphData) error {
		if !writable[doc] {
			return nil
		}
		chunks := map[string]map[string]bool{}
		documentAttrs := map[string]bool{}
		for _, n := range g.Node {
			if n == nil || pggraph.CanonicalName(n.Name) == "" {
				continue
			}
			key := pggraph.CanonicalName(n.Name)
			// Count the canonical chunk union, but determine document-level
			// provenance separately for each original Neo4j node.
			unique := map[string]bool{}
			for _, chunk := range n.Chunks {
				if chunk == "" || unique[chunk] {
					continue
				}
				unique[chunk] = true
				if chunks[key] == nil {
					chunks[key] = map[string]bool{}
				}
				if !chunks[key][chunk] {
					entities[key] = true
					chunks[key][chunk] = true
					total.Mentions++
				}
			}
			if len(unique) > 1 && len(n.Attributes) > 0 && !documentAttrs[key] {
				documentAttrs[key] = true
				total.Mentions++
			}
		}
		seen := map[edgeKey]bool{}
		for _, e := range g.Relation {
			if e == nil || strings.TrimSpace(e.Type) == "" {
				continue
			}
			key := edgeKey{pggraph.CanonicalName(e.Node1), pggraph.CanonicalName(e.Node2), e.Type}
			if seen[key] || len(chunks[key.source]) == 0 || len(chunks[key.target]) == 0 {
				continue
			}
			seen[key] = true
			relations[key] = true
			total.Evidence++
		}
		if dry {
			return nil
		}
		return repo.ImportLegacyGraph(ctx, types.NameSpace{KnowledgeBase: kb, Knowledge: doc}, g)
	})
	total.Entities = int64(len(entities))
	total.Relations = int64(len(relations))
	return total, err
}
