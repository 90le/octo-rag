package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/types"
)

// The release discriminator is never a raw-original grant. IM workers
// still have the empty text-only revision in their execution context.
type evidenceReleaseKey struct{}

func evidenceRelease(ctx context.Context) string {
	if revision, ok := ctx.Value(evidenceReleaseKey{}).(string); ok {
		return revision
	}
	revision, _ := types.IMOriginalsFromContext(ctx)
	return revision
}

// Use the hydrated versions, including enrichment and reranking, so a prior
// candidate version or unreturned rank cannot stand in for the actual source.
func rememberSharedEvidence(ctx context.Context, docs map[string]*types.Knowledge, chunks map[string]*types.Chunk) error {
	scope, ok := ctx.Value(childSearchScopeKey{}).(childSearchScope)
	b, _ := collaboration.EvidenceBinding(ctx)
	if !ok || b == nil || b.Runtime == nil || len(scope.owners) == 0 {
		return nil
	}
	_, scoped := types.IMOriginalsFromContext(ctx)
	release := evidenceRelease(ctx)
	var proofs []collaboration.EvidenceVersion
	for _, c := range chunks {
		if c == nil || c.TenantID != b.Scope.TenantID || scope.owners[c.KnowledgeBaseID] != c.TenantID || c.Content == "" || !c.IsEnabled || c.DeletedAt.Valid {
			continue
		}
		d := docs[c.KnowledgeID]
		if !types.IsCurrentReferenceDocument(d) || d.TenantID != c.TenantID || d.KnowledgeBaseID != c.KnowledgeBaseID {
			continue
		}
		version := evidenceVersion(d, c, sha256.Sum256([]byte(c.Content)))
		proofs = append(proofs, collaboration.EvidenceVersion{Library: c.KnowledgeBaseID, Document: c.KnowledgeID, Chunk: c.ID, Version: hex.EncodeToString(version[:]), Release: release, Scoped: scoped})
	}
	return b.RememberEvidence(ctx, proofs)
}

// Only the leader consumes every worker's results. Resolve all documents
// through live shared-access checks before loading any chunks, in two batches.
func (h *agentHistoryEvidence) currentShared(ctx context.Context, refs []collaboration.EvidenceVersion) bool {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || h.documents == nil || h.chunks == nil || len(refs) == 0 {
		return false
	}
	_, scoped := types.IMOriginalsFromContext(ctx)
	release := evidenceRelease(ctx)
	docIDs, chunkIDs := make([]string, 0, len(refs)), make([]string, 0, len(refs))
	proof := make(map[string]collaboration.EvidenceVersion, len(refs))
	for _, r := range refs {
		if r.Scoped != scoped || r.Release != release || !chatpipeline.PermitsHistoryRef(ctx, h.targets, sharedReference(r), nil) {
			return false
		}
		r.Member = ""
		if previous, ok := proof[r.Chunk]; ok {
			if previous != r {
				return false
			}
			continue
		}
		docIDs = append(docIDs, r.Document)
		chunkIDs = append(chunkIDs, r.Chunk)
		proof[r.Chunk] = r
	}
	docs, err := h.documents.GetKnowledgeBatchWithSharedAccess(ctx, tenant, docIDs)
	if err != nil {
		return false
	}
	current := make(map[string]*types.Knowledge, len(docs))
	for _, d := range docs {
		if types.IsCurrentReferenceDocument(d) && d.TenantID == tenant {
			current[d.ID] = d
		}
	}
	for _, r := range proof {
		if d := current[r.Document]; d == nil || d.KnowledgeBaseID != r.Library {
			return false
		}
	}
	repo := h.chunks.GetRepository()
	if repo == nil {
		return false
	}
	rows, err := repo.ListChunksByID(ctx, tenant, chunkIDs)
	if err != nil {
		return false
	}
	for _, c := range rows {
		if c == nil {
			return false
		}
		r, ok := proof[c.ID]
		if !ok || !chatpipeline.PermitsHistoryRef(ctx, h.targets, sharedReference(r), c) {
			return false
		}
		d := current[r.Document]
		ref := sharedReference(r)
		ref.Content, ref.ContentRevision = c.Content, c.ContentRevision
		if !types.MatchesReferenceChunk(d, c, ref) {
			return false
		}
		v := evidenceVersion(d, c, sha256.Sum256([]byte(c.Content)))
		if hex.EncodeToString(v[:]) != r.Version {
			return false
		}
		delete(proof, c.ID)
	}
	return len(proof) == 0 && ctx.Err() == nil
}

func sharedReference(r collaboration.EvidenceVersion) *types.SearchResult {
	return &types.SearchResult{ID: r.Chunk, KnowledgeID: r.Document, KnowledgeBaseID: r.Library}
}
