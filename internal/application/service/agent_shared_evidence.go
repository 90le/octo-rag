package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/types"
)

// The release discriminator is never a raw-original grant. IM workers
// still have the empty text-only revision in their execution context.
func evidenceRelease(ctx context.Context) string {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasEvidenceRelease {
		return s.evidenceRelease
	}
	revision, _ := types.IMOriginalsFromContext(ctx)
	return revision
}

// Use the hydrated versions, including enrichment and reranking, so a prior
// candidate version or unreturned rank cannot stand in for the actual source.
func rememberSharedEvidence(ctx context.Context, docs map[string]*types.Knowledge, chunks map[string]*types.Chunk) error {
	scope, ok := childSearchScopeFromContext(ctx)
	b, _ := collaboration.EvidenceBinding(ctx)
	if !ok || b == nil || b.Runtime == nil || len(scope.owners) == 0 {
		return nil
	}
	return b.RememberEvidence(ctx, sharedChunkProofs(ctx, scope.owners, docs, chunks))
}

func sharedChunkProofs(ctx context.Context, owners map[string]uint64, docs map[string]*types.Knowledge, chunks map[string]*types.Chunk) []collaboration.EvidenceVersion {
	_, scoped := types.IMOriginalsFromContext(ctx)
	release := evidenceRelease(ctx)
	var proofs []collaboration.EvidenceVersion
	for _, c := range chunks {
		if c == nil || c.TenantID == 0 || owners[c.KnowledgeBaseID] != c.TenantID || c.Content == "" || !c.IsEnabled || c.DeletedAt.Valid {
			continue
		}
		d := docs[c.KnowledgeID]
		if !types.IsCurrentReferenceDocument(d) || d.TenantID != c.TenantID || d.KnowledgeBaseID != c.KnowledgeBaseID {
			continue
		}
		version := evidenceVersion(d, c, sha256.Sum256([]byte(c.Content)))
		proofs = append(proofs, collaboration.EvidenceVersion{Library: c.KnowledgeBaseID, Document: c.KnowledgeID, Chunk: c.ID, Version: hex.EncodeToString(version[:]), Release: release, Scoped: scoped})
	}
	return proofs
}

