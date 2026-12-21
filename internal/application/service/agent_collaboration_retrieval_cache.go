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

type childSearchScopeKey struct{}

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
	return context.WithValue(ctx, childSearchScopeKey{}, scope)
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
}

func (s *knowledgeBaseService) childRecallQuery(ctx context.Context, kb *types.KnowledgeBase, params types.SearchParams, g *storeGroup) *childRecallQuery {
	scope, ok := ctx.Value(childSearchScopeKey{}).(childSearchScope)
	if !ok || s.childRecall == nil || scope.owners[kb.ID] != kb.TenantID ||
		kb.Type == types.KnowledgeBaseTypeFAQ || g.imageRecall() || types.RequiresCompleteRetrieval(ctx) {
		return nil
	}
	b := collaboration.FromContext(ctx)
	if b == nil || b.Child == nil || b.Closing || b.Scope != b.Child.Scope ||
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
	raw, err := json.Marshal([]any{
		b.Scope, caller, principal, types.PrincipalAuthSourceFromContext(ctx),
		types.AccessLevelFromContext(ctx), types.HasIMKnowledgeScope(ctx), scope.targets,
		kb.ID, kb.UpdatedAt, kb.EmbeddingModelID, g.StoreID, g.BaseParams, params,
	})
	if err != nil {
		return nil
	}
	return &childRecallQuery{sha256.Sum256(raw), s}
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
			if err != nil || hits != nil {
				return hits, err
			}
		}
		return g.Engine.Retrieve(ctx, params)
	}
	defer func() {
		if len(entry.data) == 0 {
			cache.mu.Lock()
			if cache.entries[q.key] == entry {
				delete(cache.entries, q.key)
			}
			cache.mu.Unlock()
		}
		close(entry.ready)
	}()
	result, err := g.Engine.Retrieve(ctx, params)
	if err == nil && ctx.Err() == nil && completeStoreReply(params, result) && totalHits(result) > 0 {
		entry.data = encodeChildRanks(g, result)
	}
	return result, err
}

// A detached copy is necessary because score normalization and fusion mutate
// the index rows. Matched text is represented only by its fingerprint.
type childRanks struct {
	Results []*types.RetrieveResult
	Digests map[string][32]byte
}

func encodeChildRanks(g *storeGroup, results []*types.RetrieveResult) []byte {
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
	ids := make([]string, 0, len(ranks.Digests))
	for id := range ranks.Digests {
		ids = append(ids, id)
	}
	chunks, err := q.service.chunkRepo.ListChunksByID(ctx, g.OwnerTenantID, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*types.Chunk, len(chunks))
	for _, chunk := range chunks {
		if q.service.isSearchableChunk(chunk) && !chunk.DeletedAt.Valid && chunk.TenantID == g.OwnerTenantID && chunk.KnowledgeBaseID == g.KBIDs[0] {
			byID[chunk.ID] = chunk
		}
	}
	empty := sha256.Sum256(nil)
	for _, result := range ranks.Results {
		for _, hit := range result.Results {
			chunk := byID[hit.ChunkID]
			if chunk == nil || chunk.KnowledgeID != hit.KnowledgeID || chunk.TagID != hit.TagID {
				return nil, nil
			}
			if digest := ranks.Digests[hit.ChunkID]; digest != empty {
				if sha256.Sum256([]byte(chunk.Content)) != digest {
					return nil, nil
				}
				hit.Content = chunk.Content
			}
		}
	}
	return ranks.Results, ctx.Err()
}
