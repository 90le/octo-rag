package chatpipeline

import (
	"context"
	"slices"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Both the normal history loader and the query-rewrite fallback use this gate.
// Persisted text is a record of a past turn, not authority for a new one.
type historyScope struct {
	documents interfaces.KnowledgeService
	chunks    interfaces.ChunkRepository
}

// permitsHistoryRef uses only this turn's resolved targets. A missing target
// must not fall back to raw request IDs. Tag-scoped FAQ references cannot be
// reused without checking their current chunk tag.
func permitsHistoryRef(ctx context.Context, targets types.SearchTargets, ref *types.SearchResult, c *types.Chunk) bool {
	if ref == nil || ref.KnowledgeBaseID == "" || ref.KnowledgeID == "" || ref.ID == "" ||
		!types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
		return false
	}
	if key, ok := types.TenantAPIKeyScopeFromContext(ctx); ok && !key.AllowsKnowledgeBase(ref.KnowledgeBaseID) {
		return false
	}
	for _, t := range targets {
		if t == nil || t.TenantID == 0 || t.KnowledgeBaseID != ref.KnowledgeBaseID {
			continue
		}
		if t.Type != types.SearchTargetTypeKnowledgeBase && t.Type != types.SearchTargetTypeKnowledge {
			continue
		}
		if (t.Type == types.SearchTargetTypeKnowledge || len(t.KnowledgeIDs) > 0) && !slices.Contains(t.KnowledgeIDs, ref.KnowledgeID) {
			continue
		}
		if c != nil && (c.TenantID != t.TenantID || len(t.TagIDs) > 0 && !slices.Contains(t.TagIDs, c.TagID)) {
			continue
		}
		return true
	}
	return false
}

// Fetch only chunks belonging to authorized documents, in their owning
// workspace. A failed shared-workspace read drops only dependent rounds.
func (v historyScope) current(ctx context.Context, cm *types.ChatManage, history []*types.History) (map[string]*types.Knowledge, map[string]*types.Chunk) {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || v.documents == nil || v.chunks == nil {
		return nil, nil
	}
	var ids []string
	refs := make(map[string][]*types.SearchResult)
	for _, h := range history {
		if h == nil {
			continue
		}
		for _, r := range h.KnowledgeReferences {
			if permitsHistoryRef(ctx, cm.SearchTargets, r, nil) {
				if len(refs[r.KnowledgeID]) == 0 {
					ids = append(ids, r.KnowledgeID)
				}
				refs[r.KnowledgeID] = append(refs[r.KnowledgeID], r)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := v.documents.GetKnowledgeBatchWithSharedAccess(ctx, tenant, ids)
	if err != nil {
		return nil, nil
	}
	docs := map[string]*types.Knowledge{}
	byTenant := map[uint64][]string{}
	for _, k := range rows {
		if k == nil || !types.IsPublishedKnowledgeForAnswer(k) || k.DeletedAt.Valid ||
			k.ParseStatus == types.ParseStatusDeleting || k.ParseStatus == types.ParseStatusCancelled {
			continue
		}
		for _, r := range refs[k.ID] {
			if k.KnowledgeBaseID == r.KnowledgeBaseID && k.TenantID != 0 {
				docs[k.ID] = k
				byTenant[k.TenantID] = append(byTenant[k.TenantID], r.ID)
			}
		}
	}
	chunks := map[string]*types.Chunk{}
	for owner, chunkIDs := range byTenant {
		live, err := v.chunks.ListChunksByID(ctx, owner, chunkIDs)
		if err != nil {
			continue
		}
		for _, c := range live {
			if c != nil && c.TenantID == owner {
				chunks[c.ID] = c
			}
		}
	}
	return docs, chunks
}

func (v historyScope) visible(ctx context.Context, cm *types.ChatManage, history []*types.History) []*types.History {
	docs, chunks := v.current(ctx, cm, history)
	// A mixed answer may quote any of its references. Never send the old
	// answer to the model if even one reference cannot be verified.
	var visible []*types.History
rounds:
	for _, h := range history {
		if h == nil {
			continue
		}
		if len(h.KnowledgeReferences) == 0 {
			visible = append(visible, h)
			continue
		}
		next := *h
		next.KnowledgeReferences = nil
		for _, r := range h.KnowledgeReferences {
			if r == nil {
				continue rounds
			}
			k, c := docs[r.KnowledgeID], chunks[r.ID]
			// Stored SearchResult JSON omits ContentRevision. Check the body even
			// when both revisions are zero. Never trust a merged body as a single hit.
			if k == nil || c == nil || !permitsHistoryRef(ctx, cm.SearchTargets, r, c) ||
				k.TenantID != c.TenantID || k.KnowledgeBaseID != r.KnowledgeBaseID || c.KnowledgeBaseID != k.KnowledgeBaseID ||
				c.KnowledgeID != k.ID || c.DeletedAt.Valid || !c.IsEnabled || (c.IndexStatus != "" && c.IndexStatus != "ready") ||
				c.Content == "" || c.Content != r.Content || c.ContentRevision != r.ContentRevision ||
				len(r.SubChunkID) > 0 || len(r.MatchedImages) > 0 || len(r.EvidenceHandles) > 0 {
				continue rounds
			}
			// Never replay stale filenames, sources, implicit links or metadata.
			next.KnowledgeReferences = append(next.KnowledgeReferences, &types.SearchResult{
				ID: c.ID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, KnowledgeTitle: k.Title,
				KnowledgeFilename: k.FileName, KnowledgeSource: k.Source, KnowledgeChannel: k.Channel,
				Content: c.Content, ContentRevision: c.ContentRevision, ChunkIndex: c.ChunkIndex,
				ChunkType: string(c.ChunkType), ParentChunkID: c.ParentChunkID, ChunkMetadata: c.Metadata,
				ImageInfo: c.ImageInfo, StartAt: c.StartAt, EndAt: c.EndAt, SourceLocators: c.SourceLocators, Score: r.Score,
			})
		}
		visible = append(visible, &next)
	}
	return visible
}