// Re-read the raw rows together. Compare the actual model view (including
// IM redactions), then store the same raw-row fingerprint used by retrieval.
func (h *agentHistoryEvidence) rememberDocument(ctx context.Context, k *types.Knowledge, refs types.References) error {
	b, _ := collaboration.EvidenceBinding(ctx)
	if b == nil || b.Runtime == nil {
		return nil
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	scope, ok := childSearchScopeFromContext(ctx)
	if !ok || k == nil || tenant == 0 || k.TenantID == 0 || tenant != b.Scope.TenantID || scope.owners[k.KnowledgeBaseID] != k.TenantID || h.chunks == nil {
		return collaboration.ErrScope
	}
	repo := h.chunks.GetRepository()
	if repo == nil {
		return collaboration.ErrScope
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		if !chatpipeline.PermitsHistoryRef(ctx, h.targets, ref, nil) {
			return collaboration.ErrScope
		}
		ids = append(ids, ref.ID)
	}
	rows, err := repo.ListChunksByID(ctx, k.TenantID, ids)
	if err != nil {
		return err
	}
	current := make(map[string]*types.Chunk, len(rows))
	for _, row := range rows {
		if row != nil {
			current[row.ID] = row
		}
	}
	verified := make(map[string]*types.Chunk, len(refs))
	for _, ref := range refs {
		row := current[ref.ID]
		p := tools.ResultPageProof{ID: ref.ID, KnowledgeID: ref.KnowledgeID, KnowledgeBaseID: ref.KnowledgeBaseID, ContentRevision: ref.ContentRevision, Digest: sha256.Sum256([]byte(ref.Content))}
		if !p.Current(ctx, k, row) || !chatpipeline.PermitsHistoryRef(ctx, h.targets, ref, row) {
			return collaboration.ErrScope
		}
		verified[ref.ID] = row
	}
	return rememberSharedEvidence(ctx, map[string]*types.Knowledge{k.ID: k}, verified)
}

// Physical original reads have no index chunk provenance. Bind the accepted
// page output to the live document version and approved original digest so a
// replacement, revocation or release change blocks derived answers and files.
func (h *agentHistoryEvidence) rememberDocumentVersion(
	ctx context.Context, k *types.Knowledge, expectedVersion, expectedDigest, pages string,
) error {
	b, _ := collaboration.EvidenceBinding(ctx)
	if b == nil || b.Runtime == nil {
		return nil
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	scope, ok := childSearchScopeFromContext(ctx)
	if !ok || k == nil || tenant == 0 || k.TenantID == 0 || tenant != b.Scope.TenantID ||
		scope.owners[k.KnowledgeBaseID] != k.TenantID || h.documents == nil ||
		expectedVersion == "" || len(expectedDigest) != 64 || !types.ValidateDocumentPages(pages) ||
		types.KnowledgeDistributionFingerprint(k) != expectedVersion {
		return collaboration.ErrScope
	}
	rows, err := h.documents.GetKnowledgeBatchWithSharedAccess(ctx, tenant, []string{k.ID})
	if err != nil {
		return err
	}
	var live *types.Knowledge
	for _, row := range rows {
		if row != nil && row.ID == k.ID {
			live = row
			break
		}
	}
	if live == nil || !types.IsCurrentReferenceDocument(live) || live.TenantID != k.TenantID ||
		live.KnowledgeBaseID != k.KnowledgeBaseID || live.FilePath != k.FilePath ||
		live.FileHash != k.FileHash || types.KnowledgeDistributionFingerprint(live) != expectedVersion ||
		!types.IMKnowledgeScopeAllows(ctx, live.KnowledgeBaseID) {
		return collaboration.ErrScope
	}
	if key, ok := types.TenantAPIKeyScopeFromContext(ctx); ok && !key.AllowsKnowledgeBase(live.KnowledgeBaseID) {
		return collaboration.ErrScope
	}
	if _, err := tools.AuthorizeLoadedKnowledge(ctx, h.targets, live, h.documents); err != nil {
		return collaboration.ErrScope
	}
	digest, err := types.RecheckIMOriginal(ctx, live.KnowledgeBaseID, live.ID, live.FilePath)
	if err != nil || len(digest) != 64 || digest != expectedDigest {
		return collaboration.ErrScope
	}
	_, scoped := types.IMOriginalsFromContext(ctx)
	if !scoped {
		return collaboration.ErrScope
	}
	return b.RememberEvidence(ctx, []collaboration.EvidenceVersion{{
		Library: live.KnowledgeBaseID, Document: live.ID, Version: expectedVersion,
		Digest: digest, Pages: pages, Release: evidenceRelease(ctx), Scoped: scoped,
	}})
}

// FAQ entries store their grants on the chunk, not in document tag relations.
func (h *agentHistoryEvidence) sharedChunkTags(ctx context.Context, docs map[string]*types.Knowledge) (map[string][]*types.KnowledgeTag, error) {
	for _, target := range h.targets {
		if target == nil || (len(target.TagIDs) == 0 && len(target.ScopeTagIDs) == 0) {
			continue
		}
		var ids []string
		for id, d := range docs {
			if d != nil && d.Type != types.KnowledgeTypeFAQ {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return nil, nil
		}
		return h.documents.GetKnowledgeTags(ctx, ids)
	}
	return nil, nil
}

// Check one target at a time so grants from unrelated targets cannot be combined.
func (h *agentHistoryEvidence) permitsSharedChunk(ctx context.Context, ref *types.SearchResult, d *types.Knowledge, c *types.Chunk, tags map[string][]*types.KnowledgeTag) bool {
	if c == nil || !chatpipeline.PermitsHistoryRef(ctx, h.targets, ref, nil) {
		return false
	}
	isFAQ := d != nil && d.Type == types.KnowledgeTypeFAQ && c.ChunkType == types.ChunkTypeFAQ
	for _, target := range h.targets {
		if target == nil || target.TenantID != c.TenantID || target.KnowledgeBaseID != c.KnowledgeBaseID ||
			(target.Type != types.SearchTargetTypeKnowledgeBase && target.Type != types.SearchTargetTypeKnowledge) {
			continue
		}
		if (target.Type == types.SearchTargetTypeKnowledge || len(target.KnowledgeIDs) > 0) && !slices.Contains(target.KnowledgeIDs, c.KnowledgeID) {
			continue
		}
		if len(target.TagIDs) == 0 && len(target.ScopeTagIDs) == 0 {
			return true
		}
		if isFAQ {
			if c.TagID != "" && (len(target.TagIDs) == 0 || slices.Contains(target.TagIDs, c.TagID)) &&
				(len(target.ScopeTagIDs) == 0 || slices.Contains(target.ScopeTagIDs, c.TagID)) {
				return true
			}
			continue
		}
		for _, tag := range tags[c.KnowledgeID] {
			if tag == nil || tag.ID == "" || tag.TenantID != c.TenantID || tag.KnowledgeBaseID != c.KnowledgeBaseID ||
				(c.TagID != "" && c.TagID != tag.ID) {
				continue
			}
			if slices.Contains(target.TagIDs, tag.ID) || slices.Contains(target.ScopeTagIDs, tag.ID) {
				return true
			}
		}
	}
	return false
}

func (h *agentHistoryEvidence) rememberWikiGraph(ctx context.Context, refs types.References) error {
	return h.rememberLinkedWiki(ctx, nil, refs)
}

func (h *agentHistoryEvidence) rememberWiki(ctx context.Context, evidence []types.WikiReadEvidence) error {
	if len(evidence) == 0 {
		return nil
	}
	return h.rememberLinkedWiki(ctx, evidence, nil)
}

// A linked page and its exclusive mentions must enter the collaboration
// store together. All live reads precede the single, retryable store change.
func (h *agentHistoryEvidence) rememberLinkedWiki(ctx context.Context, wiki []types.WikiReadEvidence, graphRefs types.References) error {
	b, _ := collaboration.EvidenceBinding(ctx)
	if b == nil || b.Runtime == nil {
		return nil
	}
	var proofs []collaboration.EvidenceVersion
	if len(wiki) > 0 {
		pages, err := h.wikiProofs(ctx, b.Scope.TenantID, wiki)
		if err != nil {
			return err
		}
		proofs = pages
	}
	if len(graphRefs) > 0 || len(wiki) == 0 {
		chunks, err := h.graphChunkProofs(ctx, b.Scope.TenantID, graphRefs)
		if err != nil {
			return err
		}
		proofs = append(proofs, chunks...)
	}
	return b.RememberEvidence(ctx, proofs)
}

// Graph edges can come from different documents than the Wiki synthesis.
func (h *agentHistoryEvidence) graphChunkProofs(ctx context.Context, bindingTenant uint64, refs types.References) ([]collaboration.EvidenceVersion, error) {
	tenant, _ := types.TenantIDFromContext(ctx)
	scope, ok := childSearchScopeFromContext(ctx)
	if !ok || tenant == 0 || tenant != bindingTenant || h.documents == nil || h.chunks == nil || len(refs) == 0 {
		return nil, collaboration.ErrScope
	}
	repo := h.chunks.GetRepository()
	if repo == nil {
		return nil, collaboration.ErrScope
	}
	byOwner := make(map[uint64][]string)
	owners := h.targets.GetKBTenantMap()
	var ids []string
	for _, ref := range refs {
		if !chatpipeline.PermitsHistoryRef(ctx, h.targets, ref, nil) {
			return nil, collaboration.ErrScope
		}
		owner := owners[ref.KnowledgeBaseID]
		if owner == 0 || owner != scope.owners[ref.KnowledgeBaseID] {
			return nil, collaboration.ErrScope
		}
		byOwner[owner] = append(byOwner[owner], ref.ID)
		ids = append(ids, ref.KnowledgeID)
	}
	docs, err := h.documents.GetKnowledgeBatchWithSharedAccess(ctx, tenant, dedupStrings(ids))
	if err != nil {
		return nil, err
	}
	current := make(map[string]*types.Knowledge)
	for _, d := range docs {
		if types.IsCurrentReferenceDocument(d) {
			current[d.ID] = d
		}
	}
	chunks := make(map[string]*types.Chunk)
	for owner, ids := range byOwner {
		rows, err := repo.ListChunksByID(ctx, owner, dedupStrings(ids))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row != nil && row.TenantID == owner {
				chunks[row.ID] = row
			}
		}
	}
	tags, err := h.sharedChunkTags(ctx, current)
	if err != nil {
		return nil, err
	}
	verified := make(map[string]*types.Chunk)
	for _, ref := range refs {
		c := chunks[ref.ID]
		d := current[ref.KnowledgeID]
		if !types.MatchesReferenceChunk(d, c, ref) || c.TenantID != owners[ref.KnowledgeBaseID] || !h.permitsSharedChunk(ctx, ref, d, c, tags) {
			return nil, collaboration.ErrScope
		}
		verified[c.ID] = c
	}
	proofs := sharedChunkProofs(ctx, scope.owners, current, verified)
	if len(proofs) != len(verified) {
		return nil, collaboration.ErrScope
	}
	return proofs, nil
}

// Re-read the exact published page version, digest and current source scope.
func (h *agentHistoryEvidence) wikiProofs(ctx context.Context, bindingTenant uint64, evidence []types.WikiReadEvidence) ([]collaboration.EvidenceVersion, error) {
	tenant, ok := types.TenantIDFromContext(ctx)
	scope, scopedTargets := childSearchScopeFromContext(ctx)
	if !ok || tenant == 0 || tenant != bindingTenant || !scopedTargets || h.wikiPages == nil ||
		h.documents == nil || len(h.targets) == 0 {
		return nil, collaboration.ErrScope
	}
	_, scoped := types.IMOriginalsFromContext(ctx)
	release := evidenceRelease(ctx)
	proofs := make([]collaboration.EvidenceVersion, 0, len(evidence))
	for _, item := range evidence {
		if item.KnowledgeBaseID == "" || item.Slug == "" || item.Version <= 0 || len(item.ContentDigest) != 64 ||
			scope.owners[item.KnowledgeBaseID] == 0 {
			return nil, collaboration.ErrScope
		}
		proof := collaboration.EvidenceVersion{
			Library: item.KnowledgeBaseID, WikiSlug: item.Slug, Version: strconv.Itoa(item.Version),
			Digest: item.ContentDigest, Release: release, Scoped: scoped,
		}
		if !h.currentWikiSource(ctx, proof) {
			return nil, collaboration.ErrScope
		}
		proofs = append(proofs, proof)
	}
	return proofs, nil
}

func (h *agentHistoryEvidence) currentWikiSource(
	ctx context.Context, ref collaboration.EvidenceVersion,
) bool {
	if !ref.WikiOnly() || ref.Version == "" || len(ref.Digest) != 64 || h.wikiPages == nil ||
		h.documents == nil || len(h.targets) == 0 || !types.IMKnowledgeScopeAllows(ctx, ref.Library) {
		return false
	}
	if key, ok := types.TenantAPIKeyScopeFromContext(ctx); ok && !key.AllowsKnowledgeBase(ref.Library) {
		return false
	}
	owner := h.targets.GetKBTenantMap()[ref.Library]
	if owner == 0 {
		return false
	}
	page, err := h.wikiPages.GetPageBySlug(ctx, ref.Library, ref.WikiSlug)
	if err != nil || page == nil || page.TenantID != owner || page.KnowledgeBaseID != ref.Library ||
		page.Status != types.WikiPageStatusPublished || page.DeletedAt.Valid ||
		strconv.Itoa(page.Version) != ref.Version || types.WikiContentDigest(page.Content) != ref.Digest {
		return false
	}
	scopes := tools.NewWikiScopesFromSearchTargets(h.targets, []string{ref.Library})
	if len(scopes) != 1 {
		return false
	}
	allowed, err := tools.WikiPageInScope(ctx, page, scopes[0], h.documents)
	return err == nil && allowed
}

// Only the leader consumes every worker's results. Resolve all documents
// through live shared-access checks before batching chunks by verified owner.
func (h *agentHistoryEvidence) currentShared(ctx context.Context, refs []collaboration.EvidenceVersion) bool {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || h.documents == nil || len(refs) == 0 {
		return false
	}
	revision, scoped := types.IMOriginalsFromContext(ctx)
	release := evidenceRelease(ctx)
	docIDs := make([]string, 0, len(refs))
	documentIDs := make(map[string]bool, len(refs))
	documents := make(map[string]collaboration.EvidenceVersion, len(refs))
	chunks := make(map[string]collaboration.EvidenceVersion, len(refs))
	wikis := make(map[string]collaboration.EvidenceVersion, len(refs))
	for _, r := range refs {
		if r.Library == "" || r.Version == "" || r.Scoped != scoped || r.Release != release {
			return false
		}
		r.Member = ""
		switch {
		case r.WikiOnly():
			if len(r.Digest) != 64 || !h.currentWikiSource(ctx, r) {
				return false
			}
			key := r.Library + "\x00" + r.WikiSlug
			if previous, ok := wikis[key]; ok {
				if previous != r {
					return false
				}
				continue
			}
			wikis[key] = r
			continue
		case r.DocumentOnly():
			if !types.ValidateDocumentPages(r.Pages) || r.Scoped && len(r.Digest) != 64 || !types.IMKnowledgeScopeAllows(ctx, r.Library) {
				return false
			}
			if key, ok := types.TenantAPIKeyScopeFromContext(ctx); ok && !key.AllowsKnowledgeBase(r.Library) {
				return false
			}
			if previous, ok := documents[r.Document]; ok {
				if !sameDocumentEvidence(previous, r) {
					return false
				}
				continue
			}
			documents[r.Document] = r
			if !documentIDs[r.Document] {
				documentIDs[r.Document] = true
				docIDs = append(docIDs, r.Document)
			}
			continue
		case r.Document == "" || r.Chunk == "":
			return false
		}
		if h.chunks == nil || !chatpipeline.PermitsHistoryRef(ctx, h.targets, sharedReference(r), nil) {
			return false
		}
		if previous, ok := chunks[r.Chunk]; ok {
			if previous != r {
				return false
			}
			continue
		}
		chunks[r.Chunk] = r
		if !documentIDs[r.Document] {
			documentIDs[r.Document] = true
			docIDs = append(docIDs, r.Document)
		}
	}
	if len(docIDs) == 0 {
		return len(wikis) > 0 && ctx.Err() == nil
	}
	docs, err := h.documents.GetKnowledgeBatchWithSharedAccess(ctx, tenant, docIDs)
	if err != nil {
		return false
	}
	current := make(map[string]*types.Knowledge, len(docs))
	for _, d := range docs {
		if types.IsCurrentReferenceDocument(d) && d.TenantID != 0 && (!scoped || d.TenantID == tenant) {
			current[d.ID] = d
		}
	}
	byOwner := make(map[uint64][]string)
	owners := h.targets.GetKBTenantMap()
	for _, r := range documents {
		d := current[r.Document]
		if d == nil || d.KnowledgeBaseID != r.Library || d.TenantID != owners[r.Library] {
			return false
		}
		if _, err := tools.AuthorizeLoadedKnowledge(ctx, h.targets, d, h.documents); err != nil {
			return false
		}
		if types.KnowledgeDistributionFingerprint(d) != r.Version {
			return false
		}
		// A live original-bearing context must also match the approved bytes.
		// A text-only worker has no raw-original authority; it still checks
		// release, document version and live shared access above, and the
		// parent rechecks the digest at the final delivery boundary.
		if r.Scoped && revision != "" {
			digest, err := types.RecheckIMOriginal(ctx, d.KnowledgeBaseID, d.ID, d.FilePath)
			if err != nil || digest != r.Digest {
				return false
			}
		}
	}
	for _, r := range chunks {
		d := current[r.Document]
		if d == nil || d.KnowledgeBaseID != r.Library || d.TenantID != owners[r.Library] {
			return false
		}
		byOwner[d.TenantID] = append(byOwner[d.TenantID], r.Chunk)
	}
	if len(chunks) == 0 {
		return (len(documents) > 0 || len(wikis) > 0) && ctx.Err() == nil
	}
	repo := h.chunks.GetRepository()
	if repo == nil {
		return false
	}
	tags, err := h.sharedChunkTags(ctx, current)
	if err != nil {
		return false
	}
	var rows []*types.Chunk
	for owner, ids := range byOwner {
		chunks, err := repo.ListChunksByID(ctx, owner, ids)
		if err != nil {
			return false
		}
		rows = append(rows, chunks...)
	}
	for _, c := range rows {
		if c == nil {
			return false
		}
		r, ok := chunks[c.ID]
		d := current[r.Document]
		ref := sharedReference(r)
		if !ok || !h.permitsSharedChunk(ctx, ref, d, c, tags) {
			return false
		}
		ref.Content, ref.ContentRevision = c.Content, c.ContentRevision
		if !types.MatchesReferenceChunk(d, c, ref) {
			return false
		}
		v := evidenceVersion(d, c, sha256.Sum256([]byte(c.Content)))
		if hex.EncodeToString(v[:]) != r.Version {
			return false
		}
		delete(chunks, c.ID)
	}
	return len(chunks) == 0 && ctx.Err() == nil
}

func sharedReference(r collaboration.EvidenceVersion) *types.SearchResult {
	return &types.SearchResult{ID: r.Chunk, KnowledgeID: r.Document, KnowledgeBaseID: r.Library}
}

func sameDocumentEvidence(left, right collaboration.EvidenceVersion) bool {
	return left.Library == right.Library && left.Document == right.Document && left.Chunk == right.Chunk &&
		left.WikiSlug == right.WikiSlug && left.Version == right.Version && left.Digest == right.Digest &&
		left.Release == right.Release && left.Scoped == right.Scoped
}
