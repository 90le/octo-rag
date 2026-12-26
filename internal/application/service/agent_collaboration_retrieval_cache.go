package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// Limit both the total retained bytes and the number of concurrent fills.
// No request, model input, embedding, document text or grant is retained.
const (
	childRecallTTL        = 10 * time.Second
	maxChildRecallEntries = 64
	maxChildRecallBytes   = 128 << 10
)

type childSearchScope struct {
	targets [32]byte
	owners  map[string]uint64
}

// The authorized targets come from the attenuated worker configuration,
// never a tool parameter. An empty selection does not enable caching.
func withChildSearchScope(ctx context.Context, targets types.SearchTargets) context.Context {
	raw, err := json.Marshal(targets)
	var scope childSearchScope
	if err == nil && len(targets) > 0 {
		scope = childSearchScope{sha256.Sum256(raw), targets.GetKBTenantMap()}
	}
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.childSearchScope = scope
		s.hasChildSearchScope = true
	})
}

func childSearchScopeFromContext(ctx context.Context) (childSearchScope, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasChildSearchScope {
		return s.childSearchScope, true
	}
	return childSearchScope{}, false
}

type childRecallCache struct {
	mu      sync.Mutex
	entries map[[32]byte]*childRecallEntry
}

type childRecallEntry struct {
	ready   chan struct{}
	expires time.Time
	data    []byte
}

type childRecallQuery struct {
	key     [32]byte
	service *knowledgeBaseService
	binding *collaboration.Binding
}

func (s *knowledgeBaseService) childRecallQuery(ctx context.Context, kb *types.KnowledgeBase, params types.SearchParams, g *storeGroup) *childRecallQuery {
	scope, ok := childSearchScopeFromContext(ctx)
	if !ok || s.childRecall == nil || scope.owners[kb.ID] != kb.TenantID ||
		kb.Type == types.KnowledgeBaseTypeFAQ || g.imageRecall() || types.RequiresCompleteRetrieval(ctx) {
		return nil
	}
	b, generation := collaboration.EvidenceBinding(ctx)
	if b == nil ||
		b.Scope.ID == "" || b.Scope.SessionID == "" || b.Scope.UserID == "" || b.Scope.TenantID == 0 {
		return nil
	}
	// Foreign and key-scoped reads may have separate revocable grants.
	// They always take the uncached path, as do strict evidence handoffs.
	caller := types.CallerFromContext(ctx)
	principal, valid := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	_, keyScoped := types.TenantAPIKeyScopeFromContext(ctx)
	if !valid || keyScoped || caller.UserID == "" || caller.TenantID != b.Scope.TenantID ||
		tenant != b.Scope.TenantID || kb.TenantID != tenant || g.OwnerTenantID != tenant ||
		!types.IMKnowledgeScopeAllows(ctx, kb.ID) {
		return nil
	}
	// Include the physical query as well as logical tags and document
	// restrictions. Two siblings need not have the same effective grants.
	release, scoped := types.IMOriginalsFromContext(ctx)
	raw, err := json.Marshal([]any{
		b.Scope, generation, release, scoped, evidenceRelease(ctx), caller, principal, types.PrincipalAuthSourceFromContext(ctx),
		types.AccessLevelFromContext(ctx), types.HasIMKnowledgeScope(ctx), scope.targets,
		kb.ID, kb.UpdatedAt, kb.EmbeddingModelID, g.StoreID, g.BaseParams, params,
	})
	if err != nil {
		return nil
	}
	return &childRecallQuery{key: sha256.Sum256(raw), service: s, binding: b}
}

func evidenceVersion(doc *types.Knowledge, c *types.Chunk, body [32]byte) [32]byte {
	raw, _ := json.Marshal([]any{doc.OctoContentRevision, doc.UpdatedAt.UnixNano(), c.ContentRevision, c.TagID, body})
	return sha256.Sum256(raw)
}

// One fill per key. Followers can cancel independently. On a failed fill
// each follower uses its own request instead of inheriting a sibling's error.
func (c *childRecallCache) acquire(key [32]byte, now time.Time) (*childRecallEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, entry := range c.entries {
		if !now.Before(entry.expires) {
			delete(c.entries, id)
		}
	}
	if entry := c.entries[key]; entry != nil {
		return entry, false
	}
	if len(c.entries) >= maxChildRecallEntries {
		return nil, false
	}
	if c.entries == nil {
		c.entries = make(map[[32]byte]*childRecallEntry)
	}
	entry := &childRecallEntry{ready: make(chan struct{}), expires: now.Add(childRecallTTL)}
	c.entries[key] = entry
	return entry, true
}

