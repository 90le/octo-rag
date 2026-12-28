package chatpipeline

import (
	"context"
	"slices"
	"sync"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/searchutil"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"golang.org/x/sync/errgroup"
)

// PluginSearchEntity resolves graph hits against live document evidence.
type PluginSearchEntity struct {
	graphRepo     interfaces.RetrieveGraphRepository
	chunkRepo     interfaces.ChunkRepository
	knowledgeRepo interfaces.KnowledgeRepository
}

// NewPluginSearchEntity creates a new plugin search entity
func NewPluginSearchEntity(
	eventManager *EventManager,
	graphRepository interfaces.RetrieveGraphRepository,
	chunkRepository interfaces.ChunkRepository,
	knowledgeRepository interfaces.KnowledgeRepository,
) *PluginSearchEntity {
	res := &PluginSearchEntity{
		graphRepo:     graphRepository,
		chunkRepo:     chunkRepository,
		knowledgeRepo: knowledgeRepository,
	}
	eventManager.Register(res)
	return res
}

// ActivationEvents returns the list of event types this plugin responds to
func (p *PluginSearchEntity) ActivationEvents() []types.EventType {
	return []types.EventType{types.ENTITY_SEARCH}
}

// OnEvent processes triggered events
func (p *PluginSearchEntity) OnEvent(ctx context.Context,
	_ types.EventType, chatManage *types.ChatManage, next func() *PluginError,
) *PluginError {
	chatManage.GraphResult = nil
	entity := chatManage.Entity
	if len(entity) == 0 {
		logger.Infof(ctx, "No entity found")
		return next()
	}

	// Graph-enabled KBs are a capability filter, not a replacement for the
	// normalized document/tag scopes in SearchTargets.
	enabledKBs := make(map[string]bool, len(chatManage.EntityKBIDs))
	for _, kbID := range chatManage.EntityKBIDs {
		enabledKBs[kbID] = true
	}
	namespaces := entityNamespaces(chatManage.SearchTargets, enabledKBs)
	if len(namespaces) == 0 {
		logger.Debugf(ctx, "No graph-enabled search targets")
		return next()
	}

	// Parallel search across multiple knowledge bases and individual files
	var group errgroup.Group
	// A tag can resolve to many files; bound the graph-store fan-out.
	group.SetLimit(4)
	var mu sync.Mutex
	var candidates []*types.GraphNode
	var graphs []entityGraphHit

	for namespace, tags := range namespaces {
		// A whole-KB query already includes its explicitly selected files.
		if kbTags, ok := namespaces[types.NameSpace{KnowledgeBase: namespace.KnowledgeBase}]; namespace.Knowledge != "" && ok && len(kbTags) == 0 {
			continue
		}
		group.Go(func() error {
			scoped := ctx
			if len(tags) > 0 {
				// The document, if any, is pinned by the namespace. Adding it
				// to the tag grant would turn an intersection into a union.
				scoped = types.WithGraphSearchScope(ctx, types.GraphSearchScope{Restricted: true, TagIDs: tags})
			} else if namespace.Knowledge != "" {
				scoped = types.WithGraphSearchScope(ctx, types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{namespace.Knowledge}})
			}
			graph, err := p.graphRepo.SearchNode(scoped, namespace, entity)
			if err != nil {
				logger.Errorf(
					ctx,
					"Failed to search entity in KB %s, knowledge %s: %v",
					namespace.KnowledgeBase,
					namespace.Knowledge,
					err,
				)
				return nil
			}
			if graph == nil {
				return nil
			}
			mu.Lock()
			candidates = append(candidates, graph.Node...)
			graphs = append(graphs, entityGraphHit{namespace, graph})
			mu.Unlock()
			return nil
		})
	}

	_ = group.Wait()

	chunkIDs := filterSeenChunk(ctx, &types.GraphData{Node: candidates}, chatManage.SearchResult)
	if len(chunkIDs) == 0 {
		logger.Infof(ctx, "No new chunk found")
		return next()
	}
	// Graph hits from an org-shared KB belong to the sharing workspace, so
	// the lookups are not tenant scoped (as for parents, #3342). The graph
	// namespaces come from this turn's targets, but stored graph evidence may
	// be stale. Recheck its current document and physical tag scope below.
	listed, err := p.chunkRepo.ListChunksByIDOnly(ctx, chunkIDs)
	if err != nil {
		logger.Errorf(ctx, "Failed to list chunks, session_id: %s, error: %v", chatManage.SessionID, err)
		return next()
	}
	chunks := make([]*types.Chunk, 0, len(listed))
	knowledgeIDs := []string{}
	for _, chunk := range listed {
		if chunk == nil || chunk.DeletedAt.Valid || !chunk.IsEnabled || (chunk.IndexStatus != "" && chunk.IndexStatus != "ready") ||
			!slices.Contains(chunkIDs, chunk.ID) || !enabledKBs[chunk.KnowledgeBaseID] || !entityChunkInScope(chunk, chatManage.SearchTargets) {
			continue
		}
		chunks = append(chunks, chunk)
		knowledgeIDs = append(knowledgeIDs, chunk.KnowledgeID)
	}
	if len(chunks) == 0 {
		if len(chatManage.SearchResult) == 0 {
			return ErrSearchNothing
		}
		return next()
	}
	knowledges, err := p.knowledgeRepo.GetKnowledgeBatchByIDOnly(ctx, knowledgeIDs)
	if err != nil {
		logger.Errorf(ctx, "Failed to list knowledge, session_id: %s, error: %v", chatManage.SessionID, err)
		return next()
	}

	knowledgeMap := map[string]*types.Knowledge{}
	for _, knowledge := range knowledges {
		if knowledge != nil {
			knowledgeMap[knowledge.ID] = knowledge
		}
	}
	var entityResults []*types.SearchResult
	valid := make(map[string]*types.Chunk)
	for _, chunk := range chunks {
		// A chunk can outlive its soft-deleted document, and a disabled
		// chunk must not come back through the graph either.
		knowledge := knowledgeMap[chunk.KnowledgeID]
		if knowledge == nil || knowledge.DeletedAt.Valid || knowledge.KnowledgeBaseID != chunk.KnowledgeBaseID ||
			(knowledge.TenantID != 0 && knowledge.TenantID != chunk.TenantID) ||
			(knowledge.ParseStatus != "" && knowledge.ParseStatus != types.ParseStatusCompleted) || !types.IsPublishedKnowledgeForAnswer(knowledge) {
			continue
		}
		valid[chunk.ID] = chunk
		entityResults = append(entityResults, chunk2SearchResult(chunk, knowledge))
	}
	chatManage.GraphResult = validatedEntityGraph(graphs, valid)
	searchutil.EnrichSearchResultsImageInfoOnly(ctx, p.chunkRepo, entityResults)
	chatManage.SearchResult = append(chatManage.SearchResult, entityResults...)
	// remove duplicate results
	chatManage.SearchResult = removeDuplicateResults(chatManage.SearchResult)
	if len(chatManage.SearchResult) == 0 {
		logger.Infof(ctx, "No new search result, session_id: %s", chatManage.SessionID)
		return ErrSearchNothing
	}
	logger.Infof(
		ctx,
		"search entity result count: %d, session_id: %s",
		len(chatManage.SearchResult),
		chatManage.SessionID,
	)
	return next()
}

