package im

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// SourceEvidenceCheck is the trusted, server-built provenance snapshot for one
// IM delivery. References come from server-retrieved results and QualityJSON
// comes from the turn-local retrieval trace, never from model output.
type SourceEvidenceCheck struct {
	TenantID              uint64
	AllowedKnowledgeBases map[string]bool
	OpenOriginals         string
	References            types.References
	QualityJSON           string
	RequireSources        bool
}

// VerifyIMSourceEvidence revalidates every source represented by the answer
// against current tenant, lifecycle and release state. It is shared by first
// delivery and durable recovery so both boundaries apply the same rules.
func VerifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check SourceEvidenceCheck) error {
	if ctx == nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	tenant := check.TenantID
	if tenant == 0 {
		tenant, _ = types.TenantIDFromContext(ctx)
	}
	if tenant == 0 {
		if len(check.References) == 0 && strings.TrimSpace(check.QualityJSON) == "" && !check.RequireSources {
			return nil
		}
		return ErrScopeDenied
	}
	allowed := func(kb string) bool {
		if kb == "" {
			return false
		}
		if check.AllowedKnowledgeBases != nil {
			return check.AllowedKnowledgeBases[kb]
		}
		return types.IMKnowledgeScopeAllows(ctx, kb)
	}
	var quality octobusiness.QualityTurn
	hasQuality := false
	if raw := strings.TrimSpace(check.QualityJSON); raw != "" {
		hasQuality = true
		if json.Unmarshal([]byte(raw), &quality) != nil || quality.Status == "failed" || quality.Truncated {
			return ErrScopeDenied
		}
	}
	if len(check.References) == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return ErrScopeDenied
		}
		return nil
	}
	if db == nil {
		return ErrScopeDenied
	}

	verified := 0
	documentRefs := map[string]bool{}
	verifiedDocuments := map[string]bool{}
	var verifyReference func(context.Context, *types.SearchResult, int) (bool, error)
	verifyReference = func(call context.Context, ref *types.SearchResult, depth int) (bool, error) {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
			!allowed(ref.KnowledgeBaseID) || depth > 3 {
			return false, ErrScopeDenied
		}
		if isWebSourceReference(ref) {
			return false, nil
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.ID != agenttools.DocumentResultSourceID(ref.KnowledgeID) {
				return false, ErrScopeDenied
			}
			documentRefs[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			if ref.ResultDocumentVersion == "" && ref.ResultDocumentDigest == "" && ref.ResultDocumentPages == "" {
				return false, nil
			}
			if err := verifyIMDocumentProof(call, db, tenant, check.OpenOriginals, ref.KnowledgeBaseID, ref.KnowledgeID,
				ref.ResultDocumentVersion, ref.ResultDocumentDigest, ref.ResultDocumentPages); err != nil {
				return false, err
			}
			verifiedDocuments[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			return true, nil
		}
		needsCitationSources := ref.ContentRewritten || len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 || len(ref.MatchedImages) > 0
		if needsCitationSources {
			if len(ref.CitationSources) == 0 {
				return false, ErrScopeDenied
			}
			count := 0
			for _, source := range ref.CitationSources {
				ok, err := verifyReference(call, source, depth+1)
				if err != nil {
					return false, err
				}
				if ok {
					count++
				}
			}
			return count > 0, nil
		}
		var doc types.Knowledge
		if err := db.WithContext(call).Where("id = ? AND tenant_id = ?", ref.KnowledgeID, tenant).First(&doc).Error; err != nil ||
			doc.TenantID != tenant || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != ref.KnowledgeBaseID {
			return false, ErrScopeDenied
		}
		var chunk types.Chunk
		if err := db.WithContext(call).Where("id = ? AND tenant_id = ?", ref.ID, tenant).First(&chunk).Error; err != nil ||
			chunk.KnowledgeBaseID != ref.KnowledgeBaseID || chunk.KnowledgeID != ref.KnowledgeID {
			return false, ErrScopeDenied
		}
		candidate := *ref
		candidate.ContentRewritten = false
		candidate.SubChunkID = nil
		candidate.MatchedImages = nil
		candidate.EvidenceHandles = nil
		candidate.CitationSources = nil
		if !agenttools.MatchesIMTextReference(&doc, &chunk, &candidate) {
			return false, ErrScopeDenied
		}
		return true, nil
	}

	knowledgeRefs := 0
	for _, ref := range check.References {
		if ref != nil && isWebSourceReference(ref) {
			continue
		}
		knowledgeRefs++
		ok, err := verifyReference(ctx, ref, 0)
		if err != nil {
			return ErrScopeDenied
		}
		if ok {
			verified++
		}
	}
	if knowledgeRefs == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return ErrScopeDenied
		}
		return nil
	}
	for _, source := range quality.Sources {
		if !allowed(source.Library) {
			return ErrScopeDenied
		}
		kinds := 0
		if source.DocumentID != "" {
			kinds++
		}
		if source.ChunkID != "" {
			kinds++
		}
		if source.WikiSlug != "" {
			kinds++
		}
		if kinds != 1 {
			return ErrScopeDenied
		}
		switch {
		case source.DocumentID != "":
			if err := verifyIMDocumentProof(ctx, db, tenant, check.OpenOriginals, source.Library, source.DocumentID,
				source.DocumentVersion, source.DocumentDigest, source.DocumentPages); err != nil {
				return ErrScopeDenied
			}
			verifiedDocuments[source.Library+"\x00"+source.DocumentID] = true
			verified++
		case source.ChunkID != "":
			var chunk types.Chunk
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", source.ChunkID, tenant).First(&chunk).Error; err != nil ||
				chunk.KnowledgeBaseID != source.Library || chunk.DeletedAt.Valid || !chunk.IsEnabled ||
				(chunk.IndexStatus != "" && chunk.IndexStatus != "ready") {
				return ErrScopeDenied
			}
			var doc types.Knowledge
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", chunk.KnowledgeID, tenant).First(&doc).Error; err != nil ||
				doc.TenantID != tenant || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != source.Library {
				return ErrScopeDenied
			}
			verified++
		case source.WikiSlug != "":
			if source.Version <= 0 || len(source.Digest) != 64 {
				return ErrScopeDenied
			}
			var page types.WikiPage
			if err := db.WithContext(ctx).
				Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ? AND status = ? AND deleted_at IS NULL",
					tenant, source.Library, source.WikiSlug, types.WikiPageStatusPublished).
				First(&page).Error; err != nil || page.TenantID != tenant || page.KnowledgeBaseID != source.Library ||
				page.Status != types.WikiPageStatusPublished || page.DeletedAt.Valid || page.Version != source.Version ||
				types.WikiContentDigest(page.Content) != source.Digest || !wikiSourceDocsCurrent(ctx, db, tenant, &page) {
				return ErrScopeDenied
			}
			verified++
		default:
			return ErrScopeDenied
		}
	}
	for key := range documentRefs {
		if !verifiedDocuments[key] {
			return ErrScopeDenied
		}
	}
	if verified == 0 {
		return ErrScopeDenied
	}
	return nil
}