func (g *storeGroup) retrievePool(ctx context.Context, params []types.RetrieveParams, phase string) ([]*types.RetrieveResult, error) {
	q := g.childRecall
	if q == nil || phase != "initial" {
		return g.Engine.Retrieve(ctx, params)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cache := q.service.childRecall
	entry, owner := cache.acquire(q.key, time.Now())
	if entry == nil {
		return g.Engine.Retrieve(ctx, params)
	}
	if !owner {
		timer := time.NewTimer(time.Until(entry.expires))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return g.Engine.Retrieve(ctx, params)
		case <-entry.ready:
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(entry.data) > 0 && time.Now().Before(entry.expires) {
			hits, err := q.restore(ctx, g, entry.data)
			if err != nil || hits == nil || totalHits(hits) == 0 {
				cache.drop(q.key, entry)
			}
			if err != nil {
				return nil, err
			}
			if err := q.binding.CheckEvidenceOwner(ctx); err != nil {
				return nil, err
			}
			if hits != nil && time.Now().Before(entry.expires) {
				return hits, nil
			}
		}
		return g.Engine.Retrieve(ctx, params)
	}
	defer func() {
		if len(entry.data) == 0 {
			cache.drop(q.key, entry)
		}
		close(entry.ready)
	}()
	result, err := g.Engine.Retrieve(ctx, params)
	if err == nil && ctx.Err() == nil && completeStoreReply(params, result) && totalHits(result) > 0 {
		entry.data = q.encodeChildRanks(ctx, g, result)
	}
	return result, err
}

func (c *childRecallCache) drop(key [32]byte, entry *childRecallEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] == entry {
		delete(c.entries, key)
	}
}

// A detached copy is necessary because score normalization and fusion mutate
// the index rows. Matched text is represented only by its fingerprint.
type childRanks struct {
	Results  []*types.RetrieveResult
	Digests  map[string][32]byte
	Versions map[string][32]byte
}

func (q *childRecallQuery) encodeChildRanks(ctx context.Context, g *storeGroup, results []*types.RetrieveResult) []byte {
	ranks := childRanks{Digests: map[string][32]byte{}}
	for _, result := range results {
		group := *result
		group.Results = make([]*types.IndexWithScore, 0, len(result.Results))
		for _, hit := range result.Results {
			if hit.KnowledgeBaseID != g.KBIDs[0] || hit.KnowledgeID == "" || hit.ChunkID == "" {
				return nil
			}
			row := *hit
			digest := sha256.Sum256([]byte(row.Content))
			if prior, ok := ranks.Digests[row.ChunkID]; ok && prior != digest {
				return nil
			}
			ranks.Digests[row.ChunkID] = digest
			row.Content = ""
			group.Results = append(group.Results, &row)
		}
		ranks.Results = append(ranks.Results, &group)
	}
	// Also bind empty-text vector hits to the current authoritative bytes.
	if valid, err := q.checkRanks(ctx, g, &ranks, true); err != nil || !valid {
		return nil
	}
	raw, err := json.Marshal(ranks)
	if err != nil || len(raw) > maxChildRecallBytes {
		return nil
	}
	return raw
}

func (q *childRecallQuery) restore(ctx context.Context, g *storeGroup, data []byte) ([]*types.RetrieveResult, error) {
	var ranks childRanks
	if json.Unmarshal(data, &ranks) != nil {
		return nil, nil
	}
	valid, err := q.checkRanks(ctx, g, &ranks, false)
	if err != nil || !valid {
		return nil, err
	}
	return ranks.Results, ctx.Err()
}

func (q *childRecallQuery) checkRanks(ctx context.Context, g *storeGroup, ranks *childRanks, fill bool) (bool, error) {
	ids := make([]string, 0, len(ranks.Digests))
	for id := range ranks.Digests {
		ids = append(ids, id)
	}
	chunks, err := q.service.chunkRepo.ListChunksByID(ctx, g.OwnerTenantID, ids)
	if err != nil {
		return false, err
	}
	byID := make(map[string]*types.Chunk, len(chunks))
	for _, chunk := range chunks {
		if q.service.isSearchableChunk(chunk) && !chunk.DeletedAt.Valid && chunk.TenantID == g.OwnerTenantID && chunk.KnowledgeBaseID == g.KBIDs[0] {
			byID[chunk.ID] = chunk
		}
	}
	docIDs := make([]string, 0, len(byID))
	for _, c := range byID {
		docIDs = append(docIDs, c.KnowledgeID)
	}
	if len(docIDs) == 0 {
		return false, nil
	}
	docs, err := q.service.kgRepo.GetKnowledgeBatch(ctx, g.OwnerTenantID, docIDs)
	if err != nil {
		return false, err
	}
	current := make(map[string]*types.Knowledge, len(docs))
	for _, doc := range docs {
		if types.IsCurrentReferenceDocument(doc) && doc.TenantID == g.OwnerTenantID && doc.KnowledgeBaseID == g.KBIDs[0] {
			current[doc.ID] = doc
		}
	}
	if fill {
		ranks.Versions = make(map[string][32]byte, len(ids))
	}
	empty := sha256.Sum256(nil)
	for _, result := range ranks.Results {
		for _, hit := range result.Results {
			chunk := byID[hit.ChunkID]
			if chunk == nil || chunk.KnowledgeID != hit.KnowledgeID || chunk.TagID != hit.TagID {
				return false, nil
			}
			doc := current[chunk.KnowledgeID]
			if doc == nil {
				// Invalidate the whole ranking. Retain the empty response
				// shape for an entirely unpublished candidate set.
				if !fill && len(current) == 0 {
					for _, group := range ranks.Results {
						group.Results = nil
					}
					return true, nil
				}
				return false, nil
			}
			body := sha256.Sum256([]byte(chunk.Content))
			version := evidenceVersion(doc, chunk, body)
			if fill {
				ranks.Versions[hit.ChunkID] = version
			} else if ranks.Versions[hit.ChunkID] != version {
				return false, nil
			}
			if digest := ranks.Digests[hit.ChunkID]; digest != empty {
				if body != digest {
					return false, nil
				}
				if !fill {
					hit.Content = chunk.Content
				}
			}
		}
	}
	return true, ctx.Err()
}