// Merge tag alternatives within a namespace, retaining unrestricted grants.
func entityNamespaces(targets types.SearchTargets, enabled map[string]bool) map[types.NameSpace][]string {
	result := map[types.NameSpace][]string{}
	add := func(ns types.NameSpace, tags []string) {
		old, ok := result[ns]
		if ok && len(old) == 0 {
			return
		}
		if len(tags) == 0 {
			result[ns] = nil
			return
		}
		result[ns] = append(old, tags...)
	}
	for _, t := range targets {
		if t == nil || t.KnowledgeBaseID == "" || !enabled[t.KnowledgeBaseID] {
			continue
		}
		if t.Type == types.SearchTargetTypeKnowledgeBase && len(t.KnowledgeIDs) == 0 {
			add(types.NameSpace{KnowledgeBase: t.KnowledgeBaseID}, entityTargetTags(t))
		} else if t.Type == types.SearchTargetTypeKnowledge || t.Type == types.SearchTargetTypeKnowledgeBase {
			for _, id := range t.KnowledgeIDs {
				if id != "" {
					add(types.NameSpace{KnowledgeBase: t.KnowledgeBaseID, Knowledge: id}, t.TagIDs)
				}
			}
		}
	}
	return result
}

func entityTargetTags(t *types.SearchTarget) []string {
	if len(t.TagIDs) == 0 && len(t.KnowledgeIDs) == 0 {
		return t.ScopeTagIDs
	}
	return t.TagIDs
}

type entityGraphHit struct {
	ns    types.NameSpace
	graph *types.GraphData
}