func isWebSourceReference(ref *types.SearchResult) bool {
	return ref != nil && (ref.KnowledgeSource == "web_search" ||
		strings.EqualFold(ref.ChunkType, string(types.ChunkTypeWebSearch)))
}

func verifyIMDocumentProof(
	ctx context.Context, db *gorm.DB, tenant uint64, openOriginals, library, documentID, version, digest, pages string,
) error {
	if db == nil || library == "" || documentID == "" || version == "" || len(digest) != 64 ||
		!types.ValidateDocumentPages(pages) || openOriginals == "" {
		return ErrScopeDenied
	}
	var doc types.Knowledge
	if err := db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", documentID, tenant).
		First(&doc).Error; err != nil || doc.TenantID != tenant || doc.KnowledgeBaseID != library ||
		!types.IsCurrentReferenceDocument(&doc) || doc.FilePath == "" ||
		types.KnowledgeDistributionFingerprint(&doc) != version {
		return ErrScopeDenied
	}
	if err := octointegration.NewStore(db).VerifyOpenOriginalDigest(
		ctx, tenant, openOriginals, library, documentID, doc.FilePath, digest,
	); err != nil {
		return ErrScopeDenied
	}
	return nil
}

// wikiSourceDocsCurrent mirrors currentWikiPages for a persisted Wiki citation:
// a published page is unusable once one of its current source documents is
// removed, disabled, or reviewed against a newer version.
func wikiSourceDocsCurrent(ctx context.Context, db *gorm.DB, tenant uint64, page *types.WikiPage) bool {
	if db == nil || page == nil || page.TenantID != tenant {
		return false
	}
	if len(page.SourceRefs) == 0 {
		return true
	}
	ids := page.SourceKnowledgeIDs()
	if len(ids) == 0 || len(ids) != len(page.SourceRefs) {
		return false
	}
	byID := make(map[string]*types.Knowledge, len(ids))
	for start := 0; start < len(ids); start += 128 {
		end := min(start+128, len(ids))
		var docs []types.Knowledge
		if err := db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, page.KnowledgeBaseID, ids[start:end]).
			Find(&docs).Error; err != nil {
			return false
		}
		for i := range docs {
			byID[docs[i].ID] = &docs[i]
		}
	}
	for _, id := range ids {
		doc := byID[id]
		if doc == nil || !types.IsCurrentReferenceDocument(doc) {
			return false
		}
		if !page.UpdatedAt.IsZero() && !doc.UpdatedAt.IsZero() && page.UpdatedAt.Before(doc.UpdatedAt) {
			return false
		}
		if doc.OctoLifecycle != nil {
			var review types.KnowledgeLifecycle
			if json.Unmarshal([]byte(*doc.OctoLifecycle), &review) != nil ||
				(!page.UpdatedAt.IsZero() && !review.ReviewedAt.IsZero() && page.UpdatedAt.Before(review.ReviewedAt)) {
				return false
			}
		}
	}
	return true
}

type imSourceProofKey struct{}

type imSourceProof struct {
	mu      sync.Mutex
	refs    types.References
	quality string
	verify  func(context.Context, types.References, string) error
}

func withIMSourceProof(
	ctx context.Context, verify func(context.Context, types.References, string) error,
) (context.Context, *imSourceProof) {
	proof := &imSourceProof{verify: verify}
	return context.WithValue(ctx, imSourceProofKey{}, proof), proof
}

func imSourceProofFromContext(ctx context.Context) *imSourceProof {
	if ctx == nil {
		return nil
	}
	proof, _ := ctx.Value(imSourceProofKey{}).(*imSourceProof)
	return proof
}

func (p *imSourceProof) record(refs []*types.SearchResult, quality string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.refs = cloneIMSourceReferences(types.References(refs))
	p.quality = quality
	p.mu.Unlock()
}

func (p *imSourceProof) bind(ctx context.Context) {
	if p == nil || ctx == nil || event.HasCompletionEvidence(ctx) {
		return
	}
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence:  p.check,
	})
}

func (p *imSourceProof) bindIfEvidence(ctx context.Context) {
	if p == nil || !p.hasEvidence() {
		return
	}
	p.bind(ctx)
}

func (p *imSourceProof) hasEvidence() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ref := range p.refs {
		if ref != nil {
			return true
		}
	}
	if strings.TrimSpace(p.quality) == "" {
		return false
	}
	var quality octobusiness.QualityTurn
	if json.Unmarshal([]byte(p.quality), &quality) != nil {
		return true
	}
	return quality.Truncated || len(quality.Sources) > 0
}