// IDs are local to an individual graph lookup. Never let a same-name hit in
// another namespace (or a failed endpoint with a different ID) back a triple.
func validatedEntityGraph(hits []entityGraphHit, valid map[string]*types.Chunk) *types.GraphData {
	out := &types.GraphData{}
	for _, hit := range hits {
		byID := map[string]*types.GraphNode{}
		byName := map[string]*types.GraphNode{}
		for _, n := range hit.graph.Node {
			if n == nil {
				continue
			}
			node := *n
			node.Chunks = nil
			for _, id := range n.Chunks {
				c := valid[id]
				if c != nil && c.KnowledgeBaseID == hit.ns.KnowledgeBase &&
					(hit.ns.Knowledge == "" || c.KnowledgeID == hit.ns.Knowledge) &&
					(n.KnowledgeID == "" || c.KnowledgeID == n.KnowledgeID) {
					node.Chunks = append(node.Chunks, id)
				}
			}
			// Without IDs, an ambiguous name cannot establish which
			// document supplied the endpoint, even if one match was rejected.
			if node.Name != "" {
				if _, exists := byName[node.Name]; exists || len(node.Chunks) == 0 {
					byName[node.Name] = nil
				} else {
					byName[node.Name] = &node
				}
			}
			if len(node.Chunks) == 0 {
				continue
			}
			if len(node.Chunks) != len(n.Chunks) {
				node.Attributes = nil
			}
			out.Node = append(out.Node, &node)
			if node.ID != "" {
				byID[node.ID] = &node
			}
		}
		endpoint := func(id, name string) *types.GraphNode {
			if id != "" {
				return byID[id]
			}
			return byName[name]
		}
		for _, rel := range hit.graph.Relation {
			if rel == nil {
				continue
			}
			src, dst := endpoint(rel.SourceID, rel.Node1), endpoint(rel.TargetID, rel.Node2)
			if src != nil && dst != nil {
				edge := *rel
				edge.Node1, edge.Node2 = src.Name, dst.Name
				out.Relation = append(out.Relation, &edge)
			}
		}
	}
	if len(out.Node) == 0 {
		return nil
	}
	return out
}

func entityChunkInScope(chunk *types.Chunk, targets types.SearchTargets) bool {
	for _, target := range targets {
		if target == nil || target.KnowledgeBaseID != chunk.KnowledgeBaseID {
			continue
		}
		if target.Type != types.SearchTargetTypeKnowledgeBase && target.Type != types.SearchTargetTypeKnowledge {
			continue
		}
		if (target.Type == types.SearchTargetTypeKnowledge || len(target.KnowledgeIDs) > 0) && !slices.Contains(target.KnowledgeIDs, chunk.KnowledgeID) {
			continue
		}
		if tags := entityTargetTags(target); len(tags) == 0 || slices.Contains(tags, chunk.TagID) {
			return true
		}
	}
	return false
}

// maxEntityChunks bounds the chunks graph entity search adds to a turn.
const maxEntityChunks = 30

// filterSeenChunk filters seen chunks from the graph
func filterSeenChunk(ctx context.Context, graph *types.GraphData, searchResult []*types.SearchResult) []string {
	seen := map[string]bool{}
	for _, chunk := range searchResult {
		seen[chunk.ID] = true
	}
	logger.Infof(ctx, "filterSeenChunk: seen count: %d", len(seen))

	chunkIDs := []string{}
	for _, node := range graph.Node {
		if node == nil {
			continue
		}
		for _, chunkID := range node.Chunks {
			// Every chunk of every matched node was fetched and passed on;
			// entity search runs on an empty result list, so nothing was
			// ever filtered as seen. Cap it.
			if len(chunkIDs) >= maxEntityChunks {
				break
			}
			if chunkID == "" || seen[chunkID] {
				continue
			}
			seen[chunkID] = true
			chunkIDs = append(chunkIDs, chunkID)
		}
	}
	logger.Infof(ctx, "filterSeenChunk: new chunkIDs count: %d", len(chunkIDs))
	return chunkIDs
}

// chunk2SearchResult converts a chunk to a search result.
//
// Graph hits come from entity lookups, not similarity search, so they have no
// retrieval score. They used to carry a fixed 1.0, which ranked them above
// every scored hit whenever rerank did not run. With 0 they fill the slots
// scored hits leave; when rerank runs, CompositeScore substitutes the model
// score for the missing retrieval score.
func chunk2SearchResult(chunk *types.Chunk, knowledge *types.Knowledge) *types.SearchResult {
	return &types.SearchResult{
		ID:                      chunk.ID,
		Content:                 chunk.Content,
		ContentRevision:         chunk.ContentRevision,
		KnowledgeID:             chunk.KnowledgeID,
		ChunkIndex:              chunk.ChunkIndex,
		KnowledgeTitle:          knowledge.Title,
		StartAt:                 chunk.StartAt,
		EndAt:                   chunk.EndAt,
		Seq:                     chunk.ChunkIndex,
		Score:                   0,
		MatchType:               types.MatchTypeGraph,
		Metadata:                knowledge.GetMetadata(),
		ChunkType:               string(chunk.ChunkType),
		ParentChunkID:           chunk.ParentChunkID,
		ImageInfo:               chunk.ImageInfo,
		KnowledgeFilename:       knowledge.FileName,
		KnowledgeSource:         knowledge.Source,
		KnowledgeChannel:        knowledge.Channel,
		KnowledgeDescription:    knowledge.Description,
		KnowledgeCustomMetadata: knowledge.CustomMetadataText(),
		ChunkMetadata:           chunk.Metadata,
		KnowledgeBaseID:         knowledge.KnowledgeBaseID,
		SourceLocators:          chunk.SourceLocators,
	}
}