func (p *imSourceProof) check(ctx context.Context) error {
	if p == nil || ctx == nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	p.mu.Lock()
	refs := cloneIMSourceReferences(p.refs)
	quality := p.quality
	verify := p.verify
	p.mu.Unlock()
	if verify == nil || verify(ctx, refs, quality) != nil {
		return ErrScopeDenied
	}
	return ctx.Err()
}

func cloneIMSourceReferences(refs types.References) types.References {
	if len(refs) == 0 {
		return nil
	}
	out := make(types.References, 0, len(refs))
	for _, ref := range refs {
		if ref == nil {
			out = append(out, nil)
			continue
		}
		copied := *ref
		if len(ref.CitationSources) > 0 {
			copied.CitationSources = make([]*types.SearchResult, 0, len(ref.CitationSources))
			for _, source := range ref.CitationSources {
				if source == nil {
					copied.CitationSources = append(copied.CitationSources, nil)
					continue
				}
				sourceCopy := *source
				sourceCopy.CitationSources = nil
				copied.CitationSources = append(copied.CitationSources, &sourceCopy)
			}
		}
		out = append(out, &copied)
	}
	return out
}

// SourceEvidenceAllowedMap returns every library id in an authorized IM scope.
func SourceEvidenceAllowedMap(scope *ExecutionScope) map[string]bool {
	if scope == nil {
		return nil
	}
	allowed := map[string]bool{}
	for _, ids := range [][]string{scope.KnowledgeBaseIDs, scope.ManageKnowledgeBaseIDs, scope.ReadIssueKnowledgeBaseIDs} {
		for _, id := range ids {
			if id != "" {
				allowed[id] = true
			}
		}
	}
	return allowed
}

func sourceEvidenceTenant(ctx context.Context, req *qaRequest) uint64 {
	if req != nil && req.channel != nil && req.channel.TenantID != 0 {
		return req.channel.TenantID
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	return tenant
}

func (s *Service) withIMSourceEvidenceProof(
	ctx context.Context, req *qaRequest,
) (context.Context, *imSourceProof) {
	if s == nil || req == nil || req.channel == nil {
		return ctx, nil
	}
	allowed := SourceEvidenceAllowedMap(req.scope)
	if allowed == nil && req.channel.KnowledgeBaseID != "" {
		allowed = map[string]bool{req.channel.KnowledgeBaseID: true}
	}
	tenant := sourceEvidenceTenant(ctx, req)
	verify := func(checkCtx context.Context, refs types.References, quality string) error {
		if checkCtx == nil || checkCtx.Err() != nil {
			return ErrScopeDenied
		}
		if req.scope != nil {
			if req.adapter == nil || req.msg == nil || req.channel == nil {
				return ErrScopeDenied
			}
			current, err := authorizeExecution(checkCtx, req.adapter, req.channel, req.msg)
			if err != nil || current == nil || scopeFingerprint(current) != scopeFingerprint(req.scope) {
				return ErrScopeDenied
			}
		}
		openOriginals := ""
		if req.scope != nil {
			openOriginals = req.scope.OpenOriginals
		}
		if openOriginals == "" {
			openOriginals, _ = types.IMOriginalsFromContext(checkCtx)
		}
		return VerifyIMSourceEvidence(checkCtx, s.db, SourceEvidenceCheck{
			TenantID: tenant, AllowedKnowledgeBases: allowed, OpenOriginals: openOriginals,
			References: refs, QualityJSON: quality,
		})
	}
	return withIMSourceProof(ctx, verify)
}

func captureIMSourceProof(ctx context.Context, refs []*types.SearchResult) {
	proof := imSourceProofFromContext(ctx)
	if proof == nil {
		return
	}
	proof.record(refs, octobusiness.EncodedQualityTurn(ctx))
}
